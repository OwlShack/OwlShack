package api

import (
	"context"
	"strings"
	"testing"

	"github.com/OwlShack/OwlShack/internal/store"
)

func (b *hostBackend) SaveEmbedSites(context.Context, EmbedSitesInput) error { return nil }

// Only our own page and the saved sites may frame the UI, and a save counts from the next page load.
func TestOnlySavedSitesMayFrameThePage(t *testing.T) {
	t.Parallel()
	s := hostServer(t)
	check := func(path, want string) {
		t.Helper()
		policy := requestFor(s, "GET", "localhost", path, "").Header().Get("Content-Security-Policy")
		if _, got, _ := strings.Cut(policy, "frame-ancestors "); got != want {
			t.Errorf("%s: frame-ancestors %q, want %q", path, got, want)
		}
	}
	for _, path := range []string{"/", "/map", "/index.html", "/assets/x.js"} {
		check(path, "'self'")
	}
	var err error
	s.store.WriteSync(func() {
		err = s.store.Settings.Set(t.Context(), &store.Settings{ConnectionType: "serial", MapProvider: "osm", MapDarkStyle: "original", PacketRetentionDays: 30, EmbedSites: []string{"http://ha.local:8123", "https://ha.example"}})
	})
	if err != nil {
		t.Fatal(err)
	}
	check("/", "'self' http://ha.local:8123 https://ha.example")
	check("/map", "'self' http://ha.local:8123 https://ha.example")
}

func TestPutEmbedSites(t *testing.T) {
	t.Parallel()
	s := hostServer(t)
	s.SetBackend(&hostBackend{})
	for body, want := range map[string]int{`{"sites":[]}`: 204, `{"sites":["http://ha.local:8123"]}`: 204, `{}`: 400, `{"sites":null}`: 400, `x`: 400} {
		if got := requestFor(s, "PUT", "localhost", "/api/config/embed-sites", body).Code; got != want {
			t.Errorf("%s = %d, want %d", body, got, want)
		}
	}
}
