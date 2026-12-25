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
	PubKey        [32]byte
	Permissions   int    // firmware PERM_ACL_*, role in the low 2 bits
	LastTimestamp uint32 // newest login or request timestamp seen (replay guard)
	LastSeen      time.Time
}

func (c Client) Role() int { return c.Permissions & permRoleMask }

// ACLStore keeps the ACL across restarts; Save and Delete are called on the packet path, so they must not block.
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

func (s *Server) aclPut(c Client) {
	s.acl.Lock()
	s.acl.m[c.PubKey] = &c
	s.acl.Unlock()
	if s.opts.ACL != nil {
		s.opts.ACL.Save(c)
	}
}

func (s *Server) aclDelete(pub [32]byte) {
	s.acl.Lock()
	delete(s.acl.m, pub)
	s.acl.Unlock()
	if s.opts.ACL != nil {
		s.opts.ACL.Delete(pub)
	}
}

// touchClient mutates the cached entry in place; writing back a copy would revert a concurrent setperm.
func (s *Server) touchClient(pub [32]byte, mutate func(*Client)) {
	s.acl.Lock()
	cur := s.acl.m[pub]
	if cur == nil {
		s.acl.Unlock()
		return // revoked between the lookup and here
	}
	mutate(cur)
	cur.LastSeen = time.Now()
	cp := *cur
	s.acl.Unlock()
	if s.opts.ACL != nil {
		s.opts.ACL.Save(cp)
	}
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
}

// ACLList returns the current clients, most-recently-seen first.
func (s *Server) ACLList() []ACLEntry {
	clients := s.Clients()
	out := make([]ACLEntry, len(clients))
	for i, c := range clients {
		out[i] = ACLEntry{
			PubKey:     hex.EncodeToString(c.PubKey[:]),
			Name:       s.resolveName(c.PubKey),
			Permission: c.Permissions,
			LastSeen:   c.LastSeen.Unix(),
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
		s.aclDelete(pub)
		return nil
	}
	if len(b) != 32 {
		return fmt.Errorf("%w: full pubkey required to grant a role", errInvalidParams)
	}
	c, _ := s.Client([32]byte(b)) // keeps an existing client's replay timestamp
	c.PubKey = [32]byte(b)
	c.Permissions = perms & 0xFF
	c.LastSeen = time.Now()
	s.aclPut(c)
	return nil
}

// resolveName falls back to the companions table because a companion's own pubkey isn't in its peers list; "" when unknown.
func (s *Server) resolveName(pub [32]byte) string {
	st := s.opts.Store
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
