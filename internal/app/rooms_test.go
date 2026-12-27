package app

import (
	"bytes"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/node"

	"github.com/OwlShack/OwlShack/internal/api"
	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/node/companion"
	"github.com/OwlShack/OwlShack/internal/node/repeater"
	"github.com/OwlShack/OwlShack/internal/store"
)

// airModem keeps every transmission and can hand one back as heard over the air.
type airModem struct {
	mu   sync.Mutex
	sent [][]byte
	rx   func([]byte, float32, int8, bool)
}

func (m *airModem) SendData(b []byte) error {
	m.mu.Lock()
	m.sent = append(m.sent, bytes.Clone(b))
	m.mu.Unlock()
	return nil
}
func (m *airModem) SetDataHandler(h func([]byte, float32, int8, bool)) {
	m.mu.Lock()
	m.rx = h
	m.mu.Unlock()
}
func (m *airModem) AddOutboundHandler(func([]byte)) {}

func (m *airModem) count(typ byte) (n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.sent {
		if pkt, err := meshcore.PacketFromBytes(b); err == nil && pkt.PayloadType() == typ {
			n++
		}
	}
	return n
}

// echo hands back every flood of typ sent so far, as a repeater at 9 dB passed it on.
func (m *airModem) echo(typ byte) {
	m.mu.Lock()
	sent, rx := slices.Clone(m.sent), m.rx
	m.mu.Unlock()
	for _, b := range sent {
		pkt, err := meshcore.PacketFromBytes(b)
		if err != nil || pkt.PayloadType() != typ || !pkt.IsRouteFlood() {
			continue
		}
		pkt.PathLength, pkt.Path = meshcore.MakePathLen(1, 1), []byte{0xEE}
		if out, err := pkt.ToBytes(); err == nil {
			rx(out, 9, -60, true)
		}
	}
}

