package room

import (
	"encoding/binary"
	"encoding/hex"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/meshtext"
	"github.com/OwlShack/OwlShack/internal/node/server"
	"github.com/OwlShack/OwlShack/internal/store"
)

const (
	direct = meshcore.RouteTypeDirect
	flood  = meshcore.RouteTypeFlood
)

func readOnlyAllowed(c *config.RoomConfig) { c.AllowReadOnly = true }

func (g *rig) posts() []store.RoomPost {
	g.t.Helper()
	g.settle()
	posts, err := g.st.RoomPosts.ListBefore(g.t.Context(), g.cfg.ID, math.MaxInt64, 1000)
	if err != nil {
		g.t.Fatal(err)
	}
	slices.Reverse(posts)
	return posts
}

func texts(posts []store.RoomPost) []string {
	var out []string
	for _, p := range posts {
		out = append(out, p.Text)
	}
	return out
}

func TestLoginRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, password string
		readOnly       bool
		admin, perms   byte // of the reply; admin 0xFF for silence
	}{
		{"admin", "boss", false, 1, 3},
		{"room password", "join", false, 0, 2},
		{"wrong password", "nope", false, 0xFF, 0},
		{"wrong password where reading is open", "nope", true, 2, 0},
		{"a stranger's blank password", "", false, 0xFF, 0},
	} {
		g := newRig(t, func(c *config.RoomConfig) { c.AllowReadOnly = tc.readOnly })
		got := g.client(1).login(tc.password, 0, direct)
		if tc.admin == 0xFF {
			if got != nil {
				t.Errorf("%s: answered %x, want silence", tc.name, got)
			}
			continue
		}
		if len(got) < 9 || got[0] != 0 || got[1] != 0 || got[2] != tc.admin || got[3] != tc.perms || got[8] != 1 {
			t.Errorf("%s: reply %x, want admin byte %d, permissions %d, level 1", tc.name, got, tc.admin, tc.perms)
		}
	}
}

func TestBlankRoomPasswordLetsAnyonePost(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(c *config.RoomConfig) { c.GuestPassword = "" })
	c := g.client(1)
	if got := c.login("", 0, direct); got == nil || got[3] != 2 {
		t.Fatalf("reply %x, want read-write", got)
	}
	c.post("kia ora")
	if got := texts(g.posts()); !slices.Equal(got, []string{"kia ora"}) {
		t.Errorf("posts %q", got)
	}
}

func TestLoginReplayAndReauth(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	c := g.client(1)
	c.login("join", 500, direct)
	c.ts--
	if got := c.login("join", 900, direct); got != nil {
		t.Errorf("a repeated login timestamp was answered: %x", got)
	}
	if _, since, _ := c.member(); since != 500 {
		t.Errorf("sync_since %d after a replay, want 500", since)
	}
	if got := c.login("", 900, direct); got == nil || got[3] != 2 {
		t.Errorf("reauth reply %x, want the role kept", got)
	}
	if _, since, _ := c.member(); since != 500 {
		t.Errorf("sync_since %d after a blank-password login, want it left at 500", since)
	}
	c.login("join", 900, direct)
	if _, since, _ := c.member(); since != 900 {
		t.Errorf("sync_since %d after a full login, want 900", since)
	}
}

