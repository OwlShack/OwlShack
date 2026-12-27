package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/sensor"
)

const (
	// pushInterval is the firmware's SENSOR_READ_INTERVAL_SECS.
	pushInterval = 60 * time.Second
	// maxSubscribeSecs is the firmware's TELEM_SUBSCRIBE_MAX_SECS.
	maxSubscribeSecs = 3600
)

// lppKey is one reading in a telemetry body.
type lppKey struct{ channel, typ byte }

// subscription is the firmware's extra.sensor: when to push telemetry to a client, and what it was last told.
type subscription struct {
	tag     uint32
	region  string // the pushes' scope, "" when unsubscribed
	expires time.Time
	deltas  []meshcore.LPPDataValue
	prev    map[lppKey]float64 // outlives a renewal, so one doesn't push what hasn't changed
}

type subscriptions struct {
	sync.Mutex
	m map[[32]byte]*subscription
}

// Subscribe answers SUBSCRIBE for a read-only client or above; the pushes need a region, the request's or our default.
func (s *Server) Subscribe(r Request) ([]byte, bool) {
	if r.Client.Role() < PermReadOnly || len(r.Body) < 9 {
		return nil, false
	}
	refused := meshcore.BuildSubscribeReply(meshcore.SubscribeReply{})
	req, err := meshcore.ParseSubscribeRequest(r.Body)
	region := s.pushRegion(r.Packet)
	if n := r.Body[8]; err != nil || n < 3 || n > 14 || region == "" {
		return refused, true
	}
	secs := min(req.TimeoutSecs, maxSubscribeSecs)

	s.subs.Lock()
	defer s.subs.Unlock()
	sub := s.subs.m[r.Client.PubKey]
	if sub == nil {
		sub = &subscription{prev: map[lppKey]float64{}}
		s.subs.m[r.Client.PubKey] = sub
	}
	sub.tag, sub.region, sub.deltas = req.PushTag, region, req.MinDeltas
	sub.expires = time.Now().Add(time.Duration(secs) * time.Second)
	return meshcore.BuildSubscribeReply(meshcore.SubscribeReply{ExpirySecs: secs, Scope: region}), true
}

// Unsubscribe answers UNSUBSCRIBE for a read-only client or above.
func (s *Server) Unsubscribe(r Request) ([]byte, bool) {
	if r.Client.Role() < PermReadOnly {
		return nil, false
	}
	s.subs.Lock()
	if sub := s.subs.m[r.Client.PubKey]; sub != nil {
		sub.region = ""
	}
	s.subs.Unlock()
	var random [2]byte
	rand.Read(random[:])
	return meshcore.BuildUnsubscribeReply(random), true
}

// pushRegion is the region a flooded request came in, else our own default; "" when neither names one we have a key for.
func (s *Server) pushRegion(req *meshcore.Packet) string {
	set := s.Settings()
	name, ok := set.FloodScope.RegionName()
	if req.IsRouteFlood() {
		rm := s.node.Regions()
		if m := rm.FindFloodMatch(req); m != nil && !rm.IsWildcard(m) {
			name, ok = regionByName(set.Regions, m.Name) // as the operator spelled it
		}
	}
	if !ok || s.pushScope(name) == nil {
		return ""
	}
	return name
}

func (s *Server) pushLoop(ctx context.Context) {
	t := time.NewTicker(pushInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.pushTelemetry()
		}
	}
}

// pushTelemetry sends every subscriber whose readings moved past its deltas the whole telemetry, as one read of the sensors.
func (s *Server) pushTelemetry() {
	s.subs.Lock()
	subscribed := slices.Collect(maps.Keys(s.subs.m))
	s.subs.Unlock()
	if len(subscribed) == 0 {
		return
	}
	body := s.telemetry(sensor.PermAll, sensor.MaxReplyBody(nil)-4) // the push's own timestamp takes 4
	readings, err := meshcore.LPPDecode(body)
	if err != nil {
		s.log.Error("telemetry push: own readings do not decode", "error", err)
		return
	}
	now := map[lppKey]float64{}
	for _, r := range slices.Backward(readings) { // the first of a repeated pair counts
		if v, ok := r.Value.(float64); ok {
			now[lppKey{r.Channel, r.Type}] = v
		}
	}
	for _, pub := range subscribed {
		client, known := s.Client(pub)
		if !known || client.Role() == PermGuest {
			continue
		}
		tag, scope, due := s.pushDue(pub, now)
		if !due {
			continue
		}
		if err := s.sendPush(pub, tag, scope, body); err != nil {
			s.log.Error("telemetry push failed", "client", hex.EncodeToString(pub[:6]), "error", err)
		}
	}
}

// pushDue is telemHasChanged: a reading that is missing counts as 0, and one change takes a snapshot of every monitored value.
func (s *Server) pushDue(pub [32]byte, now map[lppKey]float64) (tag uint32, scope *meshcore.Region, due bool) {
	s.subs.Lock()
	defer s.subs.Unlock()
	sub := s.subs.m[pub]
	if sub == nil || sub.region == "" || time.Now().After(sub.expires) {
		return 0, nil, false
	}
	if scope = s.pushScope(sub.region); scope == nil {
		return 0, nil, false
	}
	for _, d := range sub.deltas {
		k := lppKey{d.Channel, d.Type}
		due = due || milli(math.Abs(now[k]-sub.prev[k])) > milli(d.Value)
	}
	if due {
		for _, d := range sub.deltas {
			k := lppKey{d.Channel, d.Type}
			sub.prev[k] = now[k]
		}
	}
	return sub.tag, scope, due
}

// milli compares readings at the finest LPP step, as their sums in binary are not exact.
func milli(v float64) float64 { return math.Round(v * 1000) }

// pushScope is the region while it is still ours, nil once it is gone or has no key.
func (s *Server) pushScope(name string) *meshcore.Region {
	set := s.Settings()
	if !set.FloodScope.NamesRegion(name) {
		if _, ok := regionByName(set.Regions, name); !ok {
			return nil
		}
	}
	region := config.ScopeRegion(name).MeshRegion()
	if region.Key.IsZero() {
		return nil // a private region, whose floods would go out unscoped
	}
	return region
}

func (s *Server) sendPush(pub [32]byte, tag uint32, scope *meshcore.Region, lpp []byte) error {
	secret, err := s.node.SharedSecret(meshcore.NewIdentity(pub))
	if err != nil {
		return err
	}
	me := s.node.Identity().PublicKey()
	payload, err := EncryptPayload(secret, func(mac [2]byte, enc []byte) ([]byte, error) {
		return (&meshcore.Response{Destination: pub[0], Source: me[0], MAC: mac, EncryptedPayload: enc}).ToBytes()
	}, meshcore.BuildTaggedPlaintext(tag, meshcore.BuildTelemetryPush(meshcore.TelemetryPush{Timestamp: s.node.UniqueTimestamp(), LPP: lpp})))
	if err != nil {
		return err
	}
	return s.PushToClient(pub, meshcore.PayloadTypeResponse, payload, scope, 0)
}
