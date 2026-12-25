package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func validRoom(name string, key byte) RoomConfig {
	return RoomConfig{Name: name, PrivateKey: strings.Repeat(string("0123456789abcdef"[key]), 64), AdminPassword: "boss", GuestPassword: "hello"}
}

func TestValidate_Rooms(t *testing.T) {
	t.Parallel()
	num := func(v int) *int { return &v }
	deg := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		name string
		edit func(c *Config, r *RoomConfig)
		want string // "" is valid
	}{
		{"as made", func(*Config, *RoomConfig) {}, ""},
		{"no name", func(_ *Config, r *RoomConfig) { r.Name = " " }, "name is required"},
		{"31-byte name", func(_ *Config, r *RoomConfig) { r.Name = strings.Repeat("n", 31) }, ""},
		{"32-byte name", func(_ *Config, r *RoomConfig) { r.Name = strings.Repeat("é", 16) }, "name is 32 bytes"},
		{"no admin password", func(_ *Config, r *RoomConfig) { r.AdminPassword = " " }, "admin password is required"},
		{"15-byte passwords", func(_ *Config, r *RoomConfig) {
			r.AdminPassword, r.GuestPassword = strings.Repeat("a", 15), strings.Repeat("b", 15)
		}, ""},
		{"16-byte admin password", func(_ *Config, r *RoomConfig) { r.AdminPassword = strings.Repeat("a", 16) }, "admin password is 16 bytes"},
		{"16-byte room password", func(_ *Config, r *RoomConfig) { r.GuestPassword = strings.Repeat("a", 16) }, "room password is 16 bytes"},
		{"the same password twice", func(_ *Config, r *RoomConfig) { r.GuestPassword = r.AdminPassword }, "must differ"},
		{"a room anyone may post in", func(_ *Config, r *RoomConfig) { r.GuestPassword = "" }, ""},
		{"fewest posts", func(_ *Config, r *RoomConfig) { r.KeepPosts = num(32) }, ""},
		{"too few posts", func(_ *Config, r *RoomConfig) { r.KeepPosts = num(31) }, "keepPosts must be 32-10000"},
		{"no posts", func(_ *Config, r *RoomConfig) { r.KeepPosts = num(0) }, "keepPosts must be 32-10000"},
		{"too many posts", func(_ *Config, r *RoomConfig) { r.KeepPosts = num(10001) }, "keepPosts must be 32-10000"},
		{"zero-hop advert too often", func(_ *Config, r *RoomConfig) { r.AdvertInterval = num(60) }, "advertInterval must be 0"},
		{"flood advert too often", func(_ *Config, r *RoomConfig) { r.FloodAdvertInterval = num(60) }, "floodAdvertInterval must be 0"},
		{"adverts off", func(_ *Config, r *RoomConfig) { r.AdvertInterval, r.FloodAdvertInterval = num(0), num(0) }, ""},
		{"path hash size", func(_ *Config, r *RoomConfig) { r.PathHashSize = num(4) }, "pathHashSize must be 1-3"},
		{"multi acks", func(_ *Config, r *RoomConfig) { r.MultiAcks = num(256) }, "multiAcks must be 0-255"},
		{"owner info", func(_ *Config, r *RoomConfig) { r.OwnerInfo = strings.Repeat("o", 120) }, "ownerInfo is 120 bytes"},
		{"half a position", func(_ *Config, r *RoomConfig) { r.Latitude = deg(1) }, "go together"},
		{"off the map", func(_ *Config, r *RoomConfig) { r.Latitude, r.Longitude = deg(91), deg(0) }, "latitude must be"},
		{"a scope it doesn't have", func(_ *Config, r *RoomConfig) { r.FloodScope = "region:nz" }, "not one of its regions"},
		{"its own scope", func(_ *Config, r *RoomConfig) {
			r.Regions, r.FloodScope, r.HomeRegion = []RepeaterRegion{{Name: "nz", Parent: "*"}}, "region:nz", "nz"
		}, ""},
		{"nothing to inherit", func(_ *Config, r *RoomConfig) { r.FloodScope = ScopeInherit }, "no level above"},
		{"a home it doesn't have", func(_ *Config, r *RoomConfig) { r.HomeRegion = "nz" }, "homeRegion"},
		{"a region twice", func(_ *Config, r *RoomConfig) {
			r.Regions = []RepeaterRegion{{Name: "nz", Parent: "*"}, {Name: "#nz", Parent: "*"}}
		}, "duplicate region"},
		{"a bad key", func(_ *Config, r *RoomConfig) { r.PrivateKey = "zz" }, "privateKey must be hex"},
		{"another room's name", func(c *Config, r *RoomConfig) { c.Rooms = append(c.Rooms, validRoom(r.Name, 5)) }, "duplicate room name"},
		{"another room's key", func(c *Config, _ *RoomConfig) { c.Rooms = append(c.Rooms, validRoom("other", 1)) }, "share the same privateKey"},
		{"a companion's key", func(c *Config, r *RoomConfig) {
			c.Companions = []CompanionConfig{{Name: "c", PrivateKey: r.PrivateKey}}
		}, `companion "c" share the same privateKey`},
		{"the repeater's key", func(c *Config, r *RoomConfig) { c.Repeater = &RepeaterConfig{Name: "rep", PrivateKey: r.PrivateKey} }, `repeater "rep" share the same privateKey`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := &Config{Rooms: []RoomConfig{validRoom("lounge", 1)}}
			tc.edit(c, &c.Rooms[0])
			err := c.Validate()
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Validate() = %v, want %q", err, tc.want)
			}
		})
	}
}