func TestPostAndAck(t *testing.T) {
	t.Parallel()
	for name, acks := range map[string]int{"plain": 0, "multi": 1} {
		g := newRig(t, func(c *config.RoomConfig) { c.MultiAcks = &acks })
		c := g.client(1)
		c.login("join", 0, flood) // gives the room a route
		sent := c.post("hello")
		key := c.key()
		want := binary.LittleEndian.AppendUint32(nil, meshcore.CalcAckHash(append(binary.LittleEndian.AppendUint32(nil, c.ts), "\x00hello"...), key[:]))
		if acks == 1 {
			if len(sent) != 2 || sent[0].pkt.PayloadType() != meshcore.PayloadTypeMultiPart || string(sent[0].pkt.Payload) != "\x13"+string(want) || sent[0].delay != 200*time.Millisecond {
				t.Fatalf("%s: sent %+v, want a multi-ack at 200 ms first", name, sent)
			}
			sent = sent[1:]
			if sent[0].delay != 500*time.Millisecond {
				t.Errorf("plain ACK after %v, want 500ms", sent[0].delay)
			}
		}
		if len(sent) != 1 || sent[0].pkt.PayloadType() != meshcore.PayloadTypeAck || string(sent[0].pkt.Payload) != string(want) || !sent[0].pkt.IsRouteDirect() {
			t.Fatalf("%s: sent %+v, want one direct ACK %x", name, sent, want)
		}
		if got := texts(g.posts()); !slices.Equal(got, []string{"hello"}) {
			t.Errorf("%s: posts %q", name, got)
		}
		if again := c.text(c.ts, 1, "hello"); len(again) == 0 {
			t.Errorf("%s: a retry was not acknowledged", name)
		}
		if got := g.posts(); len(got) != 1 {
			t.Errorf("%s: a retry made it %d posts", name, len(got))
		}
		if old := c.text(c.ts-1, 0, "old"); len(old) != 0 {
			t.Errorf("%s: a stale text was answered", name)
		}
	}
}

func TestAckFloodsWithoutARoute(t *testing.T) {
	t.Parallel()
	acks := 1
	g := newRig(t, func(c *config.RoomConfig) { c.MultiAcks = &acks })
	c := g.client(1)
	c.login("join", 0, direct)
	if sent := c.post("hello"); len(sent) != 1 || !sent[0].pkt.IsRouteFlood() || sent[0].pkt.PayloadType() != meshcore.PayloadTypeAck {
		t.Errorf("sent %+v, want one flooded ACK and no multi-ack", sent)
	}
}

func TestGuestCannotPostOrCommand(t *testing.T) {
	t.Parallel()
	g := newRig(t, readOnlyAllowed)
	c := g.client(1)
	c.login("looking", 0, direct)
	if sent := c.post("hi"); len(sent) != 0 {
		t.Errorf("a guest's post was answered: %+v", sent)
	}
	c.ts++
	if sent := c.text(c.ts, meshcore.TxtTypeCLIData<<2, "ver"); len(sent) != 0 {
		t.Errorf("a guest's command was answered: %+v", sent)
	}
	if got := g.posts(); len(got) != 0 {
		t.Errorf("%d posts, want none", len(got))
	}
}

func TestMemberCannotCommand(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	c := g.client(1)
	c.login("join", 0, direct)
	c.ts++
	if sent := c.text(c.ts, meshcore.TxtTypeCLIData<<2, "get guest.password"); len(sent) != 0 {
		t.Errorf("answered %+v", sent)
	}
}

func TestLongPostIsCutBetweenCharacters(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	c := g.client(1)
	c.login("join", 0, direct)
	c.post(strings.Repeat("a", meshtext.MaxRoomPost-1) + "ā")
	got := g.posts()[0].Text
	if got != strings.Repeat("a", meshtext.MaxRoomPost-1) || !utf8.ValidString(got) {
		t.Errorf("stored %d bytes %q", len(got), got)
	}
	if _, err := g.room.Post(strings.Repeat("a", meshtext.MaxRoomPost+1)); err == nil {
		t.Error("the page could post what no member would get whole")
	}
	if _, err := g.room.Post("a\x07"); err == nil {
		t.Error("the page could post text 1.19 nodes drop")
	}
	if _, err := g.room.Post(" "); err == nil {
		t.Error("the page could post nothing")
	}
}

func (c *client) command(cmd string) string {
	c.t.Helper()
	c.ts++
	for _, f := range c.text(c.ts, meshcore.TxtTypeCLIData<<2, cmd) {
		if f.pkt.PayloadType() == meshcore.PayloadTypeTxtMsg {
			if post, _, ok := c.open(f); ok {
				return string(post.Text)
			}
		}
	}
	return ""
}