func eventually(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(within); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// roomRig is a backend whose reload rebuilds the rooms from the tables, as the supervisor's does.
func roomRig(t *testing.T, m node.Modem) *backend {
	t.Helper()
	b, st := regionBackend(t)
	b.stats, b.mux = &countingStats{}, node.NewRadioMux(m)
	t.Cleanup(b.mux.Stop)
	t.Cleanup(func() { b.rooms.stop() })
	var cur *config.Config
	b.reload = func() error {
		next, err := readConfigFromTables(t.Context(), st)
		if err != nil {
			return err
		}
		b.rooms = reloadRooms(t.Context(), cur, next, b.rooms, roomDeps{mux: b.mux, db: st, stats: b.stats, reload: func() error { return b.reload() }})
		cur = next
		return nil
	}
	return b
}

func addHostedRoom(t *testing.T, b *backend, name string) int64 {
	t.Helper()
	id, err := b.CreateRoom(t.Context(), api.RoomCreateInput{Name: name, AdminPassword: "boss", GuestPassword: "join"})
	if err != nil {
		t.Fatal(err)
	}
	if b.rooms.running[id] == nil {
		t.Fatalf("%s is not running: %+v", name, b.rooms.problems)
	}
	return id
}

// roomSettings is the room's stored settings as the form sends them back.
func roomSettings(t *testing.T, b *backend, id int64) api.RoomInput {
	t.Helper()
	r, err := b.db.Rooms.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return api.RoomInput{Name: r.Name, AllowReadOnly: r.AllowReadOnly, KeepPosts: &r.KeepPosts}
}

func opStatus(t *testing.T, err error) int {
	t.Helper()
	var op *api.StatusError
	if !errors.As(err, &op) {
		t.Fatalf("error %v carries no status", err)
	}
	return op.Status
}

func TestReloadRooms_OnlyTheEditedOneRestarts(t *testing.T) {
	t.Parallel()
	b := roomRig(t, silentModem{})
	one, two := addHostedRoom(t, b, "one"), addHostedRoom(t, b, "two")
	first, second := b.rooms.running[one], b.rooms.running[two]

	wild, no := "*", false
	blank := ""
	regions := api.RoomRegionsInput{Regions: []api.RoomRegionInput{{Name: "*", Parent: &blank, DenyFlood: &no}, {Name: "nz", Parent: &wild, DenyFlood: &no}}, HomeRegion: "nz", FloodScope: "region:nz"}
	if err := b.SetRoomRegions(t.Context(), one, regions); err != nil {
		t.Fatal(err)
	}
	if b.rooms.running[one] != first || b.rooms.running[two] != second {
		t.Fatal("a region change restarted a room")
	}

	in := roomSettings(t, b, one)
	in.Name = "renamed"
	if err := b.UpdateRoom(t.Context(), one, in); err != nil {
		t.Fatal(err)
	}
	if b.rooms.running[one] == first || b.rooms.running[one].Name() != "renamed" {
		t.Error("a renamed room was left as it was")
	}
	if b.rooms.running[two] != second {
		t.Error("editing one room restarted the other")
	}
	row, err := b.db.Rooms.Get(t.Context(), one)
	if err != nil {
		t.Fatal(err)
	}
	if row.AdminPassword != "boss" || row.GuestPassword != "join" || row.HomeRegion != "nz" || row.FloodScope != "region:nz" || len(row.Regions) != 2 {
		t.Errorf("a settings save changed what it did not carry: %+v", row)
	}

	if err := b.DeleteRoom(t.Context(), one); err != nil {
		t.Fatal(err)
	}
	if len(b.rooms.running) != 1 || b.rooms.running[two] != second {
		t.Errorf("running %v after a delete, want the other alone and untouched", b.rooms.running)
	}
}

// A room that cannot start is reported by name while the others run.
func TestReloadRooms_OneThatFailsIsReported(t *testing.T) {
	t.Parallel()
	b := roomRig(t, silentModem{})
	good := addHostedRoom(t, b, "good")
	running := b.rooms.running[good]
	row := store.Room{Name: "broken", PrivateKey: "zz", AdminPassword: "x", KeepPosts: 500, FloodScope: "everywhere"}
	var err error
	b.db.WriteSync(func() { err = b.db.Rooms.Create(t.Context(), &row) })
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := readConfigFromTables(t.Context(), b.db)
	if err != nil {
		t.Fatal(err)
	}
	b.rooms = reloadRooms(t.Context(), nil, cfg, hostedRooms{}, roomDeps{mux: b.mux, db: b.db, stats: b.stats})
	running.Stop()

	if len(b.rooms.running) != 1 || b.rooms.running[good] == nil {
		t.Fatalf("running %v, want the good one alone", b.rooms.running)
	}
	list, err := b.Rooms(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range list {
		if r.Running != (r.ID == good) || (r.Problem == "") != r.Running {
			t.Errorf("%s: running %v problem %q", r.Name, r.Running, r.Problem)
		}
	}
	if !slices.ContainsFunc(b.health(time.Now(), &radioActivity{}, nil).Problems, func(p string) bool { return strings.HasPrefix(p, "the room broken did not start: ") }) {
		t.Error("the health page does not name the room that failed")
	}
	if _, err := b.PostToRoom(t.Context(), row.ID, "hi"); opStatus(t, err) != http.StatusConflict {
		t.Errorf("posting to it: %v, want a conflict", err)
	}
}

func TestRooms_RadioDown(t *testing.T) {
	t.Parallel()
	b := roomRig(t, silentModem{})
	id := addHostedRoom(t, b, "one")
	if _, err := b.PostToRoom(t.Context(), id, "hello"); err != nil {
		t.Fatal(err)
	}
	b.rooms.stop()
	b.rooms, b.stats = hostedRooms{}, nil
	list, err := b.Rooms(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	if r := list[0]; r.Running || r.Problem != "the radio is not connected" || r.Posts != 1 || r.LastPostAt == nil {
		t.Errorf("status %+v", r)
	}
	posts, err := b.RoomPosts(t.Context(), id, 1<<62, 10)
	if err != nil || len(posts) != 1 || !posts[0].Own || posts[0].AuthorName != "one" {
		t.Errorf("posts %+v (%v), want them readable", posts, err)
	}
	if err := b.AdvertiseRoom(t.Context(), id, true); opStatus(t, err) != http.StatusConflict {
		t.Errorf("advert: %v, want a conflict", err)
	}
	if err := b.AdvertiseRoom(t.Context(), id+1, true); opStatus(t, err) != http.StatusNotFound {
		t.Errorf("advert for no room: %v, want not found", err)
	}
	if err := b.DeleteRoomPost(t.Context(), id, posts[0].ID); err != nil {
		t.Error(err)
	}
	if err := b.DeleteRoomPost(t.Context(), id, posts[0].ID); opStatus(t, err) != http.StatusNotFound {
		t.Errorf("deleting it again: %v, want not found", err)
	}
}

func TestRooms_ConfigRefusals(t *testing.T) {
	t.Parallel()
	b := roomRig(t, silentModem{})
	id := addHostedRoom(t, b, "one")
	key := b.rooms.running[id].Node().Identity().PublicKey()
	row, err := b.db.Rooms.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	str := func(s string) *string { return &s }
	num := func(n int) *int { return &n }
	for name, in := range map[string]api.RoomCreateInput{
		"no name":           {AdminPassword: "x"},
		"no admin password": {Name: "two"},
		"long password":     {Name: "two", AdminPassword: strings.Repeat("a", 16)},
		"same name":         {Name: "one", AdminPassword: "x"},
		"same key":          {Name: "two", AdminPassword: "x", PrivateKey: &row.PrivateKey},
		"blank key":         {Name: "two", AdminPassword: "x", PrivateKey: str("")},
		"bad key":           {Name: "two", AdminPassword: "x", PrivateKey: str("zz")},
	} {
		if _, err := b.CreateRoom(t.Context(), in); err == nil {
			t.Errorf("create with %s was accepted", name)
		}
	}
	for name, change := range map[string]func(*api.RoomInput){
		"no posts kept":        func(in *api.RoomInput) { in.KeepPosts = num(0) },
		"too many posts":       func(in *api.RoomInput) { in.KeepPosts = num(1 << 30) },
		"blank admin password": func(in *api.RoomInput) { in.AdminPassword = str("") },
		"path hash size":       func(in *api.RoomInput) { in.PathHashSize = num(9) },
		"multi acks":           func(in *api.RoomInput) { in.MultiAcks = num(256) },
		"half a position":      func(in *api.RoomInput) { lat := 1.0; in.Latitude = &lat },
		"advert interval":      func(in *api.RoomInput) { in.AdvertInterval = num(7) },
	} {
		in := roomSettings(t, b, id)
		change(&in)
		if err := b.UpdateRoom(t.Context(), id, in); err == nil {
			t.Errorf("update with %s was accepted", name)
		}
	}
	yes := true
	region := func(name, parent string) api.RoomRegionInput {
		return api.RoomRegionInput{Name: name, Parent: &parent, DenyFlood: &yes}
	}
	for name, in := range map[string]api.RoomRegionsInput{
		"a parent not listed": {Regions: []api.RoomRegionInput{region("akl", "nz")}, HomeRegion: "*", FloodScope: "everywhere"},
		"no parent":           {Regions: []api.RoomRegionInput{region("akl", "")}, HomeRegion: "*", FloodScope: "everywhere"},
		"a parent left out":   {Regions: []api.RoomRegionInput{{Name: "akl", DenyFlood: &yes}}, HomeRegion: "*", FloodScope: "everywhere"},
		"denyFlood left out":  {Regions: []api.RoomRegionInput{{Name: "akl", Parent: str("*")}}, HomeRegion: "*", FloodScope: "everywhere"},
		"home not listed":     {HomeRegion: "nz", FloodScope: "everywhere"},
		"no home":             {FloodScope: "everywhere"},
		"scope not listed":    {HomeRegion: "*", FloodScope: "region:nz"},
		"inherit":             {HomeRegion: "*", FloodScope: "inherit"},
	} {
		if err := b.SetRoomRegions(t.Context(), id, in); err == nil {
			t.Errorf("regions with %s were accepted", name)
		}
	}
	if err := b.SetRoomMember(t.Context(), id, hex.EncodeToString(key[:]), 2); opStatus(t, err) != http.StatusNotFound {
		t.Errorf("a role for a stranger: %v, want not found", err)
	}
	if after, err := b.db.Rooms.Get(t.Context(), id); err != nil || after.Name != row.Name || after.KeepPosts != row.KeepPosts || len(after.Regions) != len(row.Regions) {
		t.Errorf("a refused save changed the room: %+v", after)
	}
}

// The form sends back what it was shown, so the defaults it shows must save without restarting the room.
func TestRooms_DefaultsAreShownAndNullRestoresThem(t *testing.T) {
	t.Parallel()
	b := roomRig(t, silentModem{})
	id := addHostedRoom(t, b, "one")
	running := b.rooms.running[id]
	shown := func() store.Room {
		rows, err := b.RoomConfigs(t.Context())
		if err != nil || len(rows) != 1 {
			t.Fatalf("%v %v", rows, err)
		}
		return rows[0]
	}
	r := shown()
	if *r.AdvertInterval != 0 || *r.FloodAdvertInterval != config.DefaultFloodAdvertIntervalSecs || *r.MultiAcks != 0 || r.KeepPosts != config.DefaultKeepPosts || r.PathHashSize != nil {
		t.Errorf("shown %+v, want the defaults, and a path hash size that inherits", r)
	}
	in := api.RoomInput{Name: r.Name, AdvertInterval: r.AdvertInterval, FloodAdvertInterval: r.FloodAdvertInterval, MultiAcks: r.MultiAcks, KeepPosts: &r.KeepPosts}
	if err := b.UpdateRoom(t.Context(), id, in); err != nil {
		t.Fatal(err)
	}
	if b.rooms.running[id] != running {
		t.Error("saving what was shown restarted the room")
	}
	keep := 40
	in.KeepPosts, in.MultiAcks = &keep, new(1)
	if err := b.UpdateRoom(t.Context(), id, in); err != nil {
		t.Fatal(err)
	}
	in.KeepPosts, in.MultiAcks = nil, nil
	if err := b.UpdateRoom(t.Context(), id, in); err != nil {
		t.Fatal(err)
	}
	if r := shown(); r.KeepPosts != config.DefaultKeepPosts || *r.MultiAcks != 0 {
		t.Errorf("null left keepPosts %d and multiAcks %d, want the defaults", r.KeepPosts, *r.MultiAcks)
	}
}

func hostedCompanion(t *testing.T, b *backend, name string, seed string, mut func(*config.CompanionConfig)) *companion.Companion {
	t.Helper()
	row := store.Companion{Name: name}
	var err error
	b.db.WriteSync(func() { err = b.db.Companions.Create(t.Context(), &row) })
	if err != nil {
		t.Fatal(err)
	}
	zero := 0
	cfg := config.CompanionConfig{ID: row.ID, Name: name, PrivateKey: strings.Repeat(seed, 32), AdvertInterval: &zero, FloodScope: config.ScopeEverywhere}
	if mut != nil {
		mut(&cfg)
	}
	c, err := companion.NewCompanion(cfg, b.mux, b.db, nil, nil, nil, func(*meshcore.Packet) string { return "everywhere" })
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Stop() })
	return c
}

// Two of our companions use one of two rooms we host, over the one radio.
func TestRooms_JoinPostPushWithOurOwnCompanions(t *testing.T) {
	t.Parallel()
	modem := &airModem{}
	b := roomRig(t, modem)
	one, two := addHostedRoom(t, b, "one"), addHostedRoom(t, b, "two")
	alice, bob := hostedCompanion(t, b, "alice", "a1", nil), hostedCompanion(t, b, "bob", "b2", nil)

	for _, id := range []int64{one, two} {
		if err := b.AdvertiseRoom(t.Context(), id, false); err != nil {
			t.Fatal(err)
		}
	}
	keyOf := func(id int64) string {
		return hex.EncodeToString(b.rooms.running[id].Node().Identity().PublicKeyBytes())
	}
	key, key2 := keyOf(one), keyOf(two)
	known := func(c *companion.Companion, k string) bool {
		raw, _ := hex.DecodeString(k)
		return c.Node().Peers().Lookup([32]byte(raw)) != nil
	}
	eventually(t, "the companions to hear both rooms", 5*time.Second, func() bool {
		return known(alice, key) && known(alice, key2) && known(bob, key)
	})

	for _, c := range []*companion.Companion{alice, bob} {
		if res, err := c.Repeaters().SendRoomLogin(key, "join", 0, 10*time.Second); err != nil || !res.Success || res.IsAdmin {
			t.Fatalf("%s: login %+v (%v)", c.Name(), res, err)
		}
	}
	if res, err := alice.Repeaters().SendRoomLogin(key2, "boss", 0, 10*time.Second); err != nil || !res.IsAdmin {
		t.Fatalf("admin login to the second room: %+v (%v)", res, err)
	}
	if err := alice.SendContactMessage(key, "kia ora"); err != nil {
		t.Fatalf("alice's post: %v", err)
	}
	inbox := func(c *companion.Companion, k string) []string {
		msgs, err := b.db.Messages.List(t.Context(), c.ID(), "dm:"+k, 50, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range msgs {
			if m.Direction == "rx" {
				out = append(out, m.Text)
			}
		}
		return out
	}
	eventually(t, "bob to get the post", 20*time.Second, func() bool { return len(inbox(bob, key)) > 0 })
	eventually(t, "bob's ACK to move him up to date", 5*time.Second, func() bool {
		for _, m := range b.rooms.running[one].Members() {
			if m.Delivery != "upToDate" || m.PubKey == hex.EncodeToString(bob.Node().Identity().PublicKeyBytes()) && m.SyncSince == 0 {
				return false
			}
		}
		return true
	})
	if got := inbox(bob, key); !slices.Equal(got, []string{"kia ora"}) {
		t.Errorf("bob got %q", got)
	}
	if got := inbox(alice, key); len(got) != 0 {
		t.Errorf("alice was sent her own post: %q", got)
	}
	bobKey := hex.EncodeToString(bob.Node().Identity().PublicKeyBytes())
	if err := b.SetRoomMember(t.Context(), one, bobKey, 1); err != nil {
		t.Errorf("setting a member's role: %v", err)
	}
	if err := b.RemoveRoomMember(t.Context(), one, bobKey); err != nil {
		t.Error(err)
	}
	if err := b.RemoveRoomMember(t.Context(), one, bobKey); opStatus(t, err) != http.StatusNotFound {
		t.Errorf("removing bob twice: %v, want not found", err)
	}
	posts := func(id int64) int {
		p, err := b.RoomPosts(t.Context(), id, 1<<62, 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(p)
	}
	if posts(one) != 1 || posts(two) != 0 {
		t.Errorf("%d posts in the first room and %d in the second, want 1 and 0", posts(one), posts(two))
	}
	if n := len(b.rooms.running[two].Members()); n != 1 {
		t.Errorf("%d members in the second room, want alice alone", n)
	}
}

// Our own companions hear each other through the mux, so a post must still set each bot off once, however many echoes follow.
func TestSiblingBotsAnswerOnce(t *testing.T) {
	t.Parallel()
	modem := &airModem{}
	b := roomRig(t, modem)
	bot := func(match, reply string) func(*config.CompanionConfig) {
		return func(c *config.CompanionConfig) {
			chans := config.ChannelList{{Name: "#westest"}}
			c.Channels = &chans
			if match != "" {
				c.Triggers = &[]config.TriggerConfig{{Type: "group", Template: reply, Match: &[]string{match}, Channels: &config.ChannelList{{Name: "#westest"}}}}
			}
		}
	}
	person := hostedCompanion(t, b, "person", "a1", bot("", ""))
	first := hostedCompanion(t, b, "first", "b2", bot("ping", "one"))
	hostedCompanion(t, b, "second", "c3", bot("ping", "two"))
	if err := person.SendChannelMessage("#westest", "ping"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "both bots to answer", 15*time.Second, func() bool { return modem.count(meshcore.PayloadTypeGrpTxt) >= 3 })
	for range 3 {
		modem.echo(meshcore.PayloadTypeGrpTxt)
	}
	time.Sleep(3 * time.Second)
	if n := modem.count(meshcore.PayloadTypeGrpTxt); n != 3 {
		t.Errorf("%d channel packets sent, want the post and one answer from each bot", n)
	}
	b.db.WriteSync(func() {})
	msgs, err := b.db.Messages.List(t.Context(), first.ID(), "#westest", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	heard := map[string]int{}
	for _, m := range msgs {
		if m.Direction != "rx" {
			continue
		}
		heard[m.Text]++
		if m.SNR != nil {
			t.Errorf("%q stored with SNR %v, which was never measured", m.Text, *m.SNR)
		}
	}
	if heard["ping"] != 1 || heard["two"] != 1 || len(heard) != 2 {
		t.Errorf("the first bot stored %v, want each sibling's post once", heard)
	}
}

// What our own nodes send is not something a repeater heard over the air.
func TestRepeaterDoesNotCountItsSiblings(t *testing.T) {
	t.Parallel()
	modem := &airModem{}
	b := roomRig(t, modem)
	zero := 0
	rep, err := repeater.NewRepeater(config.RepeaterConfig{Name: "rp", PrivateKey: strings.Repeat("d4", 32), AdminPassword: "x", AdvertInterval: &zero, FloodAdvertInterval: &zero},
		b.mux, b.db, nil, repeater.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if err := rep.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rep.Stop() })
	c := hostedCompanion(t, b, "alice", "a1", nil)
	id := addHostedRoom(t, b, "one")
	if err := b.AdvertiseRoom(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	key := b.rooms.running[id].Node().Identity().PublicKey()
	eventually(t, "the repeater to learn the room", 5*time.Second, func() bool { return rep.Node().Peers().Lookup(key) != nil })
	eventually(t, "the companion to learn the room", 5*time.Second, func() bool { return c.Node().Peers().Lookup(key) != nil })
	time.Sleep(time.Second)
	if n := modem.count(meshcore.PayloadTypeAdvert); n != 1 {
		t.Errorf("%d adverts sent, want the room's own, not repeated by our repeater", n)
	}
	if n := rep.Counters().Received; n != 0 {
		t.Errorf("the repeater counted %d packets received from its own host", n)
	}
	b.db.WriteSync(func() {})
	if p, err := b.db.Peers.GetByPubKey(t.Context(), key[:]); err != nil || p == nil || p.SNR != nil || len(p.OutPath) != 0 {
		t.Errorf("the room is stored as %+v (%v), want direct with no SNR, as none was measured", p, err)
	}
}
