package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// roomBackend takes whatever gets past the handlers.
type roomBackend struct {
	Backend
	calls  int
	before int64
	limit  int
	err    error
}

func (b *roomBackend) PostToRoom(_ context.Context, _ int64, text string) (RoomPost, error) {
	b.calls++
	return RoomPost{Text: text}, b.err
}
func (b *roomBackend) CreateRoom(context.Context, RoomCreateInput) (int64, error) {
	b.calls++
	return 0, errors.New("reached")
}
func (b *roomBackend) UpdateRoom(context.Context, int64, RoomInput) error {
	b.calls++
	return errors.New("reached")
}
func (b *roomBackend) SetRoomRegions(context.Context, int64, RoomRegionsInput) error {
	b.calls++
	return errors.New("reached")
}
func (b *roomBackend) SetRoomMember(context.Context, int64, string, int) error {
	b.calls++
	return b.err
}
func (b *roomBackend) RemoveRoomMember(context.Context, int64, string) error { b.calls++; return b.err }
func (b *roomBackend) AdvertiseRoom(context.Context, int64, bool) error      { b.calls++; return b.err }
func (b *roomBackend) RoomPosts(_ context.Context, _, before int64, limit int) ([]RoomPost, error) {
	b.calls++
	b.before, b.limit = before, limit
	return nil, b.err
}

const roomSettingsJSON = `{"name":"a","latitude":null,"longitude":null,"advertInterval":null,"floodAdvertInterval":null,"pathHashSize":null,"multiAcks":null,
	"ownerInfo":"","allowReadOnly":false,"keepPosts":500,"adminPassword":null,"guestPassword":null,"privateKey":null}`

// Every field a body leaves out is refused by name, before the backend sees it.
func TestRooms_EveryFieldIsRequired(t *testing.T) {
	t.Parallel()
	key := strings.Repeat("ab", 32)
	for _, tc := range []struct{ method, url, body, optional string }{
		{"POST", "/api/config/rooms", `{"name":"a","adminPassword":"x","guestPassword":"","allowReadOnly":false,"privateKey":null}`, "privateKey"},
		{"PUT", "/api/config/rooms/1", roomSettingsJSON, ""},
		{"PUT", "/api/config/rooms/1/regions", `{"regions":[],"homeRegion":"*","floodScope":"everywhere"}`, ""},
		{"POST", "/api/rooms/1/posts", `{"text":"hi"}`, ""},
		{"PUT", "/api/rooms/1/members/" + key, `{"permission":2}`, ""},
		{"POST", "/api/rooms/1/advert", `{"mode":"flood"}`, ""},
	} {
		b := &roomBackend{}
		serve(b, tc.method, tc.url, tc.body)
		if b.calls != 1 {
			t.Errorf("%s %s: a whole body did not reach the backend", tc.method, tc.url)
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(tc.body), &fields); err != nil {
			t.Fatal(err)
		}
		for name := range fields {
			if name == tc.optional {
				continue
			}
			part := map[string]any{}
			for k, v := range fields {
				if k != name {
					part[k] = v
				}
			}
			body, _ := json.Marshal(part)
			b := &roomBackend{}
			if code := serve(b, tc.method, tc.url, string(body)); code != http.StatusUnprocessableEntity || b.calls != 0 {
				t.Errorf("%s %s without %s: %d, reached the backend %d times; want 422 and none", tc.method, tc.url, name, code, b.calls)
			}
		}
	}
}

func TestRooms_Statuses(t *testing.T) {
	t.Parallel()
	key := strings.Repeat("ab", 32)
	conflict := Failed(http.StatusConflict, errors.New("the room is not running"))
	for _, tc := range []struct {
		method, url, body string
		err               error
		want              int
	}{
		{"POST", "/api/rooms/1/posts", `{"text":"hi"}`, nil, 200},
		{"POST", "/api/rooms/1/posts", `{"text":"hi"}`, conflict, 409},
		{"POST", "/api/rooms/1/posts", `{"text":null}`, nil, 422},
		{"POST", "/api/rooms/1/posts", `{`, nil, 400},
		{"POST", "/api/rooms/0/posts", `{"text":"hi"}`, nil, 400},
		{"GET", "/api/rooms/1/posts?limit=0", "", nil, 422},
		{"GET", "/api/rooms/1/posts?limit=501", "", nil, 422},
		{"GET", "/api/rooms/1/posts?before=x", "", nil, 422},
		{"GET", "/api/rooms/1/posts", "", Failed(http.StatusNotFound, errors.New("no room")), 404},
		{"PUT", "/api/rooms/1/members/" + key, `{"permission":0}`, nil, 422},
		{"PUT", "/api/rooms/1/members/" + key, `{"permission":4}`, nil, 422},
		{"PUT", "/api/rooms/1/members/abcd", `{"permission":2}`, nil, 422},
		{"PUT", "/api/rooms/1/members/" + key, `{"permission":3}`, nil, 204},
		{"DELETE", "/api/rooms/1/members/abcd", "", nil, 422}, // a prefix could take out the wrong member
		{"DELETE", "/api/rooms/1/members/" + key, "", nil, 204},
		{"POST", "/api/rooms/1/advert", `{"mode":"loud"}`, nil, 422},
		{"POST", "/api/rooms/1/advert", `{"mode":"zero-hop"}`, nil, 204},
	} {
		b := &roomBackend{err: tc.err}
		if got := serve(b, tc.method, tc.url, tc.body); got != tc.want {
			t.Errorf("%s %s %s = %d, want %d", tc.method, tc.url, tc.body, got, tc.want)
		}
	}
	b := &roomBackend{}
	serve(b, "GET", "/api/rooms/1/posts?before=9&limit=5", "")
	if b.before != 9 || b.limit != 5 {
		t.Errorf("before %d limit %d", b.before, b.limit)
	}
}

// The rooms topic is flat: a wrapper around the post silently drops it in the page.
func TestRoomEvents_AreFlat(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		event any
		keys  []string
	}{
		"post":        {RoomPostEvent{Action: "post"}, []string{"id", "roomId", "author", "authorName", "own", "text", "postTimestamp", "receivedAt"}},
		"postDeleted": {RoomPostDeletedEvent{Action: "postDeleted"}, []string{"roomId", "id"}},
		"members":     {RoomMembersEvent{Action: "members"}, []string{"roomId"}},
	} {
		raw, err := json.Marshal(tc.event)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got["action"] != name || len(got) != len(tc.keys)+1 {
			t.Errorf("%s: %s", name, raw)
		}
		for _, k := range tc.keys {
			if _, ok := got[k]; !ok {
				t.Errorf("%s has no top-level %s: %s", name, k, raw)
			}
		}
	}
}
