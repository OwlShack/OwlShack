package server

import (
	"context"
	"time"

	"github.com/OwlShack/OwlShack/internal/node/advert"
)

// Firmware setup() holds the boot advert ~16s to let the radio settle.
const bootAdvertDelay = 16 * time.Second

// advertLoop runs the firmware's two schedules, zero-hop and flood; either interval of 0 disables that one.
func (s *Server) advertLoop(ctx context.Context) {
	set := s.Settings()
	localSecs, floodSecs := *set.AdvertInterval, *set.FloodAdvertInterval

	boot := time.NewTimer(bootAdvertDelay)
	defer boot.Stop()

	// A nil channel blocks forever in select, disabling a schedule whose interval is 0.
	var localC, floodC <-chan time.Time
	if localSecs > 0 {
		t := time.NewTicker(time.Duration(localSecs) * time.Second)
		defer t.Stop()
		localC = t.C
	}
	if floodSecs > 0 {
		t := time.NewTicker(time.Duration(floodSecs) * time.Second)
		defer t.Stop()
		floodC = t.C
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-boot.C:
			if err := s.SendAdvert(false); err != nil { // zero-hop, matching firmware boot
				s.log.Error("initial advert error", "error", err)
			}
		case <-localC:
			if err := s.SendAdvert(false); err != nil {
				s.log.Error("zero-hop advert error", "error", err)
			}
		case <-floodC:
			if err := s.SendAdvert(true); err != nil {
				s.log.Error("flood advert error", "error", err)
			}
		}
	}
}

// SendAdvert broadcasts a signed self-advert, a flood scoped through the default region when one is set; flood=false reaches direct neighbours only.
func (s *Server) SendAdvert(flood bool) error {
	set := s.Settings()
	err := advert.SendSelf(s.node, s.log, s.opts.AdvertType, set.Name, set.Latitude, set.Longitude, flood, *set.PathHashSize, s.defaultScope())
	if err == nil {
		s.CountTx(flood)
	}
	return err
}
