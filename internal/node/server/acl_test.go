package server

import (
	"encoding/binary"
	"encoding/hex"
	"maps"
	"testing"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
)

// memACL is an ACLStore that holds what a restart would load.
type memACL map[[32]byte]Client

func (m memACL) Load() (out []Client, err error) {
	for _, c := range m {
		out = append(out, c)
	}
	return out, nil
}
func (m memACL) Save(c Client)       { m[c.PubKey] = c }
func (m memACL) Delete(pub [32]byte) { delete(m, pub) }

func key(n byte) [32]byte { return [32]byte{n, 1} }

func hexKey(pub [32]byte) string { return hex.EncodeToString(pub[:]) }

func testIdentity(n byte) meshcore.LocalIdentity {
	return meshcore.NewLocalIdentityFromSeed([32]byte{n})
}

func aclServer(t *testing.T, saved memACL) *testServer {
	return newTestServer(t, Settings{Name: "rp", AdminPassword: "adm", GuestPassword: "gst", ReadOnlyPassword: "ro"},
		func(o *Options) { o.ACL = saved })
}

// handleLoginReq: a password others know too is worth a login, but it is not saved and never lowers a saved role.
func TestLogin_SharedPasswords(t *testing.T) {
	saved := memACL{}
	r := aclServer(t, saved)
	for _, c := range []struct {
		client   byte
		password string
		ok       bool
		perms    int
		shared   bool
		saved    int // clients the store holds afterwards
	}{
		{1, "gst", true, PermGuest, true, 0},
		{1, "ro", true, PermReadOnly, true, 0},
		{1, "gst", true, PermGuest, true, 0}, // one shared login replaces another, even downwards
		{1, "adm", true, PermAdmin, false, 1},
		{1, "ro", true, PermAdmin, false, 1},
		{1, "gst", true, PermAdmin, false, 1},
		{1, "", true, PermAdmin, false, 1},
		{1, "nope", false, 0, false, 1},
		{2, "", false, 0, false, 1}, // no blank guest password here
	} {
		ts := uint32(time.Now().UnixNano() / 1000)
		got, _, ok := r.login(key(c.client), c.password, ts)
		if ok != c.ok || got.Permissions != c.perms || got.SharedLogin != c.shared {
			t.Errorf("client %d as %q: perms %d shared %v ok %v, want %d %v %v", c.client, c.password, got.Permissions, got.SharedLogin, ok, c.perms, c.shared, c.ok)
		}
		if len(saved) != c.saved {
			t.Errorf("client %d as %q: %d saved, want %d", c.client, c.password, len(saved), c.saved)
		}
	}
}

// applyPermissions: granting a role to a shared login makes it a saved one, and revoking forgets it and its route.
func TestSetACL_SavesASharedLogin(t *testing.T) {
	saved := memACL{}
	r := aclServer(t, saved)
	pub := key(1)
	r.login(pub, "ro", 1)
	if e := r.ACLList(); len(e) != 1 || e[0].Saved {
		t.Fatalf("list %+v, want one unsaved login", e)
	}
	if err := r.SetACL(hexKey(pub), PermReadOnly); err != nil {
		t.Fatal(err)
	}
	if c := saved[pub]; c.Permissions != PermReadOnly || c.SharedLogin {
		t.Errorf("saved %+v, want read-only", c)
	}
	if c, _, _ := r.login(pub, "gst", 2); c.Permissions != PermReadOnly {
		t.Errorf("a guest login lowered a granted role to %d", c.Permissions)
	}
	r.learnRoute(pub, nil, 1)
	if err := r.RevokeACL(hexKey(pub)); err != nil {
		t.Fatal(err)
	}
	if _, known := r.Client(pub); known || len(saved) != 0 || r.HasRoute(pub) {
		t.Errorf("after revoking: known %v, %d saved, route %v", known, len(saved), r.HasRoute(pub))
	}
}

