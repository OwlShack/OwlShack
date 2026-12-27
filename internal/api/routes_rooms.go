package api

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/OwlShack/OwlShack/internal/store"
)

// Routes for the rooms we host, distinct from /api/companions/{name}/rooms/* which drive remote ones.

// roomDTO is a room's settings with its secrets left out.
type roomDTO struct {
	ID                  int64               `json:"id"`
	Name                string              `json:"name"`
	PubKey              string              `json:"pubkey"`
	Latitude            *float64            `json:"latitude"`
	Longitude           *float64            `json:"longitude"`
	AdvertInterval      *int                `json:"advertInterval"`
	FloodAdvertInterval *int                `json:"floodAdvertInterval"`
	PathHashSize        *int                `json:"pathHashSize"` // null inherits
	MultiAcks           *int                `json:"multiAcks"`
	OwnerInfo           string              `json:"ownerInfo"`
	AdminPasswordSet    bool                `json:"adminPasswordSet"`
	GuestPasswordSet    bool                `json:"guestPasswordSet"`
	AllowReadOnly       bool                `json:"allowReadOnly"`
	KeepPosts           int                 `json:"keepPosts"`
	Regions             []repeaterRegionDTO `json:"regions"`
	HomeRegion          string              `json:"homeRegion"` // "*" when none is set
	FloodScope          string              `json:"floodScope"`
}

func roomToDTO(r store.Room) roomDTO {
	out := roomDTO{
		ID: r.ID, Name: r.Name, PubKey: r.PubKey, Latitude: r.Latitude, Longitude: r.Longitude,
		AdvertInterval: r.AdvertInterval, FloodAdvertInterval: r.FloodAdvertInterval, PathHashSize: r.PathHashSize, MultiAcks: r.MultiAcks,
		OwnerInfo: r.OwnerInfo, AdminPasswordSet: r.AdminPassword != "", GuestPasswordSet: r.GuestPassword != "",
		AllowReadOnly: r.AllowReadOnly, KeepPosts: r.KeepPosts, Regions: []repeaterRegionDTO{},
		HomeRegion: cmp.Or(r.HomeRegion, "*"), FloodScope: r.FloodScope,
	}
	for _, rg := range r.Regions {
		out.Regions = append(out.Regions, repeaterRegionDTO{Name: rg.Name, Parent: rg.Parent, DenyFlood: rg.DenyFlood})
	}
	return out
}

// RoomCreateInput sets a room up; every field but PrivateKey (null generates one) is required.
type RoomCreateInput struct {
	Name          string  `json:"name"`
	AdminPassword string  `json:"adminPassword"`
	GuestPassword string  `json:"guestPassword"` // the room password; "" lets anyone post
	AllowReadOnly bool    `json:"allowReadOnly"`
	PrivateKey    *string `json:"privateKey"`
}

// RoomInput is a room's whole settings but its regions. A null number is the default, or inherits for PathHashSize; of the secrets null keeps the stored one and "" clears it, which only the guest password allows.
type RoomInput struct {
	Name                string   `json:"name"`
	Latitude            *float64 `json:"latitude"`
	Longitude           *float64 `json:"longitude"`
	AdvertInterval      *int     `json:"advertInterval"`
	FloodAdvertInterval *int     `json:"floodAdvertInterval"`
	PathHashSize        *int     `json:"pathHashSize"`
	MultiAcks           *int     `json:"multiAcks"`
	OwnerInfo           string   `json:"ownerInfo"`
	AllowReadOnly       bool     `json:"allowReadOnly"`
	KeepPosts           *int     `json:"keepPosts"`
	AdminPassword       *string  `json:"adminPassword"`
	GuestPassword       *string  `json:"guestPassword"`
	PrivateKey          *string  `json:"privateKey"`
}

// RoomRegionsInput replaces a room's regions as one thing.
type RoomRegionsInput struct {
	Regions    []RoomRegionInput `json:"regions"`
	HomeRegion string            `json:"homeRegion"` // "*" for none
	FloodScope string            `json:"floodScope"` // "everywhere" or "region:<name>", one of its regions
}

