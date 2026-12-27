package app

import (
	"strings"
	"testing"

	"github.com/OwlShack/OwlShack/internal/api"
	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/store"
)

// A relay save without relayPeers is refused rather than clearing the list; [] clears it.
func TestRepeaterRelaySaveRequiresRelayPeers(t *testing.T) {
	t.Parallel()
	b := newHealthBackend(t)
	ctx := t.Context()
	peer := strings.Repeat("ab", 32)
	cfg := config.DefaultConfig()
	cfg.Repeater = &config.RepeaterConfig{Name: "rp", AdminPassword: "pw", RelayPeers: []config.RelayPeer{{PubKey: peer, Mode: config.RelayPeerDedupe}}}
	if err := saveConfig(ctx, b.db, &cfg); err != nil {
		t.Fatal(err)
	}

	if err := b.UpdateRepeaterRelay(ctx, api.RepeaterRelayInput{}); err == nil || !strings.Contains(err.Error(), "relayPeers") {
		t.Errorf("save without relayPeers: got %v, want a relayPeers error", err)
	}
	rep, err := b.db.Repeater.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.RelayPeers) != 1 {
		t.Fatalf("refused save changed relay peers to %+v", rep.RelayPeers)
	}

	if err := b.UpdateRepeaterRelay(ctx, api.RepeaterRelayInput{RelayPeers: &[]store.RepeaterRelayPeer{}}); err != nil {
		t.Fatal(err)
	}
	if rep, err = b.db.Repeater.Get(ctx); err != nil || len(rep.RelayPeers) != 0 {
		t.Errorf("after an explicit []: peers=%+v err=%v, want none", rep.RelayPeers, err)
	}
}
