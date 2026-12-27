package config

import (
	"errors"
	"fmt"
	"strings"
)

// RoomConfig is a room server we run on the mesh (examples/simple_room_server); nil == default resolved by the *Or accessors.
type RoomConfig struct {
	// ID is the store's surrogate key, never serialized; 0 means not yet persisted.
	ID int64 `json:"-" yaml:"-" toml:"-"`

	Name string `json:"name" yaml:"name" toml:"name"`

	// PrivateKey is a hex ed25519 seed (64 hex chars); empty == generated when persisted.
	PrivateKey string `json:"privateKey,omitempty" yaml:"privateKey,omitempty" toml:"privateKey,omitempty"`

	// Advert data; the zero-hop and flood advert periods are SECONDS, nil == default, 0 == off.
	Latitude            *float64 `json:"latitude" yaml:"latitude" toml:"latitude"`
	Longitude           *float64 `json:"longitude" yaml:"longitude" toml:"longitude"`
	AdvertInterval      *int     `json:"advertInterval,omitempty" yaml:"advertInterval,omitempty" toml:"advertInterval,omitempty"`
	FloodAdvertInterval *int     `json:"floodAdvertInterval,omitempty" yaml:"floodAdvertInterval,omitempty" toml:"floodAdvertInterval,omitempty"`

	// Overrides Config.PathHashSize (BYTES); nil == inherit.
	PathHashSize *int   `json:"pathHashSize,omitempty" yaml:"pathHashSize,omitempty" toml:"pathHashSize,omitempty"`
	MultiAcks    *int   `json:"multiAcks,omitempty" yaml:"multiAcks,omitempty" toml:"multiAcks,omitempty"`
	OwnerInfo    string `json:"ownerInfo,omitempty" yaml:"ownerInfo,omitempty" toml:"ownerInfo,omitempty"`

	// AdminPassword is required.
	AdminPassword string `json:"adminPassword" yaml:"adminPassword" toml:"adminPassword"`
	// GuestPassword is the room password, for reading and posting; blank lets anyone post.
	GuestPassword string `json:"guestPassword" yaml:"guestPassword" toml:"guestPassword"`
	// AllowReadOnly lets any other password in to read.
	AllowReadOnly bool `json:"allowReadOnly" yaml:"allowReadOnly" toml:"allowReadOnly"`
	// KeepPosts is how many posts are kept, the oldest going first; nil == DefaultKeepPosts.
	KeepPosts *int `json:"keepPosts,omitempty" yaml:"keepPosts,omitempty" toml:"keepPosts,omitempty"`

	Regions    []RepeaterRegion `json:"regions,omitempty" yaml:"regions,omitempty" toml:"region,omitempty"`
	HomeRegion string           `json:"homeRegion,omitempty" yaml:"homeRegion,omitempty" toml:"homeRegion,omitempty"`
	// FloodScope is the region for its adverts, its pushes and the replies it cannot scope to the request.
	FloodScope FloodScope `json:"floodScope,omitempty" yaml:"floodScope,omitempty" toml:"floodScope,omitempty"`
}

// MinKeepPosts is what a member can be offered at once, so none of it is pruned before it is sent.
const (
	DefaultKeepPosts = 500
	MinKeepPosts     = 32
	MaxKeepPosts     = 10000
)

// The firmware's NodePrefs buffers, less the NUL.
const (
	MaxNodeNameLen  = 31
	MaxPasswordLen  = 15
	MaxOwnerInfoLen = 119
)

func (c *RoomConfig) AdvertIntervalOr() int {
	if c.AdvertInterval == nil {
		return 0 // zero-hop advert default: off
	}
	return *c.AdvertInterval
}

func (c *RoomConfig) FloodAdvertIntervalOr() int {
	if c.FloodAdvertInterval == nil {
		return DefaultFloodAdvertIntervalSecs
	}
	return *c.FloodAdvertInterval
}

// PathHashSizeOr resolves the effective path hash width in bytes (1 by default).
func (c *RoomConfig) PathHashSizeOr() int {
	if c.PathHashSize == nil {
		return DefaultPathHashSize
	}
	return *c.PathHashSize
}

func (c *RoomConfig) MultiAcksOr() int {
	if c.MultiAcks == nil {
		return 0
	}
	return *c.MultiAcks
}

