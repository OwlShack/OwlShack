package room

import (
	"context"
	"encoding/hex"
	"fmt"

	"github.com/OwlShack/OwlShack/internal/api"
	"github.com/OwlShack/OwlShack/internal/node/server"
	"github.com/OwlShack/OwlShack/internal/store"
)

// How far a member's posts have got.
const (
	DeliveryUpToDate = "upToDate"
	DeliveryWaiting  = "waiting"
	DeliveryNotHeard = "notHeard" // since the room started
	DeliveryStopped  = "stopped"  // after three pushes with no answer, until it is heard again
)

func (r *Room) Members() []api.RoomMember {
	acl := r.ACLList()
	out := make([]api.RoomMember, len(acl))
	for i, e := range acl {
		var pub [32]byte
		_, _ = hex.Decode(pub[:], []byte(e.PubKey))
		st := r.memberState(pub)
		m := api.RoomMember{
			PubKey: e.PubKey, Name: e.Name, Permission: e.Permission, Saved: e.Saved, LastSeen: e.LastSeen,
			SyncSince: int64(st.since), Unsynced: r.unsyncedCount(pub),
		}
		switch {
		case !st.heard:
			m.Delivery = DeliveryNotHeard
		case st.failures >= maxPushFailures:
			m.Delivery = DeliveryStopped
		case m.Unsynced > 0:
			m.Delivery = DeliveryWaiting
		default:
			m.Delivery = DeliveryUpToDate
		}
		out[i] = m
	}
	return out
}

// memberStore is the ACL in room_members. Its writes read sync_since on the writer, so the newest one always wins.
type memberStore struct {
	r       *Room
	clients []server.Client
	perms   map[[32]byte]int // as stored, touched only on the writer
}

func (r *Room) loadMembers() (*memberStore, error) {
	rows, err := r.store.RoomMembers.List(context.Background(), r.id)
	if err != nil {
		return nil, fmt.Errorf("loading the members: %w", err)
	}
	s := &memberStore{r: r, perms: map[[32]byte]int{}}
	for _, row := range rows {
		if len(row.PubKey) != 32 {
			continue
		}
		pub := [32]byte(row.PubKey)
		s.clients = append(s.clients, server.Client{PubKey: pub, Permissions: row.Permissions, LastTimestamp: uint32(row.LastTimestamp), LastSeen: row.LastSeen})
		s.perms[pub] = row.Permissions
		r.push.members[pub] = &member{since: uint32(row.SyncSince)}
	}
	return s, nil
}

func (s *memberStore) Load() ([]server.Client, error) { return s.clients, nil }

func (s *memberStore) Save(c server.Client) {
	r := s.r
	r.store.WriteAsync(func() {
		row := store.RoomMember{
			RoomID: r.id, PubKey: c.PubKey[:], Permissions: c.Permissions, LastTimestamp: int64(c.LastTimestamp),
			LastSeen: c.LastSeen, SyncSince: int64(r.memberState(c.PubKey).since),
		}
		if err := r.store.RoomMembers.Upsert(context.Background(), &row); err != nil {
			r.log.Error("saving a member failed", "error", err)
			return
		}
		if was, known := s.perms[c.PubKey]; !known || was != c.Permissions {
			s.perms[c.PubKey] = c.Permissions
			r.membersChanged()
		}
	})
}

func (s *memberStore) Delete(pub [32]byte) {
	r := s.r
	r.store.WriteAsync(func() {
		delete(s.perms, pub)
		if err := r.store.RoomMembers.Delete(context.Background(), r.id, pub[:]); err != nil {
			r.log.Error("deleting a member failed", "error", err)
		}
	})
}

// saveSince stores where a saved member has got to; a guest has no row, so nothing changes.
func (r *Room) saveSince(pub [32]byte) {
	r.store.WriteAsync(func() {
		if err := r.store.RoomMembers.SetSyncSince(context.Background(), r.id, pub[:], int64(r.memberState(pub).since)); err != nil {
			r.log.Error("saving a member's sync time failed", "error", err)
		}
	})
}
