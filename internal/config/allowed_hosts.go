package config

import (
	"fmt"
	"slices"
	"strings"
)

const maxAllowedHosts = 32

// validateAllowedHosts wants bare lower-case names as a browser sends them, so a pasted address or a wildcard is refused rather than never matching.
func validateAllowedHosts(hosts []string) error {
	if len(hosts) > maxAllowedHosts {
		return fmt.Errorf("allowedHosts can hold at most %d names", maxAllowedHosts)
	}
	for i, h := range hosts {
		if !validHostName(h) {
			return fmt.Errorf("allowedHosts: %q must be just a name in lower case, such as owl.example.com, with no http://, port or *", h)
		}
		if slices.Contains(hosts[:i], h) {
			return fmt.Errorf("allowedHosts: %q is listed twice", h)
		}
	}
	return nil
}

func validHostName(h string) bool {
	return h != "" && len(h) <= 253 && !strings.HasPrefix(h, ".") && !strings.HasSuffix(h, ".") && !strings.ContainsFunc(h, notHostChar)
}

func notHostChar(r rune) bool {
	return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.')
}