type RoomRegionInput struct {
	Name      string  `json:"name"`
	Parent    *string `json:"parent"` // "*" for the top; "" only on "*" itself
	DenyFlood *bool   `json:"denyFlood"`
}

// RoomStatus is one hosted room; a reading there is none of is null, never 0.
type RoomStatus struct {
	ID              int64    `json:"id"`
	Name            string   `json:"name"`
	PubKey          string   `json:"pubkey"`
	Running         bool     `json:"running"`
	Problem         string   `json:"problem"` // why it is not running
	UptimeSecs      int64    `json:"uptimeSecs"`
	Members         int      `json:"members"`
	Posts           int      `json:"posts"`
	LastPostAt      *string  `json:"lastPostAt"`
	PostsReceived   uint64   `json:"postsReceived"`
	PostsPushed     uint64   `json:"postsPushed"`
	PacketsReceived uint64   `json:"packetsReceived"`
	FloodTx         uint64   `json:"floodTx"`
	DirectTx        uint64   `json:"directTx"`
	FloodRx         uint64   `json:"floodRx"`
	DirectRx        uint64   `json:"directRx"`
	RxAirSecs       uint64   `json:"rxAirSecs"`
	TxAirSecs       uint64   `json:"txAirSecs"`
	LastSNR         *float64 `json:"lastSnr"`
	LastRSSI        *int     `json:"lastRssi"`
	NoiseFloor      *int     `json:"noiseFloor"`
	BatteryMV       *int     `json:"batteryMv"`
}

type RoomPost struct {
	ID            int64  `json:"id"`
	RoomID        int64  `json:"roomId"`
	Author        string `json:"author"`
	AuthorName    string `json:"authorName"` // "" when unknown
	Own           bool   `json:"own"`        // written as the room
	Text          string `json:"text"`
	PostTimestamp int64  `json:"postTimestamp"` // unix seconds, as members get it
	ReceivedAt    string `json:"receivedAt"`
}

type RoomMember struct {
	PubKey     string `json:"pubkey"`
	Name       string `json:"name"`
	Permission int    `json:"permission"` // the ACL byte, role in the low 2 bits
	Saved      bool   `json:"saved"`      // false is forgotten at a restart
	LastSeen   int64  `json:"lastSeen"`   // unix seconds
	SyncSince  int64  `json:"syncSince"`
	Unsynced   int    `json:"unsynced"` // at most 32, all a member is offered
	Delivery   string `json:"delivery"` // upToDate, waiting, notHeard (since the start) or stopped (3 pushes unanswered)
}

// The `rooms` topic's messages, all flat.
type (
	RoomPostEvent struct {
		Action string `json:"action"` // "post"
		RoomPost
	}
	RoomPostDeletedEvent struct {
		Action string `json:"action"` // "postDeleted"
		RoomID int64  `json:"roomId"`
		ID     int64  `json:"id"`
	}
	// RoomMembersEvent says to fetch the members again.
	RoomMembersEvent struct {
		Action string `json:"action"` // "members"
		RoomID int64  `json:"roomId"`
	}
)

const (
	defaultRoomPosts = 100
	maxRoomPosts     = 500
)

// readRequired decodes a body whose named fields must all be there, null included, so a field left out is refused rather than guessed.
func readRequired(r *http.Request, v any, fields ...string) error {
	defer r.Body.Close()
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxJSONBody))
	if err != nil {
		return Failed(http.StatusBadRequest, err)
	}
	var have map[string]json.RawMessage
	if err := json.Unmarshal(body, &have); err != nil {
		return Failed(http.StatusBadRequest, fmt.Errorf("invalid JSON: %w", err))
	}
	for _, f := range fields {
		name, nullable := strings.CutSuffix(f, "?")
		if raw, ok := have[name]; !ok || !nullable && string(raw) == "null" {
			return Invalid(fmt.Errorf("%s is required", name))
		}
	}
	if err := json.Unmarshal(body, v); err != nil {
		return Invalid(fmt.Errorf("invalid JSON: %w", err))
	}
	return nil
}

