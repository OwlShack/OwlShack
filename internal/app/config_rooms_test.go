package app

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/store"
)

func roomStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func importRooms(t *testing.T, st *store.Store, yaml string) *config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := importConfigFile(t.Context(), st, path, false)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func roomPosts(t *testing.T, st *store.Store, id int64) int {
	t.Helper()
	posts, err := st.RoomPosts.ListBefore(t.Context(), id, math.MaxInt64, 10)
	if err != nil {
		t.Fatal(err)
	}
	return len(posts)
}

func addRoomPost(t *testing.T, st *store.Store, id int64) {
	t.Helper()
	if err := st.RoomPosts.Insert(t.Context(), &store.RoomPost{RoomID: id, Author: bytes.Repeat([]byte{1}, 32), Text: "hi", PostTimestamp: 1, ReceivedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func TestRooms_ConfigTablesRoundTrip(t *testing.T) {
	t.Parallel()
	st := roomStore(t)
	deg := func(v float64) *float64 { return &v }
	want := config.RoomConfig{
		Name: "lounge", PrivateKey: strings.Repeat("ab", 32), Latitude: deg(-41.3), Longitude: deg(174.8),
		AdvertInterval: ptr(3600), FloodAdvertInterval: ptr(10800), PathHashSize: ptr(2), MultiAcks: ptr(1), OwnerInfo: "me",
		AdminPassword: "boss", GuestPassword: "hello", AllowReadOnly: true, KeepPosts: ptr(64),
		Regions: []config.RepeaterRegion{{Name: "nz", Parent: "*", DenyFlood: true}}, HomeRegion: "nz", FloodScope: "region:nz",
	}
	cfg := config.DefaultConfig()
	cfg.Rooms = []config.RoomConfig{want}
	if err := saveConfig(t.Context(), st, &cfg); err != nil {
		t.Fatal(err)
	}
	got, err := loadConfigFromDB(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	want.ID = 1
	if len(got.Rooms) != 1 || !reflect.DeepEqual(got.Rooms[0], want) {
		t.Errorf("got  %+v\nwant %+v", got.Rooms, want)
	}
	row, err := st.Rooms.Get(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if pub, _ := config.PubKeyHexFromSeed(want.PrivateKey); row.PubKey != pub {
		t.Errorf("stored pubkey %q, want %q", row.PubKey, pub)
	}
}

// A save of the whole config keeps each room's row by id, then key, then name, or its posts would cascade away.
func TestRooms_WholeConfigSaveKeepsPosts(t *testing.T) {
	t.Parallel()
	keyA, keyB, keyC := strings.Repeat("a1", 32), strings.Repeat("b2", 32), strings.Repeat("c3", 32)
	room := func(name, key string) string {
		return "  - {name: " + name + ", privateKey: \"" + key + "\", adminPassword: boss}\n"
	}
	for _, tc := range []struct {
		name, file string
		a, b       int // posts left of each room's one
	}{
		{"unchanged", room("a", keyA) + room("b", keyB), 1, 1},
		{"renamed, known by key", room("z", keyA) + room("b", keyB), 1, 1},
		{"names swapped", room("b", keyA) + room("a", keyB), 1, 1},
		{"new key, known by name", room("a", keyC) + room("b", keyB), 1, 1},
		{"one left out", room("b", keyB), 0, 1},
		{"one replaced", room("z", keyC) + room("b", keyB), 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := roomStore(t)
			cfg := importRooms(t, st, "rooms:\n"+room("a", keyA)+room("b", keyB))
			a, b := cfg.Rooms[0].ID, cfg.Rooms[1].ID
			addRoomPost(t, st, a)
			addRoomPost(t, st, b)
			importRooms(t, st, "rooms:\n"+tc.file)
			if gotA, gotB := roomPosts(t, st, a), roomPosts(t, st, b); gotA != tc.a || gotB != tc.b {
				t.Errorf("posts left: a %d, b %d, want %d and %d", gotA, gotB, tc.a, tc.b)
			}
		})
	}

	t.Run("renamed with a new key, known by id", func(t *testing.T) {
		t.Parallel()
		st := roomStore(t)
		cfg := importRooms(t, st, "rooms:\n"+room("a", keyA))
		addRoomPost(t, st, cfg.Rooms[0].ID)
		cfg.Rooms[0].Name, cfg.Rooms[0].PrivateKey = "z", keyC
		if err := saveConfig(t.Context(), st, cfg); err != nil {
			t.Fatal(err)
		}
		if n := roomPosts(t, st, cfg.Rooms[0].ID); n != 1 {
			t.Errorf("%d posts left, want 1", n)
		}
	})
}

// A backup taken without keys restores rooms that need new ones, and they keep their posts.
func TestRooms_MissingKeysAreMinted(t *testing.T) {
	t.Parallel()
	st := roomStore(t)
	cfg := importRooms(t, st, "rooms:\n  - {name: a, adminPassword: boss}\n  - {name: b, adminPassword: boss}\n")
	id := cfg.Rooms[0].ID
	addRoomPost(t, st, id)
	for _, r := range cfg.Rooms {
		row, err := st.Rooms.Get(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		row.PrivateKey = ""
		if err := st.Rooms.Update(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	got, err := resolveConfig(t.Context(), st, "")
	if err != nil {
		t.Fatal(err)
	}
	row, err := st.Rooms.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if pub, _ := config.PubKeyHexFromSeed(got.Rooms[0].PrivateKey); pub == "" || row.PubKey != pub {
		t.Errorf("key %q, stored pubkey %q; want a new pair", got.Rooms[0].PrivateKey, row.PubKey)
	}
	if n := roomPosts(t, st, id); n != 1 {
		t.Errorf("%d posts left, want 1", n)
	}
}

// Another config edit is validated against the stored rooms too.
func TestRooms_CountInOtherEdits(t *testing.T) {
	t.Parallel()
	st := roomStore(t)
	cfg := importRooms(t, st, "rooms:\n  - {name: a, adminPassword: boss}\n")
	err := writeConfigTx(t.Context(), st, nil, func(rows *configRows) error {
		rows.companions = append(rows.companions, store.Companion{Name: "c", PrivateKey: cfg.Rooms[0].PrivateKey})
		return assembleFromRows(rows).Validate()
	})
	if err == nil || !strings.Contains(err.Error(), "share the same privateKey") {
		t.Errorf("a companion took a room's key: %v", err)
	}
}
