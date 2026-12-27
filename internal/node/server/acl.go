package server

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/store"
)

// Permission levels as the ACL stores them (int); the role is the low 2 bits.
const (
	PermGuest     = int(meshcore.PermACLGuest)
	PermReadOnly  = int(meshcore.PermACLReadOnly)
	PermReadWrite = int(meshcore.PermACLReadWrite)
	PermAdmin     = int(meshcore.PermACLAdmin)
	permRoleMask  = int(meshcore.PermACLRoleMask)
)

// Client is one node that has logged in, the firmware's ClientInfo.
type Client struct {
	PubKey      [32]byte
	Permissions int  // firmware PERM_ACL_*, role in the low 2 bits
	SharedLogin bool // the role came from a password others know too, so it lasts only until a restart

	// Replay guards; a client's requests and its texts and logins can overtake each other, so each has its own.
	LastTimestamp    uint32 // newest login or text
	LastReqTimestamp uint32 // newest request, not saved
	LastSeen         time.Time
}

// Saved reports a client the store keeps; guests and shared logins live in memory only.
func (c Client) Saved() bool { return c.Role() != PermGuest && !c.SharedLogin }

// maxClients is the firmware's MAX_CLIENTS; a stored list already longer is kept.
const maxClients = 32

func (c Client) Role() int { return c.Permissions & permRoleMask }

// ACLStore keeps the ACL across restarts; Save and Delete are called on the packet path and under the ACL lock, so they must not block or call back.
type ACLStore interface {
	Load() ([]Client, error)
	Save(c Client)
	Delete(pub [32]byte)
}

// aclCache mirrors the stored ACL so the packet path never hits the DB; changes write through.
type aclCache struct {
	sync.RWMutex
	m map[[32]byte]*Client
}

func (s *Server) aclLoad() {
	if s.opts.ACL == nil {
		return
	}
	clients, err := s.opts.ACL.Load()
	if err != nil {
		s.log.Error("acl load failed", "error", err)
		return
	}
	s.acl.Lock()
	defer s.acl.Unlock()
	for _, c := range clients {
		s.acl.m[c.PubKey] = &c
	}
}

// Client returns a copy of the cached entry.
func (s *Server) Client(pub [32]byte) (Client, bool) {
	s.acl.RLock()
	defer s.acl.RUnlock()
	if c := s.acl.m[pub]; c != nil {
		return *c, true
	}
	return Client{}, false
}

// Clients returns a copy of every cached entry, ordered by key.
func (s *Server) Clients() []Client {
	s.acl.RLock()
	out := make([]Client, 0, len(s.acl.m))
	for _, c := range s.acl.m {
		out = append(out, *c)
	}
	s.acl.RUnlock()
	sort.Slice(out, func(i, j int) bool { return string(out[i].PubKey[:]) < string(out[j].PubKey[:]) })
	return out
}

// admit is ClientACL::putClient: it finds the client or makes room for a new one, then lets mutate change it; false when mutate refuses or the table has no room.
func (s *Server) admit(pub [32]byte, shared bool, mutate func(*Client) bool) (Client, bool) {
	s.acl.Lock()
	cur := s.acl.m[pub]
	next := Client{PubKey: pub}
	var evicted *Client
	if cur != nil {
		next = *cur
	} else if len(s.acl.m) >= maxClients {
		if evicted = s.acl.evictable(shared); evicted == nil {
			s.acl.Unlock()
			s.log.Warn("client refused: the access list is full", "client", hex.EncodeToString(pub[:6]), "max", maxClients)
			return Client{}, false
		}
	}
	if !mutate(&next) {
		s.acl.Unlock()
		return Client{}, false
	}
	next.LastSeen = time.Now()
	if evicted != nil {
		delete(s.acl.m, evicted.PubKey)
		s.persist(*evicted, Client{PubKey: evicted.PubKey})
	}
	s.persist(s.acl.value(pub), next)
	s.acl.m[pub] = &next
	s.acl.Unlock()
	if evicted != nil {
		s.log.Info("client forgotten to make room", "client", hex.EncodeToString(evicted.PubKey[:6]))
		s.dropClientState(evicted.PubKey)
	}
	return next, true
}

// evictable is the quietest client the firmware would give up for a new one: an unsaved one first, then for a login of its own one that is not an admin.
func (a *aclCache) evictable(shared bool) *Client {
	var unsaved, saved *Client
	for _, c := range a.m {
		switch {
		case c.Role() == PermAdmin:
		case !c.Saved():
			if unsaved == nil || c.LastSeen.Before(unsaved.LastSeen) {
				unsaved = c
			}
		case saved == nil || c.LastSeen.Before(saved.LastSeen):
			saved = c
		}
	}
	if unsaved != nil || shared {
		return unsaved
	}
	return saved
}

func (a *aclCache) value(pub [32]byte) Client {
	if c := a.m[pub]; c != nil {
		return *c
	}
	return Client{PubKey: pub}
}