// One key has a seed and an expanded spelling, in either case.
func TestValidate_RoomKeyInAnotherSpelling(t *testing.T) {
	t.Parallel()
	room := validRoom("lounge", 10)
	c := &Config{Rooms: []RoomConfig{room}, Companions: []CompanionConfig{{Name: "c", PrivateKey: strings.ToUpper(room.PrivateKey)}}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "share the same privateKey") {
		t.Errorf("Validate() = %v, want the shared key refused", err)
	}
}

func TestRoomConfig_FileRoundTrip(t *testing.T) {
	t.Parallel()
	num := func(v int) *int { return &v }
	deg := func(v float64) *float64 { return &v }
	want := RoomConfig{
		Name: "lounge", PrivateKey: strings.Repeat("ab", 32), Latitude: deg(-41.3), Longitude: deg(174.8),
		AdvertInterval: num(3600), FloodAdvertInterval: num(10800), PathHashSize: num(2), MultiAcks: num(1), OwnerInfo: "me",
		AdminPassword: "boss", GuestPassword: "hello", AllowReadOnly: true, KeepPosts: num(64),
		Regions: []RepeaterRegion{{Name: "nz", Parent: "*", DenyFlood: true}}, HomeRegion: "nz", FloodScope: "region:nz",
	}
	for _, ext := range []string{".json", ".yaml", ".toml"} {
		t.Run(ext, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "config"+ext)
			data, err := Marshal(path, &Config{Rooms: []RoomConfig{want}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			got, _, err := LoadFromPath(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Rooms) != 1 || !reflect.DeepEqual(got.Rooms[0], want) {
				t.Errorf("got  %+v\nwant %+v", got.Rooms, want)
			}
		})
	}
}

func TestRoomConfig_FileDefaults(t *testing.T) {
	t.Parallel()
	c, err := UnmarshalConfigYaml([]byte(`
rooms:
  - name: lounge
    adminPassword: boss
    homeRegion: "#nz"
    regions: [{name: nz}, {name: akl, parent: "#nz"}]
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureNodeKeys(); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	r := c.Rooms[0]
	if len(r.PrivateKey) != 64 || r.FloodScope != ScopeEverywhere || r.HomeRegion != "nz" || r.Regions[0].Parent != "*" || r.Regions[1].Parent != "nz" {
		t.Errorf("defaults not filled: %+v", r)
	}
	if r.KeepPostsOr() != 500 || r.AdvertIntervalOr() != 0 || r.FloodAdvertIntervalOr() != 47*3600 || r.PathHashSizeOr() != 1 || r.MultiAcksOr() != 0 {
		t.Errorf("resolved defaults: keep %d, advert %d, flood %d, hash %d, acks %d", r.KeepPostsOr(), r.AdvertIntervalOr(), r.FloodAdvertIntervalOr(), r.PathHashSizeOr(), r.MultiAcksOr())
	}
	if labels := c.LabelRegions(); len(labels) != 2 || labels[0].Name != "nz" {
		t.Errorf("labels = %v, want the room's regions", labels)
	}
}
