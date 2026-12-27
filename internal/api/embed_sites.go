package api

import (
	"net/http"
	"strings"
)

// frameAncestors is the policy's list of who may show the page in a frame: ourselves and the saved sites, so no other site can hide it under its own buttons.
func (s *Server) frameAncestors(r *http.Request) string {
	const own = "; frame-ancestors 'self'"
	if strings.HasPrefix(r.URL.Path, "/assets/") {
		return own
	}
	sites, err := s.store.Settings.EmbedSites(r.Context())
	if err != nil {
		s.log.Error("failed to read the sites that may embed OwlShack; allowing none", "err", err)
		return own
	}
	return strings.Join(append([]string{own}, sites...), " ")
}

func (s *Server) handlePutEmbedSites(w http.ResponseWriter, r *http.Request) {
	b, ok := s.configBackend(w)
	if !ok {
		return
	}
	var in EmbedSitesInput
	if err := readJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if in.Sites == nil {
		writeError(w, http.StatusBadRequest, "sites is required; send [] for none")
		return
	}
	if err := b.SaveEmbedSites(r.Context(), in); err != nil {
		writeConfigError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