func (c *RoomConfig) KeepPostsOr() int {
	if c.KeepPosts == nil {
		return DefaultKeepPosts
	}
	return *c.KeepPosts
}

func (c *RoomConfig) applyDefaults() {
	if c.FloodScope == "" {
		c.FloodScope = ScopeEverywhere
	}
	normaliseRegions(c.Regions, &c.HomeRegion)
}

// validateRooms checks each room, and that no other node here has its name or key; keys are compared by public key, as one has several spellings.
func (c *Config) validateRooms() error {
	if len(c.Rooms) == 0 {
		return nil
	}
	names := make(map[string]bool, len(c.Rooms))
	keys := make(map[string]string)
	for _, comp := range c.Companions {
		if pub, err := PubKeyHexFromSeed(comp.PrivateKey); err == nil && pub != "" {
			keys[pub] = fmt.Sprintf("companion %q", comp.Name)
		}
	}
	if r := c.Repeater; r != nil {
		if pub, err := PubKeyHexFromSeed(r.PrivateKey); err == nil && pub != "" {
			keys[pub] = fmt.Sprintf("repeater %q", r.Name)
		}
	}
	for i := range c.Rooms {
		r := &c.Rooms[i]
		who := fmt.Sprintf("room %q", r.Name)
		if err := r.validate(who); err != nil {
			return err
		}
		if names[r.Name] {
			return fmt.Errorf("duplicate room name %q", r.Name)
		}
		names[r.Name] = true
		pub, err := PubKeyHexFromSeed(r.PrivateKey)
		if err != nil {
			return fmt.Errorf("%s: %w", who, err)
		}
		if other, dup := keys[pub]; dup && pub != "" {
			return fmt.Errorf("%s and %s share the same privateKey", who, other)
		}
		keys[pub] = who
	}
	return nil
}

func (c *RoomConfig) validate(who string) error {
	if strings.TrimSpace(c.Name) == "" {
		return errors.New("room: name is required")
	}
	if len(c.Name) > MaxNodeNameLen {
		return fmt.Errorf("%s: name is %d bytes, over the %d a node name takes", who, len(c.Name), MaxNodeNameLen)
	}
	if (c.Latitude == nil) != (c.Longitude == nil) {
		return fmt.Errorf("%s: latitude and longitude go together", who)
	}
	if c.Latitude != nil && (!(*c.Latitude >= -90 && *c.Latitude <= 90) || !(*c.Longitude >= -180 && *c.Longitude <= 180)) {
		return fmt.Errorf("%s: latitude must be -90 to 90 and longitude -180 to 180", who)
	}
	if err := validateAdvertIntervals(who, c.AdvertInterval, c.FloodAdvertInterval); err != nil {
		return err
	}
	if v := c.PathHashSize; v != nil && (*v < MinPathHashSize || *v > MaxPathHashSize) {
		return fmt.Errorf("%s: pathHashSize must be %d-%d bytes", who, MinPathHashSize, MaxPathHashSize)
	}
	if v := c.MultiAcks; v != nil && (*v < 0 || *v > 255) {
		return fmt.Errorf("%s: multiAcks must be 0-255", who)
	}
	if len(c.OwnerInfo) > MaxOwnerInfoLen {
		return fmt.Errorf("%s: ownerInfo is %d bytes, at most %d fit", who, len(c.OwnerInfo), MaxOwnerInfoLen)
	}
	if strings.TrimSpace(c.AdminPassword) == "" {
		return fmt.Errorf("%s: admin password is required", who)
	}
	for _, p := range []struct{ name, value string }{{"admin password", c.AdminPassword}, {"room password", c.GuestPassword}} {
		if len(p.value) > MaxPasswordLen {
			return fmt.Errorf("%s: %s is %d bytes, and a login carries at most %d", who, p.name, len(p.value), MaxPasswordLen)
		}
	}
	if c.AdminPassword == c.GuestPassword {
		return fmt.Errorf("%s: admin password must differ from the room password", who)
	}
	if v := c.KeepPosts; v != nil && (*v < MinKeepPosts || *v > MaxKeepPosts) {
		return fmt.Errorf("%s: keepPosts must be %d-%d", who, MinKeepPosts, MaxKeepPosts)
	}
	return validateServerRegions(who, c.Regions, c.HomeRegion, c.FloodScope)
}