// persist writes a change through; called under the ACL lock, so the store sees changes in order.
func (s *Server) persist(before, after Client) {
	switch {
	case s.opts.ACL == nil:
	case after.Saved():
		s.opts.ACL.Save(after)
	case before.Saved():
		s.opts.ACL.Delete(after.PubKey)
	}
}

func (s *Server) forget(pub [32]byte) {
	s.acl.Lock()
	s.persist(s.acl.value(pub), Client{PubKey: pub})
	delete(s.acl.m, pub)
	s.acl.Unlock()
	s.dropClientState(pub)
}

// touchClient mutates the cached entry in place; writing back a copy would revert a concurrent setperm. False when it was revoked meanwhile.
func (s *Server) touchClient(pub [32]byte, mutate func(*Client)) (Client, bool) {
	s.acl.Lock()
	defer s.acl.Unlock()
	cur := s.acl.m[pub]
	if cur == nil {
		return Client{}, false
	}
	before := *cur
	if mutate != nil {
		mutate(cur)
	}
	cur.LastSeen = time.Now()
	s.persist(before, *cur)
	return *cur, true
}

// findClient ties a packet to a logged-in client by prefix byte plus MAC; ECDH runs outside the lock because it is slow.
func (s *Server) findClient(src byte, verify func(secret []byte) bool) (Client, []byte, bool) {
	for _, c := range s.Clients() {
		if c.PubKey[0] != src {
			continue
		}
		secret, err := s.node.SharedSecret(meshcore.NewIdentity(c.PubKey))
		if err != nil {
			continue
		}
		if verify(secret) {
			return c, secret, true
		}
	}
	return Client{}, nil, false
}

// aclMatchPrefix mirrors the firmware ClientACL::getClient byte-prefix compare.
func (s *Server) aclMatchPrefix(prefix []byte) (pub [32]byte, ok bool) {
	for _, c := range s.Clients() {
		if string(c.PubKey[:len(prefix)]) == string(prefix) {
			return c.PubKey, true
		}
	}
	return pub, false
}

// ACLEntry is an ACL row for the API.
type ACLEntry struct {
	PubKey     string `json:"pubkey"`
	Name       string `json:"name"`       // resolved from peers/companions; "" if unknown
	Permission int    `json:"permission"` // 0=guest 1=read-only 2=read-write 3=admin
	LastSeen   int64  `json:"lastSeen"`   // unix seconds
	Saved      bool   `json:"saved"`      // false is forgotten at a restart
}

// ACLList returns the current clients, most-recently-seen first.
func (s *Server) ACLList() []ACLEntry {
	clients := s.Clients()
	out := make([]ACLEntry, len(clients))
	for i, c := range clients {
		out[i] = ACLEntry{
			PubKey:     hex.EncodeToString(c.PubKey[:]),
			Name:       s.ResolveName(c.PubKey),
			Permission: c.Permissions,
			LastSeen:   c.LastSeen.Unix(),
			Saved:      c.Saved(),
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastSeen > out[j].LastSeen })
	return out
}

// RevokeACL mirrors an admin `setperm <pubkey> 0`.
func (s *Server) RevokeACL(pubHex string) error { return s.SetACL(pubHex, 0) }

var (
	errBadPubKey     = errors.New("bad pubkey")
	errInvalidParams = errors.New("invalid params")
)

// SetACL ports ClientACL::applyPermissions: a guest role revokes and accepts a pubkey prefix, any other role needs the full key.
func (s *Server) SetACL(pubHex string, perms int) error {
	b, err := hex.DecodeString(strings.TrimSpace(pubHex))
	if err != nil || len(b) == 0 || len(b) > 32 {
		return errBadPubKey
	}
	if perms&permRoleMask == PermGuest {
		pub, ok := s.aclMatchPrefix(b)
		if !ok {
			return fmt.Errorf("%w: client not found", errInvalidParams)
		}
		s.forget(pub)
		return nil
	}
	if len(b) != 32 {
		return fmt.Errorf("%w: full pubkey required to grant a role", errInvalidParams)
	}
	if _, ok := s.admit([32]byte(b), false, func(c *Client) bool {
		c.Permissions, c.SharedLogin = perms&0xFF, false
		return true
	}); !ok {
		return fmt.Errorf("%w: the access list is full of admins (%d)", errInvalidParams, maxClients)
	}
	return nil
}

func (s *Server) ResolveName(pub [32]byte) string { return PeerName(s.opts.Store, pub) }

// PeerName falls back to the companions table because a companion's own pubkey isn't in its peers list; "" when unknown.
func PeerName(st *store.Store, pub [32]byte) string {
	if st == nil {
		return ""
	}
	if p, err := st.Peers.GetByPubKey(context.Background(), pub[:]); err == nil && p != nil && p.Name != "" {
		return p.Name
	}
	pubHex := hex.EncodeToString(pub[:])
	if comps, err := st.Companions.List(context.Background()); err == nil {
		for _, c := range comps {
			if strings.EqualFold(c.PubKey, pubHex) {
				return c.Name
			}
		}
	}
	return ""
}
