package server

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/config"
)

const (
	// Firmware RegionMap::exportTo(reply, 160): the tree is cut at 159 bytes.
	regionTreeMax = 159
	// Firmware exportNamesTo max_len for `region list`.
	regionListMax    = 160
	maxRegionNameLen = 30
)

// MeshRegions keys each named region as the firmware's getTransportKeysFor does (NewRegion); "*" is never a named region.
func MeshRegions(regions []config.RepeaterRegion) (named []*meshcore.Region, wildcardFlags uint8) {
	for _, rg := range regions {
		if rg.Name == config.WildcardRegion {
			if rg.DenyFlood {
				wildcardFlags = meshcore.RegionDenyFlood
			}
			continue
		}
		reg := meshcore.NewRegion(rg.Name)
		if rg.DenyFlood {
			reg.Flags |= meshcore.RegionDenyFlood
		}
		named = append(named, reg)
	}
	return named, wildcardFlags
}

// UpdateRegions changes the running node's regions in place, so a region-only edit doesn't restart it and wipe routes and counters.
func (s *Server) UpdateRegions(regions []config.RepeaterRegion) {
	named, wildcardFlags := MeshRegions(regions)
	rm := s.node.Regions()
	rm.SetWildcardFlags(wildcardFlags)

	want := make(map[string]*meshcore.Region, len(named))
	for _, rg := range named {
		want[rg.Name] = rg
	}
	// A deny-flood change is remove+re-add: mutating a returned *Region would race FindFloodMatch on the packet path.
	for _, cur := range rm.All() {
		w, keep := want[cur.Name]
		if !keep {
			rm.Remove(cur.Name)
			continue
		}
		if cur.Flags == w.Flags {
			delete(want, cur.Name) // unchanged — leave in place
		} else {
			rm.Remove(cur.Name) // re-added below with the new flags
		}
	}
	for _, rg := range want {
		rm.Add(rg)
	}
}