// putClient's order: the quietest unsaved client goes first, a shared login never costs a saved one its place, and an admin never goes.
func TestACL_FullTable(t *testing.T) {
	seen := func(n int) time.Time { return time.Unix(int64(1000+n), 0) }
	fill := func(role func(n int) (perms int, shared bool)) (*testServer, memACL) {
		saved := memACL{}
		for n := range maxClients {
			perms, shared := role(n)
			saved[key(byte(n))] = Client{PubKey: key(byte(n)), Permissions: perms, SharedLogin: shared, LastSeen: seen(n)}
		}
		r := aclServer(t, maps.Clone(saved))
		r.opts.ACL = saved
		return r, saved
	}
	newcomer := key(200)
	for _, c := range []struct {
		name     string
		role     func(n int) (int, bool)
		password string
		evicted  int // -1 for refused
	}{
		{"guest over an unsaved one", func(n int) (int, bool) { return map[bool]int{true: PermGuest, false: PermReadWrite}[n >= 5], false }, "gst", 5},
		{"admin over an unsaved one", func(n int) (int, bool) { return PermReadOnly, n >= 7 }, "adm", 7},
		{"admin over a saved one", func(n int) (int, bool) { return map[bool]int{true: PermAdmin, false: PermReadWrite}[n < 3], false }, "adm", 3},
		{"guest when all are saved", func(int) (int, bool) { return PermReadWrite, false }, "gst", -1},
		{"admin when all are admins", func(int) (int, bool) { return PermAdmin, false }, "adm", -1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, saved := fill(c.role)
			_, _, ok := r.login(newcomer, c.password, 1)
			if ok != (c.evicted >= 0) {
				t.Fatalf("login %v, want %v", ok, c.evicted >= 0)
			}
			if n := len(r.Clients()); n != maxClients {
				t.Errorf("%d clients, want %d", n, maxClients)
			}
			for n := range maxClients {
				if _, known := r.Client(key(byte(n))); known == (n == c.evicted) {
					t.Errorf("client %d known: %v", n, known)
				}
			}
			if perms, shared := c.role(max(c.evicted, 0)); c.evicted >= 0 && perms != PermGuest && !shared {
				if _, still := saved[key(byte(c.evicted))]; still {
					t.Error("the evicted client is still saved")
				}
			}
		})
	}
	r, _ := fill(func(int) (int, bool) { return PermAdmin, false })
	if err := r.SetACL(hexKey(newcomer), PermReadOnly); err == nil {
		t.Error("a grant with no room was reported as done")
	}
}

// 1.19 keeps last_req_timestamp apart from last_timestamp: a request overtaking a text must not make the text a replay.
func TestReplayGuards_AreSeparate(t *testing.T) {
	self, client := testIdentity(1), testIdentity(2)
	var requests, texts int
	r := newTestServer(t, Settings{Name: "rp"}, func(o *Options) {
		o.OnRequest = func(Request) ([]byte, bool) { requests++; return []byte{1}, true }
		o.CLI = func(string) (string, bool) { texts++; return "ok", true }
	})
	r.onAir(t, self)
	r.putClient(Client{PubKey: client.PublicKey(), Permissions: PermAdmin, LastTimestamp: 100})
	req := func(ts uint32) { r.HandleReq(sealed(t, client, self, meshcore.PayloadTypeReq, ts, []byte{1})) }
	text := func(ts uint32) {
		r.HandleText(sealed(t, client, self, meshcore.PayloadTypeTxtMsg, ts, append([]byte{meshcore.TxtTypeCLIData << 2}, "ver"...)))
	}
	req(50)
	req(300)
	req(300) // a repeater refuses an equal one
	req(299)
	text(200)
	if requests != 2 || texts != 1 {
		t.Errorf("%d requests and %d texts accepted, want 2 and 1", requests, texts)
	}
}

// onPeerPathRecv and a blank-password login both count as activity, so the eviction order holds.
func TestActivity(t *testing.T) {
	self, client := testIdentity(1), testIdentity(2)
	r := aclServer(t, memACL{})
	r.onAir(t, self)
	pub := client.PublicKey()
	stale := func() {
		r.acl.Lock()
		r.acl.m[pub].LastSeen = time.Unix(1, 0)
		r.acl.Unlock()
	}
	fresh := func(what string) {
		if c, _ := r.Client(pub); time.Since(c.LastSeen) > time.Minute {
			t.Errorf("%s left the client's last activity at %v", what, c.LastSeen)
		}
	}
	r.putClient(Client{PubKey: pub, Permissions: PermAdmin})
	stale()
	r.login(pub, "", 1)
	fresh("a blank-password login")
	stale()
	path, err := (&meshcore.PathPayload{PathLength: meshcore.MakePathLen(1, 0), ExtraType: 0x0F}).ToBytes()
	if err != nil {
		t.Fatal(err)
	}
	r.HandlePath(sealedRaw(t, client, self, meshcore.PayloadTypePath, path))
	fresh("a path return")
}

// sealed is a client's direct packet of [timestamp][body] as it arrives.
func sealed(t *testing.T, from, to meshcore.LocalIdentity, payloadType byte, ts uint32, body []byte) *meshcore.Packet {
	t.Helper()
	return sealedRaw(t, from, to, payloadType, append(binary.LittleEndian.AppendUint32(nil, ts), body...))
}

func sealedRaw(t *testing.T, from, to meshcore.LocalIdentity, payloadType byte, plaintext []byte) *meshcore.Packet {
	t.Helper()
	secret, err := from.SharedSecret(to.Identity)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := meshcore.EncryptThenMAC(secret, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	payload := append([]byte{to.PublicKey()[0], from.PublicKey()[0]}, enc...)
	return &meshcore.Packet{Header: meshcore.MakeHeader(meshcore.RouteTypeDirect, payloadType, 0), Payload: payload}
}
