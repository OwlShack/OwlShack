package config

import (
	"fmt"
	"slices"
	"strings"

	meshcore "github.com/OwlShack/meshcore-go"
)

// normaliseRegions fills the parents a file may leave out and makes a parent or home named with or without the "#" the listed region, as the firmware finds it.
func normaliseRegions(regions []RepeaterRegion, home *string) {
	for i := range regions {
		if regions[i].Parent == "" && regions[i].Name != WildcardRegion {
			regions[i].Parent = WildcardRegion // saved before parents were kept
		}
	}
	for _, rg := range regions {
		if *home != "" && SameRegionName(rg.Name, *home) {
			*home = rg.Name
		}
		for i := range regions {
			if regions[i].Parent != WildcardRegion && regions[i].Parent != "" && SameRegionName(rg.Name, regions[i].Parent) {
				regions[i].Parent = rg.Name
			}
		}
	}
}

// validateServerRegions checks a repeater's or room's region tree, and that its home region and flood scope are in it; who starts each error.
func validateServerRegions(who string, regions []RepeaterRegion, home string, scope FloodScope) error {
	if err := scope.Validate(false); err != nil {
		return fmt.Errorf("%s floodScope: %w", who, err)
	}
	// Firmware default_scope is one of its own regions.
	if _, ok := scope.RegionName(); ok && !slices.ContainsFunc(regions, func(rg RepeaterRegion) bool { return scope.NamesRegion(rg.Name) }) {
		return fmt.Errorf("%s: floodScope %q is not one of its regions", who, scope)
	}
	if home != "" && !slices.ContainsFunc(regions, func(rg RepeaterRegion) bool { return rg.Name == home }) {
		return fmt.Errorf("%s: homeRegion %q is not a configured region", who, home)
	}
	if n := len(regions) - countWildcard(regions); n > meshcore.MaxRegions {
		return fmt.Errorf("%s: at most %d regions besides \"*\"", who, meshcore.MaxRegions)
	}
	seen := make(map[string]bool, len(regions))
	for i, rg := range regions {
		if err := validateRegionName(rg.Name); err != nil {
			return fmt.Errorf("%s region[%d]: %w", who, i, err)
		}
		key := strings.TrimPrefix(rg.Name, "#") // the firmware's findByName ignores the "#"
		if seen[key] {
			return fmt.Errorf("%s: duplicate region %q", who, rg.Name)
		}
		seen[key] = true
	}
	if err := validateRegionParents(regions); err != nil {
		return fmt.Errorf("%s: %w", who, err)
	}
	return nil
}

// validateAdvertIntervals holds the zero-hop and flood periods, in seconds, to the firmware's ranges; who starts each error.
func validateAdvertIntervals(who string, zeroHop, flood *int) error {
	if v := zeroHop; v != nil && *v != 0 && (*v < MinAdvertIntervalSecs || *v > MaxAdvertIntervalSecs) {
		return fmt.Errorf("%s: advertInterval must be 0 (off) or %d-%d seconds (%d-%d minutes)",
			who, MinAdvertIntervalSecs, MaxAdvertIntervalSecs, MinAdvertIntervalSecs/60, MaxAdvertIntervalSecs/60)
	}
	if v := flood; v != nil && *v != 0 && (*v < MinFloodAdvertIntervalSecs || *v > MaxFloodAdvertIntervalSecs) {
		return fmt.Errorf("%s: floodAdvertInterval must be 0 (off) or %d-%d seconds (%d-%d hours)",
			who, MinFloodAdvertIntervalSecs, MaxFloodAdvertIntervalSecs, MinFloodAdvertIntervalSecs/3600, MaxFloodAdvertIntervalSecs/3600)
	}
	return nil
}
