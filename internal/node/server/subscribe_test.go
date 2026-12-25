package server

import (
	"encoding/hex"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/node"

	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/sensor"
)

// subServer reads one sensor on channel 2, whose temperature the test sets in tenths of a degree.
func subServer(t *testing.T, set Settings, temp *atomic.Int64) (*testServer, *recordingRadio, meshcore.LocalIdentity) {
	self, client := testIdentity(1), testIdentity(2)
	r := newTestServer(t, set, func(o *Options) {
		o.Telemetry = func() ([]sensor.ChannelEntry, []sensor.Status) {
			st := sensor.Status{Spec: sensor.Spec{ID: 1}, Readings: []sensor.Reading{{Metric: sensor.Temperature, Value: float64(temp.Load()) / 10}}, At: time.Now()}
			return []sensor.ChannelEntry{{Channel: 2, Type: meshcore.LPPTemperature, SensorID: 1, Metric: sensor.Temperature}}, []sensor.Status{st}
		}
	})
	named, _ := MeshRegions(set.Regions)
	radio := r.onAir(t, self, node.WithRegions(named...))
	r.putClient(Client{PubKey: client.PublicKey(), Permissions: PermReadOnly})
	return r, radio, client
}

func subscribeBody(t *testing.T, tag uint32, secs uint16, delta float64) []byte {
	t.Helper()
	b, err := meshcore.BuildSubscribeRequest(meshcore.SubscribeRequest{PushTag: tag, TimeoutSecs: secs, MinDeltas: []meshcore.LPPDataValue{{Channel: 2, Type: meshcore.LPPTemperature, Value: delta}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ask(r *testServer, client meshcore.LocalIdentity, pkt *meshcore.Packet, body []byte) ([]byte, bool) {
	c, _ := r.Client(client.PublicKey())
	return r.Subscribe(Request{Packet: pkt, Client: c, Body: body})
}

// simple_repeater's REQ_TYPE_SUBSCRIBE: who may, for how long, and in which region.
func TestSubscribe_Reply(t *testing.T) {
	var temp atomic.Int64
	temp.Store(200)
	regions := []config.RepeaterRegion{{Name: "nz"}, {Name: "au", DenyFlood: true}}
	direct := &meshcore.Packet{Header: meshcore.MakeHeader(meshcore.RouteTypeDirect, meshcore.PayloadTypeReq, 0)}
	flood := func(region string) *meshcore.Packet {
		p := &meshcore.Packet{Header: meshcore.MakeHeader(meshcore.RouteTypeFlood, meshcore.PayloadTypeReq, 0), Payload: []byte{1, 2, 3}}
		if region != "" {
			p.SetScope(meshcore.NewRegion(region))
		}
		return p
	}
	good := subscribeBody(t, 7, 600, 0.5)
	tooMany := append([]byte{}, good...)
	tooMany[8] = 16 // the padding reads as well-formed deltas
	for _, c := range []struct {
		name  string
		scope config.FloodScope
		pkt   *meshcore.Packet
		perms int
		body  []byte
		want  string // hex, "" for no answer
	}{
		{"the default region", config.ScopeRegion("nz"), direct, PermReadOnly, good, "580200006e7a"},
		{"capped at an hour", config.ScopeRegion("nz"), direct, PermReadOnly, subscribeBody(t, 7, 9000, 0.5), "100e00006e7a"},
		{"the request's own region", config.ScopeEverywhere, flood("nz"), PermAdmin, good, "580200006e7a"},
		{"a denied region falls back", config.ScopeEverywhere, flood("au"), PermReadOnly, good, "00000000"},
		{"no region", config.ScopeEverywhere, direct, PermReadOnly, good, "00000000"},
		{"an unscoped flood", config.ScopeEverywhere, flood(""), PermReadOnly, good, "00000000"},
		{"too many deltas", config.ScopeRegion("nz"), direct, PermReadOnly, append(tooMany, make([]byte, 20)...), "00000000"},
		{"a private region we have no key for", config.ScopeRegion("$p"), direct, PermReadOnly, good, "00000000"},
		{"short", config.ScopeRegion("nz"), direct, PermReadOnly, good[:8], ""},
		{"a guest", config.ScopeRegion("nz"), direct, PermGuest, good, ""},
	} {
		r, _, client := subServer(t, Settings{Regions: regions, FloodScope: c.scope}, &temp)
		r.touchClient(client.PublicKey(), func(cl *Client) { cl.Permissions = c.perms })
		got, ok := ask(r, client, c.pkt, c.body)
		if ok != (c.want != "") || hex.EncodeToString(got) != c.want {
			t.Errorf("%s: %x %v, want %q", c.name, got, ok, c.want)
		}
	}
}

// pushes reads what the client got: [push tag][timestamp][LPP].
func pushes(t *testing.T, r *testServer, radio *recordingRadio, client meshcore.LocalIdentity) (out []*meshcore.Packet, bodies [][]byte) {
	t.Helper()
	secret, err := client.SharedSecret(r.Node().Identity().Identity)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range radio.take() {
		pkt, err := meshcore.PacketFromBytes(raw)
		if err != nil {
			t.Fatal(err)
		}
		if pkt.PayloadType() != meshcore.PayloadTypeResponse {
			continue
		}
		resp, err := meshcore.ResponseFromBytes(pkt.Payload)
		if err != nil {
			t.Fatal(err)
		}
		out, bodies = append(out, pkt), append(bodies, resp.Decrypt(secret))
	}
	return out, bodies
}

// The 60 s loop: a push when a reading moves by more than its delta, until the subscription ends.
func TestPush_FollowsTheDeltas(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var temp atomic.Int64
		nz := meshcore.NewRegion("nz")
		r, radio, client := subServer(t, Settings{Regions: []config.RepeaterRegion{{Name: "nz"}}, FloodScope: config.ScopeRegion("nz")}, &temp)
		if err := r.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		direct := &meshcore.Packet{Header: meshcore.MakeHeader(meshcore.RouteTypeDirect, meshcore.PayloadTypeReq, 0)}
		subscribe := func(secs uint16) {
			t.Helper()
			if b, ok := ask(r, client, direct, subscribeBody(t, 0x11223344, secs, 0.5)); !ok || len(b) <= 4 {
				t.Fatalf("subscribe refused: %x", b)
			}
		}
		minute := func(what string, tenths int64, want int) ([]*meshcore.Packet, [][]byte) {
			t.Helper()
			temp.Store(tenths)
			time.Sleep(pushInterval)
			synctest.Wait()
			pkts, bodies := pushes(t, r, radio, client)
			if len(pkts) != want {
				t.Fatalf("%s: %d pushes, want %d", what, len(pkts), want)
			}
			return pkts, bodies
		}

		minute("nobody subscribed", 200, 0)
		subscribe(600)
		pkts, bodies := minute("the first reading", 200, 1)
		if !pkts[0].IsRouteFlood() || !nz.MatchesPacket(pkts[0]) {
			t.Errorf("push header %#x, want a flood in nz", pkts[0].Header)
		}
		if got := hex.EncodeToString(bodies[0][:4]) + hex.EncodeToString(bodies[0][8:16]); got != "44332211"+"01740000"+"026700c8" {
			t.Errorf("push %s, want the tag then the battery and 20.0 C", got)
		}
		minute("no change", 200, 0)
		minute("a change equal to the delta", 205, 0)
		r.learnRoute(client.PublicKey(), nil, 1)
		if pkts, _ := minute("past the delta since the last push", 206, 1); pkts[0].IsRouteFlood() {
			t.Error("a push to a client with a route was flooded")
		}
		subscribe(600)
		minute("a renewal is not a change", 206, 0)

		c, _ := r.Client(client.PublicKey())
		if b, ok := r.Unsubscribe(Request{Client: c, Body: []byte{meshcore.ReqTypeUnsubscribe}}); !ok || meshcore.ParseUnsubscribeReply(b) != nil {
			t.Errorf("unsubscribe reply %x", b)
		}
		minute("unsubscribed", 300, 0)
		subscribe(30)
		minute("expired", 400, 0)
		subscribe(600)
		r.touchClient(client.PublicKey(), func(c *Client) { c.Permissions = PermGuest })
		minute("now a guest", 500, 0)
		r.touchClient(client.PublicKey(), func(c *Client) { c.Permissions = PermReadOnly })
		r.mu.Lock()
		r.set.Regions, r.set.FloodScope = nil, config.ScopeEverywhere
		r.mu.Unlock()
		minute("the region is gone", 600, 0)
	})
}

// A client that leaves the ACL takes its subscription with it.
func TestPush_EndsWithTheClient(t *testing.T) {
	var temp atomic.Int64
	temp.Store(200)
	r, radio, client := subServer(t, Settings{Regions: []config.RepeaterRegion{{Name: "nz"}}, FloodScope: config.ScopeRegion("nz")}, &temp)
	pub := client.PublicKey()
	ask(r, client, &meshcore.Packet{Header: meshcore.MakeHeader(meshcore.RouteTypeDirect, meshcore.PayloadTypeReq, 0)}, subscribeBody(t, 1, 600, 0.5))
	if err := r.RevokeACL(hexKey(pub)); err != nil {
		t.Fatal(err)
	}
	r.putClient(Client{PubKey: pub, Permissions: PermReadOnly})
	r.pushTelemetry()
	if pkts, _ := pushes(t, r, radio, client); len(pkts) != 0 {
		t.Errorf("%d pushes to a client that logged in again without subscribing", len(pkts))
	}
}
