package api

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
)

// localSuffixes are names no public DNS answers for, so a website can't point one at this host.
var localSuffixes = []string{".localhost", ".local", ".localdomain", ".lan", ".home", ".home.arpa", ".internal"}

// requestHost is the name the browser used, without its port, lower case.
func requestHost(r *http.Request) string {
	h := r.Host
	if name, _, err := net.SplitHostPort(h); err == nil {
		h = name
	}
	return strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
}

// localHost reports a name only this network can give out: an IP address, a name without a dot, or a local suffix.
func localHost(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil || !strings.Contains(host, ".") {
		return true
	}
	return slices.ContainsFunc(localSuffixes, func(s string) bool { return strings.HasSuffix(host, s) })
}

// envHosts are the names ALLOWED_HOSTS adds, for an install reached only through a proxy.
func envHosts() []string {
	hosts := strings.FieldsFunc(strings.ToLower(os.Getenv("ALLOWED_HOSTS")), func(r rune) bool { return r == ',' || r == ' ' })
	for _, h := range hosts {
		if strings.ContainsAny(h, "/:*") || strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") {
			slog.Warn("ALLOWED_HOSTS has a name no browser will match; give just the name, such as owl.example.com", "name", h)
		}
	}
	return hosts
}

// hostAllowed reports whether the UI may be reached by this name. A site that points its own domain at us (DNS rebinding) would otherwise be same-origin.
func (s *Server) hostAllowed(ctx context.Context, host string) (bool, error) {
	if localHost(host) || slices.Contains(s.envHosts, host) {
		return true, nil
	}
	saved, err := s.store.Settings.AllowedHosts(ctx)
	return slices.Contains(saved, host), err
}

// refuseUnknownHost answers a request for a name we don't know, saying how to add it, and reports whether it did.
func (s *Server) refuseUnknownHost(w http.ResponseWriter, r *http.Request) bool {
	host := requestHost(r)
	ok, err := s.hostAllowed(r.Context(), host)
	if err != nil {
		s.serverError(w, "failed to read the allowed web addresses", err)
		return true
	}
	if ok {
		return false
	}
	s.log.Warn("refused a request for an address OwlShack doesn't know; add it in Settings if it is yours", "host", host, "path", r.URL.Path)
	msg := fmt.Sprintf("OwlShack doesn't know the address %q. If it is yours, open OwlShack by its IP address and add the name in Settings under Web addresses, or start OwlShack with ALLOWED_HOSTS=%s.", host, host)
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusForbidden, msg)
		return true
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, msg, http.StatusForbidden)
	return true
}

func (s *Server) handlePutAllowedHosts(w http.ResponseWriter, r *http.Request) {
	b, ok := s.configBackend(w)
	if !ok {
		return
	}
	var in AllowedHostsInput
	if err := readJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if in.Hosts == nil {
		writeError(w, http.StatusBadRequest, "hosts is required; send [] for none")
		return
	}
	if host := requestHost(r); !localHost(host) && !slices.Contains(s.envHosts, host) && !slices.Contains(*in.Hosts, host) {
		writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("you are using OwlShack through %s, so removing it would lock you out; open OwlShack by its IP address to remove it", host))
		return
	}
	if err := b.SaveAllowedHosts(r.Context(), in); err != nil {
		writeConfigError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