// cliRegion ports CommonCLI::handleRegionCmd; parents are kept by name, with "*" at the top.
func (s *Server) cliRegion(cmd string) string {
	if cmd == "region def" || strings.HasPrefix(cmd, "region def ") {
		return s.cliRegionDef(strings.TrimPrefix(cmd, "region def"))
	}
	parts := strings.SplitN(cmd, " ", 5)
	if len(parts) > 4 {
		parts = parts[:4] // Utils::parseTextParts(max=4) drops the rest
	}
	n := len(parts)
	sub := ""
	if n >= 2 {
		sub = parts[1]
	}
	arg := ""
	if n >= 3 {
		arg = parts[2]
	}
	cfg := s.Settings()

	switch {
	case n == 1:
		return s.regionTree()
	case sub == "load":
		s.mu.Lock()
		s.regionLoad = &regionLoad{stack: [8]string{config.WildcardRegion}}
		s.mu.Unlock()
		return "" // the firmware replies nothing; each following line is a region until a blank one
	case sub == "save":
		return "OK" // every change is already persisted by reconfigure
	case n >= 3 && (sub == "allowf" || sub == "denyf"):
		name, ok := regionByPrefix(cfg.Regions, arg)
		if !ok {
			return "Err - unknown region"
		}
		deny := sub == "denyf"
		return s.apply(func(c *Settings) { setRegionDeny(c, name, deny) }, "OK")
	case n >= 3 && sub == "get":
		name, ok := regionByPrefix(cfg.Regions, arg)
		if !ok {
			return "Err - unknown region"
		}
		flag := "F"
		if regionDenies(cfg.Regions, name) {
			flag = ""
		}
		if p := regionParent(cfg.Regions, name); p != "" && p != config.WildcardRegion {
			return " " + name + " (" + p + ") " + flag
		}
		return " " + name + " " + flag
	case n >= 3 && sub == "home":
		name, ok := regionByPrefix(cfg.Regions, arg)
		if !ok {
			return "Err - unknown region"
		}
		home := name
		if home == config.WildcardRegion {
			home = "" // home_id 0 is the wildcard
		}
		return s.apply(func(c *Settings) { c.HomeRegion = home }, " home is now "+name)
	case n == 2 && sub == "home":
		if cfg.HomeRegion == "" {
			return " home is *"
		}
		return " home is " + cfg.HomeRegion
	case n >= 3 && sub == "default": // the default advert scope (firmware default_scope)
		if arg == "<null>" {
			return s.apply(func(c *Settings) { c.FloodScope = config.ScopeEverywhere }, " default scope is now <null>")
		}
		name, ok := regionByPrefix(cfg.Regions, arg)
		if !ok {
			if _, name, ok = putRegion(cfg.Regions, arg, config.WildcardRegion); !ok {
				return "Err - region table full"
			}
		}
		if name == config.WildcardRegion {
			return "Err - region table full" // our config can't scope adverts to "*"
		}
		if strings.HasPrefix(name, "$") {
			return "Err - a private region can't be the default here" // we can't load its keys, so adverts would go unscoped
		}
		return s.apply(func(c *Settings) {
			setRegionDeny(c, name, false) // firmware: def->flags = 0, auto-creating if missing
			c.FloodScope = config.ScopeForRegionName(name)
		}, " default scope is now "+name)
	case n == 2 && sub == "default":
		name, ok := cfg.FloodScope.RegionName()
		if !ok {
			return " default scope is <null>"
		}
		return " default scope is " + name
	case n >= 3 && sub == "put":
		parent := config.WildcardRegion
		if n >= 4 {
			p, ok := regionByPrefix(cfg.Regions, parts[3])
			if !ok {
				return "Err - unknown parent"
			}
			parent = p
		}
		if _, _, ok := putRegion(cfg.Regions, arg, parent); !ok {
			return "Err - unable to put"
		}
		return s.apply(func(c *Settings) {
			if regions, name, ok := putRegion(c.Regions, arg, parent); ok {
				c.Regions = regions
				setRegionDeny(c, name, false) // firmware: region->flags = 0
			}
		}, "OK - (flood allowed)")
	case n >= 3 && sub == "remove":
		if arg == config.WildcardRegion {
			return "Err - not empty" // the wildcard can't be removed
		}
		name, ok := regionByName(cfg.Regions, arg)
		if !ok {
			return "Err - not found"
		}
		if slices.ContainsFunc(cfg.Regions, func(rg config.RepeaterRegion) bool { return rg.Parent == name }) {
			return "Err - not empty" // RegionMap::removeRegion: children first
		}
		return s.apply(func(c *Settings) {
			c.Regions = slices.DeleteFunc(c.Regions, func(rg config.RepeaterRegion) bool { return rg.Name == name })
			if c.HomeRegion == name {
				c.HomeRegion = ""
			}
			if c.FloodScope.NamesRegion(name) {
				c.FloodScope = config.ScopeEverywhere // the firmware's default_id no longer finds a region
			}
		}, "OK")
	case n >= 3 && sub == "list":
		switch arg {
		case "allowed", "denied":
			if names := regionList(cfg.Regions, arg == "denied"); names != "" {
				return names
			}
			return "-none-"
		default:
			return "Err - use 'allowed' or 'denied'"
		}
	default:
		return "Err - ??"
	}
}

// regionByName is RegionMap::findByName: exact match, "#" ignored.
func regionByName(regions []config.RepeaterRegion, name string) (string, bool) {
	if name == config.WildcardRegion {
		return name, true
	}
	name = strings.TrimPrefix(name, "#")
	for _, rg := range regions {
		if strings.TrimPrefix(rg.Name, "#") == name {
			return rg.Name, true
		}
	}
	return "", false
}

// regionByPrefix is RegionMap::findByNamePrefix: exact match wins, else the last region starting with the prefix.
func regionByPrefix(regions []config.RepeaterRegion, prefix string) (string, bool) {
	if name, ok := regionByName(regions, prefix); ok {
		return name, true
	}
	prefix = strings.TrimPrefix(prefix, "#")
	partial := ""
	for _, rg := range regions {
		if rg.Name != config.WildcardRegion && strings.HasPrefix(strings.TrimPrefix(rg.Name, "#"), prefix) {
			partial = rg.Name
		}
	}
	return partial, partial != ""
}

// regionDenies reports the deny-flood flag; an absent "*" allows, as the firmware's wildcard always exists and starts allowing.
func regionDenies(regions []config.RepeaterRegion, name string) bool {
	for _, rg := range regions {
		if rg.Name == name {
			return rg.DenyFlood
		}
	}
	return name != config.WildcardRegion
}

