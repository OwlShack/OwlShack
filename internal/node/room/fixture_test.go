package room

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/node"

	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/node/server"
	"github.com/OwlShack/OwlShack/internal/store"
)

// frame is one packet a room asked its radio to send, and after how long.
type frame struct {
	pkt   *meshcore.Packet
	delay time.Duration
}

// tapeRadio keeps what a room sends and hands it what a test says it heard.
type tapeRadio struct {
	mu   sync.Mutex
	sent []frame
	rx   func(*meshcore.Packet)
}

func (r *tapeRadio) SendData(d []byte) error                             { r.Enqueue(d, 0, 0); return nil }
func (r *tapeRadio) SetDataHandler(h func(*meshcore.Packet))             { r.rx = h }
func (r *tapeRadio) SetRawDataHandler(func([]byte, float32, int8, bool)) {}
func (r *tapeRadio) AddOutboundHandler(func([]byte))                     {}
func (r *tapeRadio) SetPacketFilter(node.PacketFilter)                   {}
func (r *tapeRadio) Close() error                                        { return nil }
func (r *tapeRadio) TxQueueLen() int                                     { return 0 }
func (r *tapeRadio) Enqueue(d []byte, _ uint8, delay time.Duration) bool {
	pkt, err := meshcore.PacketFromBytes(bytes.Clone(d))
	if err != nil {
		panic(err)
	}
	r.mu.Lock()
	r.sent = append(r.sent, frame{pkt, delay})
	r.mu.Unlock()
	return true
}

func (r *tapeRadio) take() []frame {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.sent
	r.sent = nil
	return out
}

// rig is a room driven by hand: the clock moves only when a test moves it, and the push loop runs a step at a time.
type rig struct {
	t     *testing.T
	st    *store.Store
	cfg   config.RoomConfig
	room  *Room
	radio *tapeRadio
	clock time.Time
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "room.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func addRoom(t *testing.T, st *store.Store, name string, seed byte, change func(*config.RoomConfig)) config.RoomConfig {
	t.Helper()
	cfg := config.RoomConfig{Name: name, PrivateKey: hex.EncodeToString(bytes.Repeat([]byte{seed}, 32)), AdminPassword: "boss", GuestPassword: "join"}
	if change != nil {
		change(&cfg)
	}
	pub, err := config.PubKeyHexFromSeed(cfg.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	row := store.Room{Name: name, PrivateKey: cfg.PrivateKey, PubKey: pub, AdminPassword: cfg.AdminPassword, GuestPassword: cfg.GuestPassword, KeepPosts: cfg.KeepPostsOr()}
	st.WriteSync(func() { err = st.Rooms.Create(t.Context(), &row) })
	if err != nil {
		t.Fatal(err)
	}
	cfg.ID = row.ID
	return cfg
}

func newRig(t *testing.T, change func(*config.RoomConfig)) *rig {
	t.Helper()
	st := openStore(t)
	g := &rig{t: t, st: st, cfg: addRoom(t, st, "lounge", 9, change), clock: time.Now()}
	g.start()
	return g
}

// start makes a room from what is stored, as a restart does.
func (g *rig) start() {
	g.t.Helper()
	g.settle()
	if g.room != nil {
		g.room.Stop()
	}
	g.radio = &tapeRadio{}
	r, err := newRoom(g.cfg, func() node.MuxRadio { return g.radio }, g.st, nil, Hooks{})
	if err != nil {
		g.t.Fatal(err)
	}
	r.now = func() time.Time { return g.clock }
	g.room = r
	g.t.Cleanup(func() { r.Stop() })
}

// settle waits for every queued write.
func (g *rig) settle() { g.st.WriteSync(func() {}) }

// run steps the push loop for d of the room's time and returns what it pushed.
func (g *rig) run(d time.Duration) []frame {
	g.settle()
	for end := g.clock.Add(d); g.clock.Before(end); g.clock = g.clock.Add(50 * time.Millisecond) {
		g.room.step(g.t.Context())
	}
	g.settle()
	return slices.DeleteFunc(g.radio.take(), func(f frame) bool { return f.pkt.PayloadType() != meshcore.PayloadTypeTxtMsg })
}

// client is a member's side of the protocol; its counter stands in for a clock.
type client struct {
	*rig
	id meshcore.LocalIdentity
	ts uint32
}

func (g *rig) client(seed byte) *client {
	return &client{rig: g, id: meshcore.NewLocalIdentityFromSeed([32]byte{seed}), ts: 1000}
}

func (c *client) key() [32]byte { return c.id.PublicKey() }

func (c *client) secret() []byte {
	c.t.Helper()
	s, err := c.id.SharedSecret(meshcore.NewIdentity(c.room.Node().Identity().PublicKey()))
	if err != nil {
		c.t.Fatal(err)
	}
	return s
}

func (c *client) send(typ, route byte, plain []byte) {
	c.t.Helper()
	me, to := c.key(), c.room.Node().Identity().PublicKey()
	payload, err := server.EncryptPayload(c.secret(), func(mac [2]byte, enc []byte) ([]byte, error) {
		if typ == meshcore.PayloadTypeAnonReq {
			return (&meshcore.AnonReq{Destination: to[0], EphemeralPubKey: me, MAC: mac, EncryptedPayload: enc}).ToBytes()
		}
		return append([]byte{to[0], me[0], mac[0], mac[1]}, enc...), nil
	}, plain)
	if err != nil {
		c.t.Fatal(err)
	}
	c.radio.rx(&meshcore.Packet{Header: meshcore.MakeHeader(route, typ, 0), PathLength: meshcore.MakePathLen(1, 0), Payload: payload})
}

// login over a direct route with no known path leaves the room without a route to the client, one over a flood gives it a zero-hop route.
func (c *client) login(password string, since uint32, route byte) []byte {
	c.t.Helper()
	c.ts++
	plain := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, c.ts), since)
	c.radio.take()
	c.send(meshcore.PayloadTypeAnonReq, route, append(plain, password...))
	return c.reply()
}

