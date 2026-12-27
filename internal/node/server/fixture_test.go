package server

import (
	"bytes"
	"cmp"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/node"

	"github.com/OwlShack/OwlShack/internal/config"
)

// testServer is a personality with nothing of its own: its settings are a struct, changed as the app does through a validated copy.
type testServer struct {
	*Server
	mu  sync.Mutex
	set Settings
}

func newTestServer(t *testing.T, set Settings, tweak ...func(*Options)) *testServer {
	t.Helper()
	r := &testServer{set: set}
	opts := Options{
		Log:  slog.New(slog.DiscardHandler),
		Role: "tester",
		Settings: func() Settings {
			r.mu.Lock()
			defer r.mu.Unlock()
			s := r.set
			zero, one := 0, 1
			s.AdvertInterval, s.FloodAdvertInterval = cmp.Or(s.AdvertInterval, &zero), cmp.Or(s.FloodAdvertInterval, &zero)
			s.PathHashSize, s.MultiAcks = cmp.Or(s.PathHashSize, &one), cmp.Or(s.MultiAcks, &zero)
			return s
		},
		Reconfigure: r.reconfigure,
		Authorise: func(password string) (Grant, bool) {
			switch password {
			case r.set.AdminPassword:
				return Grant{Permissions: PermAdmin}, true
			case r.set.GuestPassword:
				return Grant{Permissions: PermGuest, Shared: true}, true
			case r.set.ReadOnlyPassword:
				return Grant{Permissions: PermReadOnly, Shared: true}, true
			}
			return Grant{}, false
		},
	}
	for _, f := range tweak {
		f(&opts)
	}
	r.Server = New(opts, nil)
	return r
}

func (r *testServer) reconfigure(m func(*Settings)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.set
	c.Regions = slices.Clone(c.Regions)
	m(&c)
	full := config.DefaultConfig()
	full.Repeater = &config.RepeaterConfig{
		Name: cmp.Or(c.Name, "rp"), AdminPassword: cmp.Or(c.AdminPassword, "pw"), GuestPassword: c.GuestPassword, ReadOnlyPassword: c.ReadOnlyPassword,
		Regions: c.Regions, HomeRegion: c.HomeRegion, FloodScope: c.FloodScope,
	}
	if err := full.Validate(); err != nil {
		return err
	}
	r.set = c
	return nil
}

// putClient seeds the ACL with a client as it stands.
func (r *testServer) putClient(c Client) {
	r.admit(c.PubKey, false, func(cur *Client) bool { *cur = c; return true })
}

// onAir puts the server on a node whose radio records what it sends.
func (r *testServer) onAir(t *testing.T, id meshcore.LocalIdentity, opts ...node.Option) *recordingRadio {
	t.Helper()
	radio := &recordingRadio{}
	n := node.New(id, radio, opts...)
	t.Cleanup(n.Stop)
	r.SetNode(n)
	return radio
}

// recordingRadio is a TxRadio, so node.New sends straight to it and a test reads what went out.
type recordingRadio struct {
	mu   sync.Mutex
	sent [][]byte
}

func (r *recordingRadio) SendData(d []byte) error                             { r.record(d); return nil }
func (r *recordingRadio) SetDataHandler(func(*meshcore.Packet))               {}
func (r *recordingRadio) SetRawDataHandler(func([]byte, float32, int8, bool)) {}
func (r *recordingRadio) AddOutboundHandler(func([]byte))                     {}
func (r *recordingRadio) Close() error                                        { return nil }
func (r *recordingRadio) Enqueue(d []byte, _ uint8, _ time.Duration) bool     { r.record(d); return true }
func (r *recordingRadio) TxQueueLen() int                                     { return 0 }

func (r *recordingRadio) record(d []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, bytes.Clone(d))
}

func (r *recordingRadio) take() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.sent
	r.sent = nil
	return out
}