func TestAdminCommandsAndPosts(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	c := g.client(1)
	c.login("boss", 0, direct)
	for cmd, want := range map[string]string{
		"get role": "> room_server", "set repeat on": "ERR - repeat now deprecated", "get repeat": "> off",
		"room.post": "ERR empty message", "get allow.read.only": "> off", "get guest.password": "> join",
		"set allow.read.only on": server.NoConfigChanges, "get ro.password": server.NotSupported,
	} {
		if got := c.command(cmd); got != want {
			t.Errorf("%s: %q, want %q", cmd, got, want)
		}
	}
	if got := c.command("room.post  from the room"); got != "OK" {
		t.Errorf("room.post: %q", got)
	}
	c.post("ver") // plain text from an admin is a post, never a command
	posts := g.posts()
	if got := texts(posts); !slices.Equal(got, []string{"from the room", "ver"}) {
		t.Fatalf("posts %q", got)
	}
	self := g.room.Node().Identity().PublicKey()
	if string(posts[0].Author) != string(self[:]) {
		t.Error("room.post was not written as the room")
	}
}

func TestPushTimingAndOrder(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	author, reader := g.client(1), g.client(2)
	author.login("join", 0, flood)
	reader.login("join", 0, flood)
	author.post("one")
	author.post("two")
	if early := g.run(5900 * time.Millisecond); len(early) != 0 {
		t.Fatalf("pushed %d before a post was 6 s old", len(early))
	}
	pushed := g.run(1500 * time.Millisecond)
	if len(pushed) != 1 {
		t.Fatalf("pushed %d, want one until it is acknowledged", len(pushed))
	}
	post, plain, ok := reader.open(pushed[0])
	if !ok {
		t.Fatal("the push went to the author")
	}
	key := author.key()
	if string(post.Text) != "one" || string(post.Author) != string(key[:4]) || int64(post.Timestamp) != g.posts()[0].PostTimestamp || plain[4]>>2 != 2 {
		t.Errorf("push %+v, want the oldest post, signed by its author", post)
	}
	if !pushed[0].pkt.IsRouteDirect() {
		t.Error("the push flooded with a route known")
	}
	if d, since, n := reader.member(); d != DeliveryWaiting || since != 0 || n != 2 {
		t.Errorf("before the ACK: %s, sync_since %d, %d waiting; sync_since must move only on an ACK", d, since, n)
	}
	reader.ack(plain)
	if got := reader.collect(5 * time.Second); !slices.Equal(got, []string{"two"}) {
		t.Errorf("then pushed %q, want two", got)
	}
	if d, _, n := reader.member(); d != DeliveryUpToDate || n != 0 {
		t.Errorf("after both: %s with %d waiting", d, n)
	}
	if wait, busy := g.room.step(t.Context()); busy {
		t.Errorf("an idle room still wakes every %v", wait)
	}
}

// The three ways an ACK reaches a node.
func TestAckInAPathOrMultiAck(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"path", "multi", "wrong"} {
		g := newRig(t, nil)
		c := g.client(1)
		c.login("join", 0, direct)
		if _, err := g.room.Post("hello"); err != nil {
			t.Fatal(err)
		}
		pushed := g.run(8 * time.Second)
		if len(pushed) != 1 || !pushed[0].pkt.IsRouteFlood() {
			t.Fatalf("%s: pushed %+v, want one flood", how, pushed)
		}
		_, plain, _ := c.open(pushed[0])
		crc := binary.LittleEndian.AppendUint32(nil, c.ackCRC(plain))
		switch how {
		case "path":
			body, err := (&meshcore.PathPayload{PathLength: meshcore.MakePathLen(1, 1), Path: []byte{7}, ExtraType: meshcore.PayloadTypeAck, Extra: crc}).ToBytes()
			if err != nil {
				t.Fatal(err)
			}
			c.send(meshcore.PayloadTypePath, flood, body)
			if hops, ok := g.room.RouteHops(c.key()); !ok || hops != 1 {
				t.Errorf("route %d hops %v, want the path learned", hops, ok)
			}
		case "multi":
			g.radio.rx(&meshcore.Packet{Header: meshcore.MakeHeader(direct, meshcore.PayloadTypeMultiPart, 0), Payload: append([]byte{1<<4 | meshcore.PayloadTypeAck}, crc...)})
		case "wrong":
			crc[0]++
			g.radio.rx(&meshcore.Packet{Header: meshcore.MakeHeader(direct, meshcore.PayloadTypeAck, 0), Payload: crc})
		}
		if d, _, _ := c.member(); (d == DeliveryUpToDate) != (how != "wrong") {
			t.Errorf("%s: delivery %s", how, d)
		}
	}
}

