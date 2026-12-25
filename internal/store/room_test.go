package store

import (
	"bytes"
	"database/sql"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func key32(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func mkRoom(t *testing.T, st *Store, name string, keep int) *Room {
	t.Helper()
	r := &Room{Name: name, PrivateKey: "priv-" + name, PubKey: "pub-" + name, AdminPassword: "admin", KeepPosts: keep, FloodScope: "everywhere"}
	if err := st.Rooms.Create(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	return r
}

func mkPost(t *testing.T, st *Store, roomID int64, author byte, ts int64) *RoomPost {
	t.Helper()
	p := &RoomPost{RoomID: roomID, Author: key32(author), Text: "hi", PostTimestamp: ts, ReceivedAt: time.Now()}
	if err := st.RoomPosts.Insert(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	return p
}

func postTimes(posts []RoomPost) []int64 {
	var out []int64
	for _, p := range posts {
		out = append(out, p.PostTimestamp)
	}
	return out
}

func TestRoomRepo_RoundTrip(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	// Every field a different value, so two columns swapped in a scan show up.
	want := Room{
		Name: "lounge", PrivateKey: "aa", PubKey: "bb", Latitude: f64(-41.3), Longitude: f64(174.8),
		AdvertInterval: iptr(3600), FloodAdvertInterval: iptr(10800), PathHashSize: iptr(2), MultiAcks: iptr(1),
		OwnerInfo: "owner", AdminPassword: "boss", GuestPassword: "hello", AllowReadOnly: true, KeepPosts: 64,
		Regions: []RepeaterRegion{{Name: "*"}, {Name: "nz", Parent: "*", DenyFlood: true}}, HomeRegion: "nz", FloodScope: "region:nz",
	}
	if err := st.Rooms.Create(t.Context(), &want); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		got, err := st.Rooms.Get(t.Context(), want.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(*got, want) {
			t.Errorf("got  %+v\nwant %+v", *got, want)
		}
	}
	check()

	want = Room{
		ID: want.ID, Name: "attic", PrivateKey: "cc", PubKey: "dd", Latitude: f64(1), Longitude: f64(2),
		AdvertInterval: iptr(7200), FloodAdvertInterval: iptr(0), PathHashSize: iptr(3), MultiAcks: iptr(0),
		OwnerInfo: "other", AdminPassword: "chief", GuestPassword: "", KeepPosts: 500,
		Regions: []RepeaterRegion{}, FloodScope: "everywhere",
	}
	if err := st.Rooms.Update(t.Context(), &want); err != nil {
		t.Fatal(err)
	}
	check()

	if err := st.Rooms.Create(t.Context(), &Room{Name: "copy", PubKey: "dd", KeepPosts: 32}); err == nil {
		t.Error("two rooms took the same key")
	}
	if err := st.Rooms.Create(t.Context(), &Room{Name: "none", PubKey: "ee"}); err == nil {
		t.Error("a room that keeps no posts was stored")
	}
	if _, err := st.Rooms.Get(t.Context(), 99); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("Get of a missing room: %v, want sql.ErrNoRows", err)
	}
}

func TestRoomRepo_RenameKeepsMembersAndPosts(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := t.Context()
	r := mkRoom(t, st, "old", 500)
	seen := time.UnixMilli(1_780_000_000_123)
	m := RoomMember{RoomID: r.ID, PubKey: key32(1), Permissions: 2, LastTimestamp: math.MaxUint32, LastSeen: seen, SyncSince: 7}
	if err := st.RoomMembers.Upsert(ctx, &m); err != nil {
		t.Fatal(err)
	}
	mkPost(t, st, r.ID, 1, 100)

	r.Name, r.PubKey = "new", "pub-new"
	if err := st.Rooms.Update(ctx, r); err != nil {
		t.Fatal(err)
	}
	members, err := st.RoomMembers.List(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 1 || !reflect.DeepEqual(members[0], m) {
		t.Errorf("members after a rename = %+v, want %+v", members, m)
	}
	if posts, err := st.RoomPosts.ListBefore(ctx, r.ID, math.MaxInt64, 10); err != nil || len(posts) != 1 {
		t.Errorf("posts after a rename = %d (%v), want 1", len(posts), err)
	}
}

func TestRoomRepo_DeleteTakesOnlyItsOwn(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := t.Context()
	gone, stays := mkRoom(t, st, "gone", 500), mkRoom(t, st, "stays", 500)
	for _, r := range []*Room{gone, stays} {
		if err := st.RoomMembers.Upsert(ctx, &RoomMember{RoomID: r.ID, PubKey: key32(1), Permissions: 2, LastSeen: time.Now()}); err != nil {
			t.Fatal(err)
		}
		mkPost(t, st, r.ID, 1, 100)
	}
	if err := st.Rooms.Delete(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"rooms", "room_members", "room_posts"} {
		if n := count(t, st.db, "SELECT count(*) FROM "+table); n != 1 {
			t.Errorf("%s holds %d rows, want the other room's 1", table, n)
		}
	}
	if err := st.RoomMembers.Upsert(ctx, &RoomMember{RoomID: gone.ID, PubKey: key32(1), LastSeen: time.Now()}); err == nil {
		t.Error("a member was saved for a deleted room")
	}
}

func TestRoomMemberRepo_UpsertAndDelete(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := t.Context()
	r, other := mkRoom(t, st, "r", 500), mkRoom(t, st, "other", 500)
	m := RoomMember{RoomID: r.ID, PubKey: key32(1), Permissions: 2, LastTimestamp: 10, LastSeen: time.UnixMilli(1000), SyncSince: 5}
	for _, id := range []int64{r.ID, other.ID} {
		m.RoomID = id
		if err := st.RoomMembers.Upsert(ctx, &m); err != nil {
			t.Fatal(err)
		}
	}
	m = RoomMember{RoomID: r.ID, PubKey: key32(1), Permissions: 3, LastTimestamp: 20, LastSeen: time.UnixMilli(2000), SyncSince: 15}
	if err := st.RoomMembers.Upsert(ctx, &m); err != nil {
		t.Fatal(err)
	}
	if got, err := st.RoomMembers.List(ctx, r.ID); err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], m) {
		t.Errorf("after a second save: %+v (%v), want %+v", got, err, m)
	}
	if err := st.RoomMembers.Delete(ctx, r.ID, key32(1)); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.RoomMembers.List(ctx, r.ID); len(got) != 0 {
		t.Errorf("%d members after the delete", len(got))
	}
	if got, _ := st.RoomMembers.List(ctx, other.ID); len(got) != 1 {
		t.Error("the delete reached another room's member")
	}
	if err := st.RoomMembers.Upsert(ctx, &RoomMember{RoomID: r.ID, PubKey: []byte{1}, LastSeen: time.Now()}); err == nil {
		t.Error("a one-byte key was saved")
	}
}

func TestRoomPostRepo_PagesBackwards(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := t.Context()
	r, other := mkRoom(t, st, "r", 500), mkRoom(t, st, "other", 500)
	for ts := int64(1); ts <= 5; ts++ {
		mkPost(t, st, r.ID, 1, ts)
		mkPost(t, st, other.ID, 1, 100+ts)
	}
	first, err := st.RoomPosts.ListBefore(ctx, r.ID, math.MaxInt64, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := postTimes(first); !reflect.DeepEqual(got, []int64{5, 4}) {
		t.Fatalf("first page = %v, want 5 4", got)
	}
	next, err := st.RoomPosts.ListBefore(ctx, r.ID, first[1].ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := postTimes(next); !reflect.DeepEqual(got, []int64{3, 2, 1}) {
		t.Errorf("next page = %v, want 3 2 1", got)
	}

	if ok, err := st.RoomPosts.Delete(ctx, other.ID, first[0].ID); ok || err != nil {
		t.Errorf("deleting through the wrong room = %v, %v; want nothing deleted", ok, err)
	}
	if ok, err := st.RoomPosts.Delete(ctx, r.ID, first[0].ID); !ok || err != nil {
		t.Errorf("delete = %v, %v", ok, err)
	}
	if ts, err := st.RoomPosts.NewestPostTimestamp(ctx, r.ID); ts != 5 || err != nil {
		t.Errorf("newest = %d (%v), want still 5 once 5 is gone", ts, err)
	}
	if ts, err := st.RoomPosts.NewestPostTimestamp(ctx, mkRoom(t, st, "empty", 32).ID); ts != 0 || err != nil {
		t.Errorf("newest in an empty room = %d (%v), want 0", ts, err)
	}
}

func TestRoomPostRepo_RefusesABadPost(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	r := mkRoom(t, st, "r", 500)
	mkPost(t, st, r.ID, 1, 100)
	for name, p := range map[string]RoomPost{
		"no receive time":    {RoomID: r.ID, Author: key32(1), PostTimestamp: 101},
		"a repeated time":    {RoomID: r.ID, Author: key32(1), PostTimestamp: 100, ReceivedAt: time.Now()},
		"a short author key": {RoomID: r.ID, Author: []byte{1}, PostTimestamp: 102, ReceivedAt: time.Now()},
	} {
		if err := st.RoomPosts.Insert(t.Context(), &p); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
}

func TestRoomPostRepo_KeepsTheNewest(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := t.Context()
	r, other := mkRoom(t, st, "r", 40), mkRoom(t, st, "other", 40)
	mkPost(t, st, other.ID, 1, 1)
	for ts := int64(1); ts <= 45; ts++ {
		mkPost(t, st, r.ID, 1, ts)
	}
	all := func() []int64 {
		t.Helper()
		posts, err := st.RoomPosts.ListBefore(ctx, r.ID, math.MaxInt64, 100)
		if err != nil {
			t.Fatal(err)
		}
		return postTimes(posts)
	}
	if got := all(); len(got) != 40 || got[0] != 45 || got[39] != 6 {
		t.Errorf("kept %v, want 45 down to 6", got)
	}
	r.KeepPosts = 32
	if err := st.Rooms.Update(ctx, r); err != nil {
		t.Fatal(err)
	}
	if got := all(); len(got) != 32 || got[0] != 45 || got[31] != 14 {
		t.Errorf("after keeping fewer: %v, want 45 down to 14", got)
	}
	if n := count(t, st.db, "SELECT count(*) FROM room_posts"); n != 33 {
		t.Errorf("%d posts in all, want the other room's 1 untouched", n)
	}
}

func TestRoomPostRepo_Unsynced(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := t.Context()
	r, other := mkRoom(t, st, "r", 500), mkRoom(t, st, "other", 500)
	mkPost(t, st, other.ID, 2, 1000)
	// 50 posts, every fifth the member's own.
	for ts := int64(1); ts <= 50; ts++ {
		author := byte(2)
		if ts%5 == 0 {
			author = 1
		}
		mkPost(t, st, r.ID, author, ts)
	}
	check := func(since int64, wantLen int, first, last int64) {
		t.Helper()
		posts, err := st.RoomPosts.Unsynced(ctx, r.ID, key32(1), since)
		if err != nil {
			t.Fatal(err)
		}
		n, err := st.RoomPosts.UnsyncedCount(ctx, r.ID, key32(1), since)
		if err != nil {
			t.Fatal(err)
		}
		if len(posts) != wantLen || n != wantLen {
			t.Fatalf("since %d: %d posts, count %d, want %d", since, len(posts), n, wantLen)
		}
		for i, p := range posts {
			if bytes.Equal(p.Author, key32(1)) {
				t.Errorf("since %d: offered its own post %d", since, p.PostTimestamp)
			}
			if i > 0 && p.PostTimestamp <= posts[i-1].PostTimestamp {
				t.Errorf("since %d: %d after %d, want oldest first", since, p.PostTimestamp, posts[i-1].PostTimestamp)
			}
		}
		if wantLen > 0 && (posts[0].PostTimestamp != first || posts[wantLen-1].PostTimestamp != last) {
			t.Errorf("since %d: %d to %d, want %d to %d", since, posts[0].PostTimestamp, posts[wantLen-1].PostTimestamp, first, last)
		}
	}
	check(0, 32, 11, 49) // 40 by others, only the newest 32
	check(44, 4, 46, 49)
	check(49, 0, 0, 0) // only its own is newer
}

func TestRoomQueries_UseAnIndex(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	for q, args := range map[string][]any{
		`SELECT id FROM room_posts ` + unsynced:                                           {1, 0, key32(1), 32},
		`SELECT id FROM room_posts WHERE room_id = ? AND id < ? ORDER BY id DESC LIMIT ?`: {1, 9, 10},
		`SELECT max(post_timestamp) FROM room_posts WHERE room_id = ?`:                    {1},
	} {
		rows, err := st.db.Query("EXPLAIN QUERY PLAN "+q, args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		if got := strings.Join(plan, "; "); !strings.Contains(got, "SEARCH room_posts USING") || strings.Contains(got, "TEMP B-TREE") {
			t.Errorf("%s\nplan: %s", q, got)
		}
	}
}

func TestMigration036_Rooms(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "upgrade.db")
	db := dbAt(t, path, 35)
	exec(t, db, `INSERT INTO companions (id, name) VALUES (1, 'c')`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if rooms, err := st.Rooms.List(t.Context()); err != nil || len(rooms) != 0 {
		t.Errorf("rooms after the upgrade = %v (%v), want none", rooms, err)
	}
	if n := count(t, st.db, `SELECT count(*) FROM companions`); n != 1 {
		t.Errorf("%d companions, want the 1 it had", n)
	}
	mkPost(t, st, mkRoom(t, st, "r", 32).ID, 1, 1)
}

// seedRooms gives a store two rooms with a member each, and in the first a post from yesterday and one 40 days old.
func seedRooms(t *testing.T, st *Store) {
	t.Helper()
	exec(t, st.db, `INSERT INTO settings (id, freq) VALUES (1, 917.375)`)
	a, b := mkRoom(t, st, "a", 500), mkRoom(t, st, "b", 500)
	for _, r := range []*Room{a, b} {
		if err := st.RoomMembers.Upsert(t.Context(), &RoomMember{RoomID: r.ID, PubKey: key32(9), Permissions: 2, LastSeen: time.Now(), SyncSince: 3}); err != nil {
			t.Fatal(err)
		}
	}
	for ts, age := range map[int64]time.Duration{1: 40 * 24 * time.Hour, 2: 24 * time.Hour} {
		p := &RoomPost{RoomID: a.ID, Author: key32(9), Text: "p", PostTimestamp: ts, ReceivedAt: time.Now().Add(-age)}
		if err := st.RoomPosts.Insert(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBackup_Rooms(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                         string
		opts                         PruneOptions
		rooms, members, posts, keyed int
	}{
		{"everything", PruneOptions{Rooms: true, MessageDays: DaysAll, IdentityKeys: true}, 2, 2, 2, 2},
		{"a week of posts", PruneOptions{Rooms: true, MessageDays: 7, IdentityKeys: true}, 2, 2, 1, 2},
		{"no posts", PruneOptions{Rooms: true, MessageDays: DaysNone, IdentityKeys: true}, 2, 2, 0, 2},
		{"no keys", PruneOptions{Rooms: true, MessageDays: DaysAll}, 2, 2, 2, 0},
		{"no rooms", PruneOptions{MessageDays: DaysAll, IdentityKeys: true}, 0, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			dir := t.TempDir()
			src := newTestStore(t)
			seedRooms(t, src)
			counts, err := src.CountForBackup(ctx, tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			if int(counts.Rooms) != tc.rooms || int(counts.RoomPosts) != tc.posts {
				t.Errorf("estimate: %d rooms, %d posts, want %d and %d", counts.Rooms, counts.RoomPosts, tc.rooms, tc.posts)
			}
			backup := filepath.Join(dir, "backup.db")
			if err := src.BackupTo(ctx, backup); err != nil {
				t.Fatal(err)
			}
			if err := PruneBackup(ctx, backup, tc.opts); err != nil {
				t.Fatal(err)
			}
			st := restore(t, backup)
			for q, want := range map[string]int{
				"SELECT count(*) FROM rooms":                           tc.rooms,
				"SELECT count(*) FROM room_members WHERE sync_since=3": tc.members,
				"SELECT count(*) FROM room_posts":                      tc.posts,
				"SELECT count(*) FROM rooms WHERE private_key <> ''":   tc.keyed,
			} {
				if n := count(t, st.db, q); n != want {
					t.Errorf("%s = %d, want %d", q, n, want)
				}
			}
		})
	}
}

// restore stages a backup over a live database that has a room of its own, then opens the result.
func restore(t *testing.T, backup string) *Store {
	t.Helper()
	live := filepath.Join(t.TempDir(), "meshcore.db")
	st, err := Open(t.Context(), live)
	if err != nil {
		t.Fatal(err)
	}
	mkPost(t, st, mkRoom(t, st, "replaced", 32).ID, 1, 1)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StageRestore(t.Context(), live, data); err != nil {
		t.Fatal(err)
	}
	if ok, err := AdoptPendingRestore(live); !ok || err != nil {
		t.Fatalf("adopting the restore: %v, %v", ok, err)
	}
	if st, err = Open(t.Context(), live); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestRestore_BackupFromBeforeRooms(t *testing.T) {
	t.Parallel()
	backup := filepath.Join(t.TempDir(), "old.db")
	db := dbAt(t, backup, 34)
	exec(t, db, `INSERT INTO settings (id, freq) VALUES (1, 917.375)`)
	exec(t, db, `INSERT INTO companions (id, name) VALUES (1, 'kept')`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	st := restore(t, backup)
	if n := count(t, st.db, `SELECT count(*) FROM companions WHERE name = 'kept'`); n != 1 {
		t.Error("the backup's companion is missing")
	}
	if rooms, err := st.Rooms.List(t.Context()); err != nil || len(rooms) != 0 {
		t.Errorf("rooms = %v (%v), want none from a backup without them", rooms, err)
	}
	mkRoom(t, st, "new", 32)
}

func TestRoom_SummaryAndSyncSince(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := t.Context()
	r, other := mkRoom(t, st, "r", 500), mkRoom(t, st, "other", 500)
	if n, last, err := st.RoomPosts.Summary(ctx, r.ID); err != nil || n != 0 || !last.IsZero() {
		t.Errorf("an empty room: %d posts, last %v (%v)", n, last, err)
	}
	mkPost(t, st, r.ID, 1, 1)
	newest := mkPost(t, st, r.ID, 1, 2)
	if n, last, err := st.RoomPosts.Summary(ctx, r.ID); err != nil || n != 2 || last.UnixMilli() != newest.ReceivedAt.UnixMilli() {
		t.Errorf("%d posts, last %v (%v), want 2 and %v", n, last, err, newest.ReceivedAt)
	}
	for _, id := range []int64{r.ID, other.ID} {
		if err := st.RoomMembers.Upsert(ctx, &RoomMember{RoomID: id, PubKey: key32(1), Permissions: 2, LastSeen: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.RoomMembers.SetSyncSince(ctx, r.ID, key32(1), 9); err != nil {
		t.Fatal(err)
	}
	if err := st.RoomMembers.SetSyncSince(ctx, r.ID, key32(2), 9); err != nil {
		t.Fatal(err)
	}
	mine, _ := st.RoomMembers.List(ctx, r.ID)
	theirs, _ := st.RoomMembers.List(ctx, other.ID)
	if len(mine) != 1 || mine[0].SyncSince != 9 || theirs[0].SyncSince != 0 {
		t.Errorf("mine %+v theirs %+v, want 9 on the one member alone, and no member made", mine, theirs)
	}
}