// setRegionDeny creates the entry if needed, so `allowf *` materialises the wildcard.
func setRegionDeny(c *Settings, name string, deny bool) {
	for i := range c.Regions {
		if c.Regions[i].Name == name {
			c.Regions[i].DenyFlood = deny
			return
		}
	}
	parent := config.WildcardRegion // firmware putRegion(name, 0): under the wildcard
	if name == config.WildcardRegion {
		parent = ""
	}
	c.Regions = append(c.Regions, config.RepeaterRegion{Name: name, Parent: parent, DenyFlood: deny})
}

// isValidRegionName is RegionMap::is_name_char per byte: alnum, "-", "$", "#" and anything at or above 'A'.
func isValidRegionName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isRegionNameChar(s[i]) {
			return false
		}
	}
	return true
}

func isRegionNameChar(c byte) bool {
	return c == '-' || c == '$' || c == '#' || (c >= '0' && c <= '9') || c >= 'A'
}

// regionParent is the parent a region was saved with, "" if it isn't listed.
func regionParent(regions []config.RepeaterRegion, name string) string {
	for _, rg := range regions {
		if rg.Name == name {
			return rg.Parent
		}
	}
	return ""
}

// putRegion is RegionMap::putRegion on a copy, refusing a move into the region's own subtree and a name not UTF-8 once cut to 30 bytes.
func putRegion(regions []config.RepeaterRegion, name, parent string) ([]config.RepeaterRegion, string, bool) {
	if !isValidRegionName(name) || name == config.WildcardRegion {
		return nil, "", false
	}
	if name = truncate(name, maxRegionNameLen); !utf8.ValidString(name) {
		return nil, "", false
	}
	if existing, ok := regionByName(regions, name); ok {
		for p := parent; p != config.WildcardRegion && p != ""; p = regionParent(regions, p) {
			if p == existing {
				return nil, "", false
			}
		}
		out := slices.Clone(regions)
		for i := range out {
			if out[i].Name == existing {
				out[i].Parent = parent
			}
		}
		return out, existing, true
	}
	named := 0
	for _, rg := range regions {
		if rg.Name != config.WildcardRegion {
			named++
		}
	}
	if named >= meshcore.MaxRegions {
		return nil, "", false
	}
	return append(slices.Clone(regions), config.RepeaterRegion{Name: name, Parent: parent, DenyFlood: true}), name, true
}

// cliRegionDef is `region def a b|jump c`: each name goes under the one before it (or the jump), flood allowed, and the reply is the tree.
func (s *Server) cliRegionDef(payload string) string {
	if strings.TrimSpace(payload) == "" {
		return "Err - empty def"
	}
	cfg := s.Settings()
	regions, errText := regionDef(cfg.Regions, payload)
	if regions == nil {
		return errText
	}
	reply := errText
	if reply == "" {
		reply = truncate(renderRegionTree(regions, cfg.HomeRegion), regionTreeMax)
	}
	// Like the firmware, the names before a failing one stay put.
	return s.apply(func(c *Settings) {
		if regions, _ := regionDef(c.Regions, payload); regions != nil {
			c.Regions = regions
		}
	}, reply)
}

// regionDef applies CommonCLI's processRegionDefSegment per token; nil regions means nothing changed.
func regionDef(regions []config.RepeaterRegion, payload string) ([]config.RepeaterRegion, string) {
	changed := false
	cursor := config.WildcardRegion
	for _, tok := range strings.Fields(payload) {
		name, jump, hasJump := tok, "", false
		if i := strings.IndexAny(tok, "|,"); i >= 0 {
			name, jump, hasJump = tok[:i], tok[i+1:], true
		}
		fail := func(msg string) ([]config.RepeaterRegion, string) {
			if !changed {
				return nil, msg
			}
			return regions, msg
		}
		if name == "" {
			return fail("Err - empty name")
		}
		if hasJump && jump == "" {
			return fail("Err - empty jump")
		}
		out, stored, ok := putRegion(regions, name, cursor)
		if !ok {
			return fail("Err - put failed: " + name)
		}
		for i := range out {
			if out[i].Name == stored {
				out[i].DenyFlood = false
			}
		}
		regions, changed = out, true
		cursor = stored
		if hasJump {
			j, ok := regionByPrefix(regions, jump)
			if !ok {
				return fail("Err - unknown jump: " + jump)
			}
			cursor = j
		}
	}
	return regions, ""
}