// reply is the body behind the tag of the one RESPONSE sent, bare or in a PATH; nil for silence.
func (c *client) reply() []byte {
	c.t.Helper()
	for _, f := range c.radio.take() {
		switch f.pkt.PayloadType() {
		case meshcore.PayloadTypeResponse:
			resp, err := meshcore.ResponseFromBytes(f.pkt.Payload)
			if err != nil {
				c.t.Fatal(err)
			}
			return resp.Decrypt(c.secret())[4:]
		case meshcore.PayloadTypePath:
			p, err := meshcore.PathFromBytes(f.pkt.Payload)
			if err != nil {
				c.t.Fatal(err)
			}
			pp, err := meshcore.ParsePathPayload(p.Decrypt(c.secret()))
			if err != nil {
				c.t.Fatal(err)
			}
			return pp.Extra[4:]
		}
	}
	return nil
}

func (c *client) text(ts uint32, flags byte, text string) []frame {
	c.t.Helper()
	c.radio.take()
	c.send(meshcore.PayloadTypeTxtMsg, meshcore.RouteTypeDirect, append(append(binary.LittleEndian.AppendUint32(nil, ts), flags), text...))
	c.settle()
	return c.radio.take()
}

func (c *client) post(text string) []frame {
	c.t.Helper()
	c.ts++
	return c.text(c.ts, meshcore.TxtTypePlain<<2, text)
}

func (c *client) request(route byte, body ...byte) []frame {
	c.t.Helper()
	c.ts++
	c.radio.take()
	c.send(meshcore.PayloadTypeReq, route, append(binary.LittleEndian.AppendUint32(nil, c.ts), body...))
	return c.radio.take()
}

// open decrypts a push, false for one to somebody else.
func (c *client) open(f frame) (post meshcore.TextPlaintext, plain []byte, ok bool) {
	c.t.Helper()
	msg, err := meshcore.TextMessageFromBytes(f.pkt.Payload)
	if err != nil {
		c.t.Fatal(err)
	}
	if !msg.VerifyMAC(c.secret()) {
		return post, nil, false
	}
	plain = msg.Decrypt(c.secret())
	if post, err = meshcore.ParseTextPlaintext(plain); err != nil {
		c.t.Fatal(err)
	}
	return post, plain, true
}

func (c *client) ackCRC(plain []byte) uint32 {
	key := c.key()
	return meshcore.SignedTextAckHash(plain, key[:])
}

// ack answers a push with a bare ACK.
func (c *client) ack(plain []byte) {
	c.radio.rx(&meshcore.Packet{
		Header:  meshcore.MakeHeader(meshcore.RouteTypeDirect, meshcore.PayloadTypeAck, 0),
		Payload: binary.LittleEndian.AppendUint32(nil, c.ackCRC(plain)),
	})
	c.settle()
}

// collect runs the room for d, acknowledging every push to c, and returns their texts in order.
func (c *client) collect(d time.Duration) []string {
	c.t.Helper()
	var got []string
	for end := c.clock.Add(d); c.clock.Before(end); {
		for _, f := range c.run(50 * time.Millisecond) {
			if post, plain, ok := c.open(f); ok {
				got = append(got, string(post.Text))
				c.ack(plain)
			}
		}
	}
	return got
}

func (c *client) member() (delivery string, since int64, unsynced int) {
	c.t.Helper()
	key := c.key()
	for _, m := range c.room.Members() {
		if m.PubKey == hex.EncodeToString(key[:]) {
			return m.Delivery, m.SyncSince, m.Unsynced
		}
	}
	return "", 0, 0
}
