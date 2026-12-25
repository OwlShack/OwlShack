package server

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/OwlShack/OwlShack/internal/buildinfo"
	"github.com/OwlShack/OwlShack/internal/config"
)

const (
	// Firmware sendSelfAdvertisement(1500, ...): hold a CLI-triggered advert so the reply transmits first.
	cliAdvertDelay = 1500 * time.Millisecond

	// Firmware NodePrefs buffer sizes (StrHelper::strncpy truncates to size-1).
	maxNameLen      = 31
	maxPasswordLen  = 15
	maxOwnerInfoLen = 119
	maxReplyLen     = 160 // the reflected "XX|" prefix comes on top

	NotSupported        = "ERR: not supported on this node"
	radioReadOnlyOnMesh = "ERR: radio settings are read-only over the mesh"
	NoConfigChanges     = "ERR: config changes not available"
)

// RunCLI strips the optional "XX|" correlation prefix and reflects it back so async clients can match responses.
func (s *Server) RunCLI(command string) string {
	if reply, ok := s.regionLoadLine(command); ok {
		return reply
	}
	command = strings.TrimLeft(command, " ")
	prefix := ""
	if len(command) > 4 && command[2] == '|' {
		prefix = command[:3]
		command = command[3:]
	}
	return prefix + cutText(s.dispatchCLI(command), maxReplyLen)
}

// dispatchCLI returns the reply text; config-mutating commands validate inline and reply optimistically before the change runs.
func (s *Server) dispatchCLI(cmd string) string {
	if cmd == "set guest.password " { // the trailing space is the empty value that clears it
		return s.apply(func(c *Settings) { c.GuestPassword = "" }, "OK")
	}
	cmd = strings.TrimSpace(cmd)
	if s.opts.CLI != nil {
		if reply, ok := s.opts.CLI(cmd); ok {
			return reply
		}
	}
	switch {
	case cmd == "ver":
		return buildinfo.Version + " (Build: " + buildinfo.Date + ")"
	case cmd == "clock":
		return formatClock(time.Now())
	case strings.HasPrefix(cmd, "clock sync"):
		// Host time is authoritative, so there is nothing to set; reply in the firmware's shape anyway.
		return "OK - clock set: " + formatClock(time.Now())
	case cmd == "advert.zerohop":
		s.advertAfterReply(false)
		return "OK - zerohop advert sent"
	case cmd == "advert":
		s.advertAfterReply(true)
		return "OK - Advert sent"
	case cmd == "power":
		return s.cliPower()
	case cmd == "clear stats":
		s.ClearStats()
		return "(OK - stats reset)"
	case cmd == "log start":
		s.logging.Store(true)
		return "   logging on"
	case cmd == "log stop":
		s.logging.Store(false)
		return "   logging off"
	case cmd == "log erase":
		return "   log erased" // no packet-log file on this node; nothing to erase
	case strings.HasPrefix(cmd, "setperm "):
		return s.cliSetPerm(cmd[len("setperm "):])
	case strings.HasPrefix(cmd, "password "):
		return s.cliPassword(cmd[len("password "):])
	case cmd == "region" || strings.HasPrefix(cmd, "region "):
		return s.cliRegion(cmd)
	case strings.HasPrefix(cmd, "get "):
		return s.cliGet(cmd[len("get "):])
	case strings.HasPrefix(cmd, "set radio "), strings.HasPrefix(cmd, "set freq "), strings.HasPrefix(cmd, "set tx "):
		return radioReadOnlyOnMesh
	case strings.HasPrefix(cmd, "set "):
		return s.cliSet(cmd[len("set "):])
	case isUnsupportedCmd(cmd):
		return NotSupported
	default:
		return "Unknown command"
	}
}

// cliPower answers in CommonCLI's shape, with the base board's answers for what a host can't sense.
func (s *Server) cliPower() string {
	var mv uint16
	if ds := s.deviceStats(); ds.HaveBattery {
		mv = ds.BatteryMV
	}
	return fmt.Sprintf("batt:%d mV usb:n/a solar_chg:n/a ext:no charger:no", mv)
}

// isUnsupportedCmd reports firmware commands a Linux-hosted node can't do, answered with a clear error not "Unknown command".
func isUnsupportedCmd(cmd string) bool {
	for _, p := range []string{
		"poweroff", "shutdown", "reboot", "clkreboot", "board",
		"powersaving", "gps", "sensor", "start ota", "tempradio",
		"erase", "time", "log",
		"stats-core", "stats-packets", "stats-radio", // serial-only in firmware
	} {
		if cmd == p || strings.HasPrefix(cmd, p+" ") {
			return true
		}
	}
	return false
}

