package app

import (
	"bytes"
	"encoding/hex"
	"log/slog"
	"strings"
	"testing"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/node"

	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/monitor"
	"github.com/OwlShack/OwlShack/internal/node/companion"
	"github.com/OwlShack/OwlShack/internal/store"
	"github.com/OwlShack/OwlShack/internal/telemetry"
)

func TestMonitorKind(t *testing.T) {
	t.Parallel()
	c, err := companion.NewCompanion(config.CompanionConfig{ID: 1, Name: "home", PrivateKey: strings.Repeat("11", 32)},
		node.NewRadioMux(silentModem{}), newHealthBackend(t).db, nil, nil, nil, floodScopeOf)
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		name, contact, live string
		isRepeater          bool
		want                string
	}{
		{"repeater reflashed to a sensor", "SENSOR", "REPEATER", true, "sensor"},
		{"sensor reflashed to a repeater", "REPEATER", "SENSOR", false, "repeater"},
		{"repeater reflashed to a companion", "CHAT", "REPEATER", true, "companion"},
		{"never heard live", "SENSOR", "", false, "sensor"},
		{"contact without a type takes the live one", "", "SENSOR", false, "sensor"},
		{"no type anywhere, marked a repeater", "", "", true, "repeater"},
		{"no type anywhere", "", "", false, ""},
	} {
		pk := bytes.Repeat([]byte{byte(i + 1)}, meshcore.PubKeySize)
		if tc.live != "" {
			id, err := meshcore.NewIdentityFromBytes(pk)
			if err != nil {
				t.Fatal(err)
			}
			c.Node().Peers().Insert(&node.Peer{Identity: id, Name: "n", Type: tc.live})
		}
		ct := store.Contact{PeerPubKey: pk, Type: tc.contact, Metadata: store.ContactMetadata{IsRepeater: tc.isRepeater}}
		if name, _ := nodeIdentity(c, ct); tc.live != "" && name != "n" {
			t.Errorf("%s: a contact without a name got %q, want the live one", tc.name, name)
		}
		if got := monitorKind(c, ct); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

type noBroadcast struct{}

func (noBroadcast) Broadcast(string, any) {}

// A board reflashed, renamed and with its clock reset is polled and stored under its new role and name, while the live table keeps the old.
func TestMonitorFollowsAReflashedBoard(t *testing.T) {
	t.Parallel()
	db := newHealthBackend(t).db
	ctx := t.Context()
	pk := bytes.Repeat([]byte{0x5e}, meshcore.PubKeySize)
	comp := store.Companion{Name: "home"}
	var err error
	db.WriteSync(func() {
		if err = db.Companions.Create(ctx, &comp); err != nil {
			return
		}
		if err = db.Contacts.Add(ctx, comp.ID, pk, "Old", "REPEATER"); err != nil {
			return
		}
		if err = db.Contacts.UpdateMetadata(ctx, comp.ID, pk, store.ContactMetadata{IsRepeater: true, Monitor: true, MonitorPush: true, MonitorPushDeltas: watchTemp}); err != nil {
			return
		}
		err = db.Contacts.RefreshFromAdvert(ctx, pk, "New", "SENSOR", 0, 0, 0, 0, time.Now(), 1, false)
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := companion.NewCompanion(config.CompanionConfig{ID: comp.ID, Name: "home", PrivateKey: strings.Repeat("11", 32)},
		node.NewRadioMux(silentModem{}), db, nil, nil, nil, floodScopeOf)
	if err != nil {
		t.Fatal(err)
	}
	id, err := meshcore.NewIdentityFromBytes(pk)
	if err != nil {
		t.Fatal(err)
	}
	c.Node().Peers().Insert(&node.Peer{Identity: id, Name: "Old", Type: "REPEATER", LastAdvertTimestamp: 1 << 30})
	reg := newCompanionRegistry()
	reg.byName = map[string]*companion.Companion{"home": c}

	targets, err := newContactLister(reg, db)(ctx)
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets %+v, %v", targets, err)
	}
	if targets[0].Kind != "sensor" || targets[0].Name != "New" {
		t.Errorf("polled as %q %q, want sensor New", targets[0].Kind, targets[0].Name)
	}
	// Status is not a companion's to answer, so this poll sends nothing.
	targets[0].Probes = []string{"status"}
	if res, err := newCompanionCollector(reg, nil).Collect(ctx, targets[0]); err != nil || res.Name != "New" {
		t.Errorf("poll result %+v, %v, want the name New", res, err)
	}

	pushRecorder(monitor.New(db, noBroadcast{}, nil, slog.New(slog.DiscardHandler)), db)(c, hex.EncodeToString(pk), &telemetry.Telemetry{})
	db.WriteSync(func() {}) // waits out the async write queued before it
	states, err := db.Metrics.ListNodeStates(ctx)
	if err != nil || len(states) != 1 || states[0].Name != "New" || states[0].Kind != "sensor" {
		t.Errorf("stored %+v, %v, want sensor New", states, err)
	}
}
