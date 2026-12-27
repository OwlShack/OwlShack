package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Another site's page may not change anything here, however it words the request; the UI, scripts and proxies still can.
func TestCrossOriginRequests(t *testing.T) {
	t.Parallel()
	s := hostServer(t)
	for _, tc := range []struct {
		name, method, path, origin, fetchSite string
		refused                               bool
	}{
		{"another site's form", "POST", "/api/backup/import", "http://evil.example", "cross-site", true},
		{"another site, older browser", "POST", "/api/backup/import", "http://evil.example", "", true},
		{"another port on this host", "POST", "/api/backup/import", "http://owl.lan:9999", "", true},
		{"a sandboxed frame", "POST", "/api/backup/import", "null", "", true},
		{"the UI", "POST", "/api/backup/import", "http://owl.lan:8080", "", false},
		{"the UI behind a proxy that rewrites Host", "POST", "/api/backup/import", "https://owl.example", "same-origin", false},
		{"curl", "POST", "/api/backup/import", "", "", false},
		{"a link from another site", "GET", "/", "", "cross-site", false},
	} {
		r := httptest.NewRequest(tc.method, "http://owl.lan:8080"+tc.path, strings.NewReader("{}"))
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if tc.fetchSite != "" {
			r.Header.Set("Sec-Fetch-Site", tc.fetchSite)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		if got := rec.Code == http.StatusForbidden; got != tc.refused {
			t.Errorf("%s: %d, want refused %v", tc.name, rec.Code, tc.refused)
		}
	}
}

func TestPageCarriesTheSecurityPolicy(t *testing.T) {
	t.Parallel()
	s := hostServer(t)
	for _, path := range []string{"/", "/map"} {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "script-src 'self'") || !strings.Contains(got, "base-uri 'none'") {
			t.Errorf("%s: policy %q", path, got)
		}
	}
}