// Config keys we don't model: answered "not supported", since the unknown-key reply would misreport them as non-existent.
var unsupportedGetKeys = []string{
	"dutycycle", "af", "int.thresh", "cad", "agc.reset.interval",
	"allow.read.only", "prv.key", "acl", "advert.loc", "radio.rxgain", "radio.fem.rxgain", "radio.fem.txgain",
	"bridge.", "bootloader.ver", "adc.multiplier",
	"pwrmgt.", "extra.sf",
}

var unsupportedSetKeys = []string{
	"dutycycle", "af", "int.thresh", "cad", "agc.reset.interval",
	"allow.read.only", "prv.key", "advert.loc", "radio.rxgain", "radio.fem.rxgain", "radio.fem.txgain",
	"bridge.", "adc.multiplier", "extra.sf",
}

func isUnsupportedKey(keys []string, key string) bool {
	return slices.ContainsFunc(keys, func(k string) bool {
		return key == k || (strings.HasSuffix(k, ".") && strings.HasPrefix(key, k))
	})
}

// cliGet reads radio params from the shared Settings and everything else from the node's own config.
func (s *Server) cliGet(key string) string {
	set := s.Settings()
	switch key {
	case "name":
		return "> " + set.Name
	case "lat":
		return "> " + FormatFloat(set.Latitude)
	case "lon":
		return "> " + FormatFloat(set.Longitude)
	case "owner.info":
		return "> " + strings.ReplaceAll(set.OwnerInfo, "\n", "|")
	case "path.hash.mode": // firmware unit: bytes-1
		return fmt.Sprintf("> %d", *set.PathHashSize-1)
	case "guest.password":
		return "> " + set.GuestPassword
	case "ro.password":
		return "> " + set.ReadOnlyPassword
	case "multi.acks":
		return fmt.Sprintf("> %d", *set.MultiAcks)
	case "public.key":
		return "> " + hex.EncodeToString(s.node.Identity().PublicKeyBytes())
	case "role":
		return "> " + s.opts.Role
	case "bridge.type":
		return "> none"
	case "advert.interval": // minutes (firmware unit); config stores seconds
		return fmt.Sprintf("> %d", (*set.AdvertInterval+30)/60) // effective (incl. default), rounded
	case "flood.advert.interval": // hours (firmware unit)
		return fmt.Sprintf("> %d", (*set.FloodAdvertInterval+1800)/3600) // effective (incl. default), rounded
	case "radio", "tx", "freq":
		return s.cliGetRadio(key)
	default:
		if isUnsupportedKey(unsupportedGetKeys, key) {
			return NotSupported
		}
		return "??: " + key
	}
}

func (s *Server) cliGetRadio(key string) string {
	if s.opts.Store == nil {
		return "ERR: no radio settings"
	}
	rs, err := s.opts.Store.Settings.Get(context.Background())
	if err != nil {
		return "ERR: no radio settings"
	}
	switch key {
	case "freq":
		return "> " + FormatFloat(rs.Freq)
	case "tx":
		return fmt.Sprintf("> %d", intPtrOr(rs.TX, 0))
	default: // radio: freq,bw,sf,cr
		return fmt.Sprintf("> %s,%s,%d,%d", FormatFloat(rs.Freq), FormatFloat(rs.BW), intPtrOr(rs.SF, 0), intPtrOr(rs.CR, 0))
	}
}

// cliSetPerm handles `setperm <pubkey-hex> <perms-int8>`.
func (s *Server) cliSetPerm(args string) string {
	sp := strings.IndexByte(args, ' ')
	if sp < 0 {
		return "Err - bad params"
	}
	pubHex := args[:sp]
	if len(pubHex) > 64 || len(pubHex)%2 != 0 {
		return "Err - bad pubkey" // Utils::fromHex demands exactly hex_len/2 bytes
	}
	switch err := s.SetACL(pubHex, int(uint8(Atoi(args[sp+1:])))); {
	case err == nil:
		return "OK"
	case errors.Is(err, errBadPubKey):
		return "Err - bad pubkey"
	default:
		return "Err - invalid params"
	}
}

// advertAfterReply delays the advert so the CLI reply, queued at cliReplyDelay, transmits first.
func (s *Server) advertAfterReply(flood bool) {
	go func() {
		t := time.NewTimer(cliAdvertDelay)
		defer t.Stop()
		select {
		case <-s.Context().Done():
		case <-t.C:
			if err := s.SendAdvert(flood); err != nil {
				s.log.Error("cli advert failed", "error", err)
			}
		}
	}()
}

func (s *Server) cliSet(kv string) string {
	key, val, ok := strings.Cut(kv, " ")
	if !ok && key != "ro.password" { // bare, it clears
		return "unknown config: " + kv
	}
	mutate, reply := s.setMutation(key, val)
	if mutate == nil {
		return reply // validation error / unsupported key
	}
	return s.apply(mutate, reply)
}