func TestPushStopsAfterThreeFailuresUntilHeard(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	c := g.client(1)
	c.login("join", 0, direct)
	if _, err := g.room.Post("hello"); err != nil {
		t.Fatal(err)
	}
	if n := len(g.run(10 * time.Minute)); n != 3 {
		t.Fatalf("pushed %d times to a silent member, want 3", n)
	}
	if d, _, n := c.member(); d != DeliveryStopped || n != 1 {
		t.Errorf("%s with %d waiting, want stopped with 1", d, n)
	}
	c.request(direct, 0x63) // even a request it cannot answer
	if got := c.collect(10 * time.Second); !slices.Equal(got, []string{"hello"}) {
		t.Errorf("after hearing from it: %q, want the post", got)
	}
}

func TestPushAckTimeouts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		route   byte
		timeout time.Duration
	}{"flood": {direct, 12 * time.Second}, "zero-hop": {flood, 6 * time.Second}} {
		g := newRig(t, nil)
		c := g.client(1)
		c.login("join", 0, tc.route)
		if _, err := g.room.Post("hello"); err != nil {
			t.Fatal(err)
		}
		g.run(6100 * time.Millisecond) // the first goes out here
		if n := len(g.run(tc.timeout - 500*time.Millisecond)); n != 0 {
			t.Errorf("%s: tried again before %v", name, tc.timeout)
		}
		if n := len(g.run(2 * time.Second)); n != 1 {
			t.Errorf("%s: %d pushes after %v, want a second try", name, n, tc.timeout)
		}
	}
}

