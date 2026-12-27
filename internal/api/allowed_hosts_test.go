package api

import (
	"context"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/OwlShack/OwlShack/internal/store"
)

// httptest's requests are for example.com, which this package's servers take as an allowed name.
func TestMain(m *testing.M) {
	os.Setenv("ALLOWED_HOSTS", "Example.com, proxy.example")
	os.Exit(m.Run())
}

func hostServer(t *testing.T, saved ...string) *Server {
	t.Helper()
	st, err := store.Open(t.Context(), t.TempDir()+"/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.WriteSync(func() {
		err = st.Settings.Set(t.Context(), &store.Settings{ConnectionType: "serial", MapProvider: "osm", MapDarkStyle: "original", PacketRetentionDays: 30, AllowedHosts: saved})
	})
	if err != nil {
		t.Fatal(err)
	}
	return NewServer(st, fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func requestFor(s *Server, method, host, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = host
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	return rec
}

// A website that points its own domain at us gets nothing, while every way of reaching us at home keeps working.
func TestUnknownHostsAreRefused(t *testing.T) {
	t.Parallel()
	s := hostServer(t, "owl.example.net")
	for host, want := range map[string]int{
		"192.168.1.20:8080": 200, "localhost:8080": 200, "[::1]:8080": 200, "[fe80::1]": 200, "10.0.0.1": 200, "": 200,
		"owlshack:8080": 200, "pi.local": 200, "PI.LOCAL:8080": 200, "pi.lan": 200, "pi.home.arpa": 200, "owl.internal": 200, "localhost.": 200,
		"owl.example.net": 200, "OWL.example.net:443": 200, "owl.example.net.": 200, "proxy.example": 200,
		"evil.example": 403, "evil.example:8080": 403, "evil.example.": 403, "owl.example.net.evil.example": 403, "x.owl.example.net": 403,
		"local.evil.example": 403, "pi.local.evil.example": 403, "127.0.0.1.evil.example": 403, "evillocal.example": 403,
	} {
		for _, path := range []string{"/", "/api/config/settings"} {
			if got := requestFor(s, "GET", host, path, "").Code; got != want {
				t.Errorf("%q%s = %d, want %d", host, path, got, want)
			}
		}
	}
	if body := requestFor(s, "GET", "evil.example", "/", "").Body.String(); !strings.Contains(body, "Web addresses") || !strings.Contains(body, "evil.example") {
		t.Errorf("the refusal doesn't say how to add the name: %q", body)
	}
	if got := requestFor(s, "GET", "evil.example", "/api/ws", "").Code; got != http.StatusForbidden {
		t.Errorf("WebSocket for an unknown name = %d, want 403", got)
	}
}

// The name in use can't be taken off the list from a page that depends on it.
func TestPutAllowedHosts_Refusals(t *testing.T) {
	t.Parallel()
	s := hostServer(t, "owl.example.net")
	s.SetBackend(&hostBackend{})
	for _, tc := range []struct {
		host, body string
		want       int
	}{
		{"owl.example.net", `{"hosts":[]}`, 422},
		{"owl.example.net", `{"hosts":["owl.example.net","two.example"]}`, 204},
		{"192.168.1.20", `{"hosts":[]}`, 204},
		{"proxy.example", `{"hosts":[]}`, 204},
		{"192.168.1.20", `{}`, 400},
	} {
		if got := requestFor(s, "PUT", tc.host, "/api/config/allowed-hosts", tc.body).Code; got != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.host, tc.body, got, tc.want)
		}
	}
}

type hostBackend struct {
	Backend
	password string // what the last login used
}

func (b *hostBackend) SaveAllowedHosts(context.Context, AllowedHostsInput) error { return nil }

func (b *hostBackend) Repeater(string) (*RepeaterOps, bool) {
	return &RepeaterOps{
		Login: func(_, password string) (any, error) {
			b.password = password
			return map[string]bool{"success": true}, nil
		},
		RoomLogin: func(_, password string, _ uint32) (any, error) {
			b.password = password
			return map[string]bool{"success": true}, nil
		},
	}, true
}

// A saved password never leaves the server: the page learns only that there is one, and logs in by asking for it to be used.
func TestSavedPasswords(t *testing.T) {
	t.Parallel()
	s, b := hostServer(t), &hostBackend{}
	s.SetBackend(b)
	c, pub, bare := store.Companion{Name: "home"}, make([]byte, 32), make([]byte, 32)
	pub[0], bare[0] = 1, 2
	var err error
	s.store.WriteSync(func() {
		if err = s.store.Companions.Create(t.Context(), &c); err != nil {
			return
		}
		for _, pk := range [][]byte{pub, bare} {
			if err = s.store.Contacts.Add(t.Context(), c.ID, pk, "n", "REPEATER"); err != nil {
				return
			}
		}
		err = s.store.Contacts.UpdateMetadata(t.Context(), c.ID, pub, store.ContactMetadata{RepeaterPassword: "rpt-pw", RoomPassword: "room-pw", TelemPerms: 5})
	})
	if err != nil {
		t.Fatal(err)
	}
	base, key := "/api/companions/home", hex.EncodeToString(pub)
	for _, path := range []string{"/contacts", "/contacts/" + key, "/conversations"} {
		rec := requestFor(s, "GET", "localhost", base+path, "")
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "-pw") {
			t.Errorf("%s = %d and holds a password: %s", path, rec.Code, rec.Body)
		}
	}
	got := requestFor(s, "GET", "localhost", base+"/contacts/"+key, "").Body.String()
	if !strings.Contains(got, `"repeaterPasswordSet":true`) || !strings.Contains(got, `"roomPasswordSet":true`) || !strings.Contains(got, `"telemPerms":5`) {
		t.Errorf("contact = %s, want both passwords marked saved and the rest kept", got)
	}
	for _, tc := range []struct {
		path, body, used string
		want             int
	}{
		{"/repeaters/" + key, `{"useSaved":true}`, "rpt-pw", 200},
		{"/rooms/" + key, `{"useSaved":true}`, "room-pw", 200},
		{"/repeaters/" + key, `{"password":"typed"}`, "typed", 200},
		{"/repeaters/" + key, `{"password":""}`, "", 200},
		{"/repeaters/" + key, `{"password":"typed","useSaved":true}`, "none", 400},
		{"/repeaters/" + hex.EncodeToString(bare), `{"useSaved":true}`, "none", 422},
		{"/rooms/" + strings.Repeat("ff", 32), `{"useSaved":true}`, "none", 422},
	} {
		b.password = "none"
		if got := requestFor(s, "POST", "localhost", base+tc.path+"/login", tc.body).Code; got != tc.want || b.password != tc.used {
			t.Errorf("%s %s = %d with password %q, want %d with %q", tc.path[:10], tc.body, got, b.password, tc.want, tc.used)
		}
	}
	// A patch that leaves the passwords out keeps them.
	if got := requestFor(s, "PATCH", "localhost", base+"/contacts/"+key, `{"monitor":true}`).Code; got != http.StatusNoContent {
		t.Fatalf("PATCH = %d", got)
	}
	if ct, err := s.store.Contacts.Get(t.Context(), c.ID, pub); err != nil || ct.Metadata.RepeaterPassword != "rpt-pw" || ct.Metadata.RoomPassword != "room-pw" {
		t.Errorf("stored %+v, %v", ct, err)
	}
}

func (b *hostBackend) Companions() []CompanionInfo { return nil }
