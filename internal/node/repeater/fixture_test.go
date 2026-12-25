package repeater

import (
	"cmp"
	"encoding/binary"
	"log/slog"
	"slices"
	"testing"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/node/server"
)

func board(f func() server.DeviceStats) Hooks { return Hooks{BoardStats: f} }

// testRepeater has no node or store, and changes its config as the app does: a validated copy, under the config lock.
func testRepeater(cfg config.RepeaterConfig, hooks ...Hooks) *Repeater {
	var h Hooks
	if len(hooks) > 0 {
		h = hooks[0]
	}
	var r *Repeater
	h.Reconfigure = func(m func(*config.RepeaterConfig)) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		c := r.cfg // like the app, mutate a copy rebuilt from storage, never the running slice
		c.Regions = slices.Clone(c.Regions)
		m(&c)
		// Validate as repeaterReconfigurer does, filling what these test configs leave out.
		v := c
		v.Name, v.AdminPassword = cmp.Or(v.Name, "rp"), cmp.Or(v.AdminPassword, "pw")
		full := config.DefaultConfig()
		full.Repeater = &v
		if err := full.Validate(); err != nil {
			return err
		}
		r.cfg = c
		return nil
	}
	r = newRepeater(cfg, slog.New(slog.DiscardHandler), nil, nil, nil, h)
	return r
}

// login sends a login over a direct route and drops the reply.
func login(t *testing.T, r *Repeater, radio *recordingRadio, client meshcore.LocalIdentity, password string, ts uint32) {
	t.Helper()
	self := r.Node().Identity()
	secret, err := client.SharedSecret(self.Identity)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := server.EncryptPayload(secret, func(mac [2]byte, enc []byte) ([]byte, error) {
		return (&meshcore.AnonReq{Destination: self.PublicKey()[0], EphemeralPubKey: client.PublicKey(), MAC: mac, EncryptedPayload: enc}).ToBytes()
	}, append(binary.LittleEndian.AppendUint32(nil, ts), password...))
	if err != nil {
		t.Fatal(err)
	}
	r.HandleAnonReq(&meshcore.Packet{Header: meshcore.MakeHeader(meshcore.RouteTypeDirect, meshcore.PayloadTypeAnonReq, 0), Payload: payload})
	if len(radio.take()) == 0 {
		t.Fatalf("login as %q got no reply", password)
	}
}
