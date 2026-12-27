package config

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const maxEmbedSites = 32

// validateEmbedSites wants whole origins and nothing else: they go into a response header, where a space or semicolon would change the policy.
func validateEmbedSites(sites []string) error {
	if len(sites) > maxEmbedSites {
		return fmt.Errorf("embedSites can hold at most %d addresses", maxEmbedSites)
	}
	for i, s := range sites {
		if !validOrigin(s) {
			return fmt.Errorf("embedSites: %q must be a site's address in lower case, such as http://homeassistant.local:8123, with nothing after the port", s)
		}
		if slices.Contains(sites[:i], s) {
			return fmt.Errorf("embedSites: %q is listed twice", s)
		}
	}
	return nil
}

func validOrigin(s string) bool {
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok || scheme != "http" && scheme != "https" {
		return false
	}
	host, port, hasPort := strings.Cut(rest, ":")
	if hasPort {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	return validHostName(host)
}