// regionLoad is MyMesh's temp_map and load_stack: the tree being read in, and the last region seen at each indent.
type regionLoad struct {
	regions []config.RepeaterRegion
	stack   [8]string
}

// regionLoadLine takes the lines after `region load`: indent picks the parent, a trailing F allows flood for a new region, a blank line swaps the tree in.
// Unlike the firmware, the swap keeps "*"'s flood setting and the home region, which its temp map would reset.
func (s *Server) regionLoadLine(line string) (string, bool) {
	current := s.Settings().Regions
	s.mu.Lock()
	defer s.mu.Unlock()
	ld := s.regionLoad
	if ld == nil {
		return "", false
	}
	if strings.TrimSpace(line) == "" {
		s.regionLoad = nil
		loaded := ld.regions
		reply := fmt.Sprintf("OK - loaded %d regions", len(loaded))
		return s.apply(func(c *Settings) {
			var regions []config.RepeaterRegion
			for _, rg := range c.Regions {
				if rg.Name == config.WildcardRegion {
					regions = append(regions, rg)
				}
			}
			c.Regions = append(regions, loaded...)
			if _, ok := regionByName(c.Regions, c.HomeRegion); !ok {
				c.HomeRegion = ""
			}
			if !slices.ContainsFunc(c.Regions, func(rg config.RepeaterRegion) bool { return c.FloodScope.NamesRegion(rg.Name) }) {
				c.FloodScope = config.ScopeEverywhere
			}
		}, reply), true
	}

	name := strings.TrimLeft(line, " ")
	indent := len(line) - len(name)
	end := 0
	for end < len(name) && isRegionNameChar(name[end]) {
		end++
	}
	rest := ""
	if end < len(name) {
		rest = name[end+1:]
	}
	name = name[:end]
	if indent > 0 && indent < len(ld.stack) && name != "" && ld.stack[indent-1] != "" {
		if out, stored, ok := putRegion(ld.regions, name, ld.stack[indent-1]); ok {
			deny := !strings.Contains(rest, "F")
			if old, ok := regionByName(current, name); ok {
				deny = regionDenies(current, old) // carries over the current flags
			}
			for i := range out {
				if out[i].Name == stored {
					out[i].DenyFlood = deny
				}
			}
			ld.regions = out
			ld.stack[indent] = stored
		}
	}
	return "", true
}

// FloodRegionNames is what RegionMap::exportNamesTo(mask=DENY_FLOOD) lists: the names whose DenyFlood is denied, "*" first.
func FloodRegionNames(regions []config.RepeaterRegion, denied bool) []string {
	var names []string
	if regionDenies(regions, config.WildcardRegion) == denied {
		names = append(names, config.WildcardRegion)
	}
	for _, rg := range regions {
		if rg.Name != config.WildcardRegion && rg.DenyFlood == denied {
			names = append(names, rg.Name)
		}
	}
	return names
}

// regionList is the `region list` reply: exportNamesTo into the CLI's 160 bytes, leading "#" stripped and a name that does not fit skipped.
func regionList(regions []config.RepeaterRegion, denied bool) string {
	var b []byte
	for _, name := range FloodRegionNames(regions, denied) {
		name = strings.TrimPrefix(name, "#")
		if len(b)+len(name)+2 < regionListMax {
			b = append(append(b, name...), ',')
		}
	}
	return strings.TrimSuffix(string(b), ",")
}

// regionTree renders the firmware exportTo shape: wildcard first, children indented one space, "^" for home and " F" for flood-allowed.
func (s *Server) regionTree() string {
	cfg := s.Settings()
	return truncate(renderRegionTree(cfg.Regions, cfg.HomeRegion), regionTreeMax)
}

func renderRegionTree(regions []config.RepeaterRegion, home string) string {
	if home == "" {
		home = config.WildcardRegion
	}
	line := func(name string, deny bool, indent string) string {
		s := indent + strings.TrimPrefix(name, "#")
		if name == home {
			s += "^"
		}
		if !deny {
			s += " F"
		}
		return s + "\n"
	}

	var b strings.Builder
	var walk func(name, indent string)
	walk = func(name, indent string) {
		b.WriteString(line(name, regionDenies(regions, name), indent))
		for _, rg := range regions {
			if rg.Parent == name && rg.Name != config.WildcardRegion {
				walk(rg.Name, indent+" ")
			}
		}
	}
	walk(config.WildcardRegion, "")
	return b.String()
}
