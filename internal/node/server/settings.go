package server

import "github.com/OwlShack/OwlShack/internal/config"

// Settings are the NodePrefs every server personality has; nil is the personality's default.
type Settings struct {
	Name          string
	Latitude      *float64
	Longitude     *float64
	OwnerInfo     string
	AdminPassword string
	GuestPassword string

	AdvertInterval      *int // seconds, 0 off
	FloodAdvertInterval *int // seconds, 0 off
	PathHashSize        *int // bytes
	MultiAcks           *int

	Regions    []config.RepeaterRegion
	HomeRegion string
	FloodScope config.FloodScope
}