// roomRoute resolves the backend and the room's id; it has answered when ok is false.
func (s *Server) roomRoute(w http.ResponseWriter, r *http.Request) (Backend, int64, bool) {
	b, ok := s.configBackend(w)
	if !ok {
		return nil, 0, false
	}
	id, ok := pathID(r, "id")
	if !ok || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid id")
		return nil, 0, false
	}
	return b, id, true
}

// roomDone writes 204, or the reason fn's error gives.
func (s *Server) roomDone(w http.ResponseWriter, err error) {
	if err != nil {
		s.writeOpError(w, "room", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// writeRoom answers a save with the room as it now stands.
func (s *Server) writeRoom(w http.ResponseWriter, ctx context.Context, b Backend, id int64) {
	rooms, err := b.RoomConfigs(ctx)
	if err != nil {
		s.serverError(w, "failed to read the room", err)
		return
	}
	for _, room := range rooms {
		if room.ID == id {
			writeJSON(w, http.StatusOK, roomToDTO(room))
			return
		}
	}
	writeError(w, http.StatusNotFound, "room not found")
}

func (s *Server) handleGetConfigRooms(w http.ResponseWriter, r *http.Request) {
	b, ok := s.configBackend(w)
	if !ok {
		return
	}
	rooms, err := b.RoomConfigs(r.Context())
	if err != nil {
		s.serverError(w, "failed to read the rooms", err)
		return
	}
	out := make([]roomDTO, len(rooms))
	for i, room := range rooms {
		out[i] = roomToDTO(room)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateRoom(w http.ResponseWriter, r *http.Request) {
	b, ok := s.configBackend(w)
	if !ok {
		return
	}
	var in RoomCreateInput
	err := readRequired(r, &in, "name", "adminPassword", "guestPassword", "allowReadOnly")
	var id int64
	if err == nil {
		id, err = b.CreateRoom(r.Context(), in)
	}
	if err != nil {
		writeConfigError(w, err)
		return
	}
	s.writeRoom(w, r.Context(), b, id)
}

func (s *Server) handleUpdateRoom(w http.ResponseWriter, r *http.Request) {
	b, id, ok := s.roomRoute(w, r)
	if !ok {
		return
	}
	var in RoomInput
	err := readRequired(r, &in, "name", "latitude?", "longitude?", "advertInterval?", "floodAdvertInterval?", "pathHashSize?", "multiAcks?",
		"ownerInfo", "allowReadOnly", "keepPosts?", "adminPassword?", "guestPassword?", "privateKey?")
	if err == nil {
		err = b.UpdateRoom(r.Context(), id, in)
	}
	if err != nil {
		writeConfigError(w, err)
		return
	}
	s.writeRoom(w, r.Context(), b, id)
}

func (s *Server) handleSetRoomRegions(w http.ResponseWriter, r *http.Request) {
	b, id, ok := s.roomRoute(w, r)
	if !ok {
		return
	}
	var in RoomRegionsInput
	err := readRequired(r, &in, "regions", "homeRegion", "floodScope")
	if err == nil {
		err = b.SetRoomRegions(r.Context(), id, in)
	}
	if err != nil {
		writeConfigError(w, err)
		return
	}
	s.writeRoom(w, r.Context(), b, id)
}

func (s *Server) handleDeleteRoom(w http.ResponseWriter, r *http.Request) {
	b, id, ok := s.roomRoute(w, r)
	if !ok {
		return
	}
	if err := b.DeleteRoom(r.Context(), id); err != nil {
		writeConfigError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListRooms(w http.ResponseWriter, r *http.Request) {
	b, ok := s.configBackend(w)
	if !ok {
		return
	}
	rooms, err := b.Rooms(r.Context())
	if err != nil {
		s.writeOpError(w, "rooms", err)
		return
	}
	writeJSON(w, http.StatusOK, rooms)
}

func (s *Server) handleListRoomPosts(w http.ResponseWriter, r *http.Request) {
	b, id, ok := s.roomRoute(w, r)
	if !ok {
		return
	}
	before, limit := int64(math.MaxInt64), defaultRoomPosts
	if v := r.URL.Query().Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			writeError(w, http.StatusUnprocessableEntity, "before must be a post id")
			return
		}
		before = n
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxRoomPosts {
			writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("limit must be 1-%d", maxRoomPosts))
			return
		}
		limit = n
	}
	posts, err := b.RoomPosts(r.Context(), id, before, limit)
	if err != nil {
		s.writeOpError(w, "room posts", err)
		return
	}
	writeJSON(w, http.StatusOK, posts)
}

func (s *Server) handleCreateRoomPost(w http.ResponseWriter, r *http.Request) {
	b, id, ok := s.roomRoute(w, r)
	if !ok {
		return
	}
	var in struct {
		Text string `json:"text"`
	}
	err := readRequired(r, &in, "text")
	var post RoomPost
	if err == nil {
		post, err = b.PostToRoom(r.Context(), id, in.Text)
	}
	if err != nil {
		s.writeOpError(w, "room post", err)
		return
	}
	writeJSON(w, http.StatusOK, post)
}

func (s *Server) handleDeleteRoomPost(w http.ResponseWriter, r *http.Request) {
	b, id, ok := s.roomRoute(w, r)
	if !ok {
		return
	}
	postID, ok := pathID(r, "postId")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid post id")
		return
	}
	err := b.DeleteRoomPost(r.Context(), id, postID)
	if err == nil {
		s.hub.Broadcast("rooms", RoomPostDeletedEvent{Action: "postDeleted", RoomID: id, ID: postID})
	}
	s.roomDone(w, err)
}

func (s *Server) handleListRoomMembers(w http.ResponseWriter, r *http.Request) {
	b, id, ok := s.roomRoute(w, r)
	if !ok {
		return
	}
	members, err := b.RoomMembers(r.Context(), id)
	if err != nil {
		s.writeOpError(w, "room members", err)
		return
	}
	writeJSON(w, http.StatusOK, members)
}

// memberKey is the full key: the firmware's setperm also takes a prefix to remove by, which from a URL could hit the wrong member.
func memberKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := strings.ToLower(r.PathValue("pubkey"))
	if b, err := hex.DecodeString(key); err != nil || len(b) != 32 {
		writeError(w, http.StatusUnprocessableEntity, "the member's full public key is 64 hex characters")
		return "", false
	}
	return key, true
}

func (s *Server) handleSetRoomMember(w http.ResponseWriter, r *http.Request) {
	b, id, ok := s.roomRoute(w, r)
	if !ok {
		return
	}
	key, ok := memberKey(w, r)
	if !ok {
		return
	}
	var in struct {
		Permission int `json:"permission"`
	}
	err := readRequired(r, &in, "permission")
	if err == nil && (in.Permission < 1 || in.Permission > 3) {
		err = Invalid(errors.New("permission must be 1 (read-only), 2 (read and write) or 3 (admin); remove the member to take access away"))
	}
	if err == nil {
		err = b.SetRoomMember(r.Context(), id, key, in.Permission)
	}
	s.roomDone(w, err)
}

func (s *Server) handleRemoveRoomMember(w http.ResponseWriter, r *http.Request) {
	b, id, ok := s.roomRoute(w, r)
	if !ok {
		return
	}
	if key, ok := memberKey(w, r); ok {
		s.roomDone(w, b.RemoveRoomMember(r.Context(), id, key))
	}
}

func (s *Server) handleRoomAdvert(w http.ResponseWriter, r *http.Request) {
	b, id, ok := s.roomRoute(w, r)
	if !ok {
		return
	}
	var in struct {
		Mode string `json:"mode"`
	}
	err := readRequired(r, &in, "mode")
	if err == nil && in.Mode != "flood" && in.Mode != "zero-hop" {
		err = Invalid(errors.New(`mode must be "flood" or "zero-hop"`))
	}
	if err == nil {
		err = b.AdvertiseRoom(r.Context(), id, in.Mode == "flood")
	}
	s.roomDone(w, err)
}

func (s *Server) handleClearRoomStats(w http.ResponseWriter, r *http.Request) {
	b, id, ok := s.roomRoute(w, r)
	if !ok {
		return
	}
	s.roomDone(w, b.ClearRoomStats(r.Context(), id))
}