func TestNewMemberGetsOnlyTheNewestPosts(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	for i := range store.MaxUnsyncedPosts + 5 {
		if _, err := g.room.Post(strings.Repeat("x", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	c := g.client(1)
	c.login("join", 0, flood)
	got := c.collect(2 * time.Minute)
	if len(got) != store.MaxUnsyncedPosts || len(got[0]) != 6 {
		t.Errorf("%d pushed, the first %d long; want the newest 32", len(got), len(got[0]))
	}
}

func TestKeepAlive(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	c := g.client(1)
	c.login("join", 0, direct)
	for range 3 {
		if _, err := g.room.Post("x"); err != nil {
			t.Fatal(err)
		}
	}
	posts := g.posts()
	body := func(since int64) []byte { return meshcore.BuildKeepAliveRequest(uint32(since)) }
	if sent := c.request(direct, body(0)...); len(sent) != 0 {
		t.Errorf("answered with no route: %+v", sent)
	}
	c.login("join", 0, flood)
	if sent := c.request(flood, body(posts[0].PostTimestamp)...); len(sent) != 0 {
		t.Errorf("a flooded keep-alive was answered: %+v", sent)
	}
	if _, since, _ := c.member(); since != 0 {
		t.Errorf("a flooded keep-alive moved sync_since to %d", since)
	}
	sent := c.request(direct, body(posts[0].PostTimestamp)...)
	if len(sent) != 1 || sent[0].pkt.PayloadType() != meshcore.PayloadTypeAck || !sent[0].pkt.IsRouteDirect() {
		t.Fatalf("sent %+v, want one direct ACK", sent)
	}
	ack, err := meshcore.ParseKeepAliveAck(sent[0].pkt.Payload)
	key := c.key()
	if want := meshcore.KeepAliveAckHash(c.ts, uint32(posts[0].PostTimestamp), key[:]); err != nil || ack.CRC != want || ack.Unsynced != 2 {
		t.Errorf("ack %+v (%v), want crc %08x with 2 waiting", ack, err, want)
	}
	c.request(direct, body(0)...)
	if _, since, _ := c.member(); since != posts[0].PostTimestamp {
		t.Errorf("a zero keep-alive moved sync_since to %d", since)
	}
}

func TestRequests(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	admin, c := g.client(1), g.client(2)
	admin.login("boss", 0, direct)
	c.login("join", 0, direct)
	c.post("one")
	answer := func(who *client, typ byte) []byte {
		who.ts++
		g.radio.take()
		who.send(meshcore.PayloadTypeReq, direct, append(binary.LittleEndian.AppendUint32(nil, who.ts), typ, 0, 0, 0, 0))
		return who.reply()
	}
	stats, err := meshcore.ParseRoomStats(answer(c, meshcore.ReqTypeGetStatus))
	if err != nil || stats.Posted != 1 {
		t.Errorf("stats %+v (%v), want 1 posted", stats, err)
	}
	if list := answer(admin, meshcore.ReqTypeGetAccessList); len(list) < 7 {
		t.Errorf("access list %x", list)
	} else if key := admin.key(); string(list[:6]) != string(key[:6]) || len(list) >= 14 && list[13] != 0 {
		t.Errorf("access list %x, want the admin alone", list)
	}
	for name, got := range map[string][]byte{
		"a member's access list": answer(c, meshcore.ReqTypeGetAccessList),
		"owner info":             answer(admin, meshcore.ReqTypeGetOwnerInfo),
		"neighbours":             answer(admin, meshcore.ReqTypeGetNeighbours),
		"a subscription":         answer(admin, meshcore.ReqTypeSubscribe),
	} {
		if got != nil {
			t.Errorf("%s answered %x, want silence", name, got)
		}
	}
}

func TestRestartKeepsMembersAndTheirPlace(t *testing.T) {
	t.Parallel()
	g := newRig(t, readOnlyAllowed)
	c, guest := g.client(1), g.client(2)
	c.login("join", 0, flood)
	guest.login("looking", 0, flood)
	if _, err := g.room.Post("one"); err != nil {
		t.Fatal(err)
	}
	if got := c.collect(10 * time.Second); len(got) != 1 {
		t.Fatalf("pushed %q", got)
	}
	_, since, _ := c.member()

	g.start()
	if _, err := g.room.Post("two"); err != nil {
		t.Fatal(err)
	}
	if n := len(g.room.Members()); n != 1 {
		t.Fatalf("%d members after a restart, want the one with a password", n)
	}
	if d, got, n := c.member(); d != DeliveryNotHeard || got != since || since == 0 || n != 1 {
		t.Errorf("restored %s at %d with %d waiting, want notHeard at %d with 1", d, got, n, since)
	}
	if n := len(g.run(time.Minute)); n != 0 {
		t.Errorf("pushed %d to a member not heard since the restart", n)
	}
	if got := c.login("", 0, flood); got == nil || got[3] != 2 {
		t.Fatalf("a blank password after a restart: %x, want the role kept", got)
	}
	if got := c.collect(10 * time.Second); !slices.Equal(got, []string{"two"}) {
		t.Errorf("then pushed %q, want only what it missed", got)
	}
}

// A post stamped at or below one a member already has would never reach it.
func TestPostTimestampsNeverRepeat(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	ahead := time.Now().Add(time.Hour).Unix()
	var err error
	key := g.client(1).key()
	g.st.WriteSync(func() {
		err = g.st.RoomPosts.Insert(t.Context(), &store.RoomPost{RoomID: g.cfg.ID, Author: key[:], Text: "ahead", PostTimestamp: ahead, ReceivedAt: time.Now()})
	})
	if err != nil {
		t.Fatal(err)
	}
	old := g.posts()[0]
	g.st.WriteSync(func() { _, err = g.st.RoomPosts.Delete(t.Context(), g.cfg.ID, old.ID) })
	if err != nil {
		t.Fatal(err)
	}
	g.start() // the clock is an hour behind the newest stamp, and its post is gone
	last := ahead
	for range 3 {
		p, err := g.room.Post("x")
		if err != nil {
			t.Fatal(err)
		}
		if p.PostTimestamp <= last {
			t.Fatalf("stamped %d after %d", p.PostTimestamp, last)
		}
		last = p.PostTimestamp
	}
	c := g.client(2)
	c.login("join", uint32(ahead), flood)
	if got := c.collect(20 * time.Second); len(got) != 3 {
		t.Errorf("pushed %d of 3 posts stamped ahead of the clock", len(got))
	}
}

func TestRemovedMemberIsForgotten(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	c := g.client(1)
	c.login("join", 0, direct)
	if _, err := g.room.Post("hello"); err != nil {
		t.Fatal(err)
	}
	pushed := g.run(8 * time.Second)
	_, plain, _ := c.open(pushed[0])
	key := c.key()
	if err := g.room.RevokeACL(hex.EncodeToString(key[:])); err != nil {
		t.Fatal(err)
	}
	c.ack(plain) // its ACK comes after it was removed
	g.settle()
	if n := len(g.room.push.members); n != 0 {
		t.Errorf("push state kept for %d members after the only one left", n)
	}
	if rows, err := g.st.RoomMembers.List(t.Context(), g.cfg.ID); err != nil || len(rows) != 0 {
		t.Errorf("%d members still stored (%v)", len(rows), err)
	}
	if n := len(g.run(time.Minute)); n != 0 {
		t.Errorf("pushed %d after it was removed", n)
	}
}

func TestFullRoomPrunesPushStateAndKeepsAdmins(t *testing.T) {
	t.Parallel()
	g := newRig(t, readOnlyAllowed)
	admin := g.client(1)
	admin.login("boss", 0, direct)
	saved := g.client(2)
	saved.login("join", 0, direct)
	for i := range 60 {
		g.client(byte(10+i)).login("looking", 0, direct)
	}
	if n, m := len(g.room.Clients()), len(g.room.push.members); n != 32 || m != 32 {
		t.Errorf("%d clients with push state for %d, want 32 of both", n, m)
	}
	if _, ok := g.room.Client(admin.key()); !ok {
		t.Error("the admin was pushed out")
	}
	if _, ok := g.room.Client(saved.key()); !ok {
		t.Error("a member was pushed out by read-only guests")
	}
}

func TestWritesAfterTheRoomIsDeletedOnlyLog(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	c := g.client(1)
	var err error
	g.st.WriteSync(func() { err = g.st.Rooms.Delete(t.Context(), g.cfg.ID) })
	if err != nil {
		t.Fatal(err)
	}
	if c.login("join", 0, direct) == nil {
		t.Error("no reply")
	}
	c.post("late")
	if _, err := g.room.Post("late too"); err == nil {
		t.Error("a post to a deleted room was reported as stored")
	}
	if got := g.posts(); len(got) != 0 {
		t.Errorf("%d posts in a deleted room", len(got))
	}
}

func TestRegionsApplyInPlace(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	c := g.client(1)
	c.login("join", 0, direct)
	g.room.ApplyRegions([]config.RepeaterRegion{{Name: "*"}, {Name: "nz", Parent: "*"}}, config.ScopeRegion("nz"), "nz")
	if _, err := g.room.Post("hello"); err != nil {
		t.Fatal(err)
	}
	pushed := g.run(8 * time.Second)
	if len(pushed) != 1 || !meshcore.NewRegion("nz").MatchesPacket(pushed[0].pkt) {
		t.Errorf("pushed %+v, want one flood in the room's own region", pushed)
	}
}