// setMutation returns the settings change plus success reply, or (nil, errorReply), mirroring the firmware CommonCLI set branch.
func (s *Server) setMutation(key, val string) (func(*Settings), string) {
	switch key {
	case "name":
		if !isValidNodeName(val) {
			return nil, "Error, bad chars"
		}
		name := cutText(val, maxNameLen)
		return func(c *Settings) { c.Name = name }, "OK"
	case "lat", "lon":
		f := Atof(val)
		// Divergence: atof accepts "nan", which would make the stats un-marshalable.
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, "Error, invalid number"
		}
		if key == "lat" {
			return func(c *Settings) { c.Latitude = &f }, "OK"
		}
		return func(c *Settings) { c.Longitude = &f }, "OK"
	case "advert.interval": // minutes; 0 (off) or 60-240 (firmware range)
		m := int(Digits(val))
		if (m > 0 && m < config.MinAdvertIntervalSecs/60) || m > config.MaxAdvertIntervalSecs/60 {
			return nil, "Error: interval range is 60-240 minutes"
		}
		secs := (m / 2) * 2 * 60 // firmware stores this in 2-minute units
		return func(c *Settings) { c.AdvertInterval = &secs }, "OK"
	case "flood.advert.interval": // hours; 0 (off) or 3-168
		h := int(Digits(val))
		if (h > 0 && h < config.MinFloodAdvertIntervalSecs/3600) || h > config.MaxFloodAdvertIntervalSecs/3600 {
			return nil, "Error: interval range is 3-168 hours"
		}
		secs := h * 3600
		return func(c *Settings) { c.FloodAdvertInterval = &secs }, "OK"
	case "path.hash.mode":
		mode := uint8(Atoi(val))
		if mode >= 3 {
			return nil, "Error, must be 0,1, or 2"
		}
		size := int(mode) + 1
		return func(c *Settings) { c.PathHashSize = &size }, "OK"
	case "owner.info":
		info := cutText(strings.ReplaceAll(val, "|", "\n"), maxOwnerInfoLen) // firmware stores | as newline
		return func(c *Settings) { c.OwnerInfo = info }, "OK"
	case "guest.password":
		pass, set := truncate(val, maxPasswordLen), s.Settings()
		if pass != "" && (pass == set.AdminPassword || pass == set.ReadOnlyPassword) {
			return nil, "Error, must differ from admin and ro passwords"
		}
		return func(c *Settings) { c.GuestPassword = pass }, "OK"
	case "ro.password":
		pass, set := truncate(val, maxPasswordLen), s.Settings()
		if pass != "" && (pass == set.AdminPassword || pass == set.GuestPassword) {
			return nil, "Error, must differ from admin and guest passwords"
		}
		return func(c *Settings) { c.ReadOnlyPassword = pass }, "OK"
	case "multi.acks":
		n := int(uint8(Atoi(val))) // firmware: uint8_t, no range check on set
		return func(c *Settings) { c.MultiAcks = &n }, "OK"
	default:
		if isUnsupportedKey(unsupportedSetKeys, key) {
			return nil, NotSupported
		}
		return nil, "unknown config: " + key + " " + val
	}
}

// cliPassword echoes the stored, 15-char-truncated password, as the firmware reply does. A blank one, which the
// firmware allows, compares equal to the blank a login sends and would hand admin to every node in range.
func (s *Server) cliPassword(pass string) string {
	pass = truncate(pass, maxPasswordLen)
	if strings.TrimSpace(pass) == "" {
		return "Error, password cannot be blank"
	}
	if set := s.Settings(); pass == set.GuestPassword || pass == set.ReadOnlyPassword {
		return "Error, must differ from guest and ro passwords"
	}
	return s.apply(func(c *Settings) { c.AdminPassword = pass }, "password now: "+pass)
}

// apply schedules a settings change for after the reply is on air.
func (s *Server) apply(mutate func(*Settings), ok string) string {
	if s.opts.Reconfigure == nil {
		return NoConfigChanges
	}
	return s.AfterReply(func() error { return s.opts.Reconfigure(mutate) }, ok)
}

// AfterReply runs change once the CLI reply has transmitted, because applying it may restart this node, and returns ok.
func (s *Server) AfterReply(change func() error, ok string) string {
	go func() {
		t := time.NewTimer(cliReplyDelay + 400*time.Millisecond)
		defer t.Stop()
		select {
		case <-s.Context().Done():
			return
		case <-t.C:
		}
		if err := change(); err != nil {
			s.log.Error("cli reconfigure failed", "error", err)
		}
	}()
	return ok
}
