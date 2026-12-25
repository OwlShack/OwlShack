package repeater

import (
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/node/server"
)

// Firmware's `dp - reply < 134` loop bound: keep appending while the reply is shorter than this.
const neighborsTextMax = 134

// cli answers the commands only a repeater has.
func (r *Repeater) cli(cmd string) (string, bool) {
	switch {
	case cmd == "discover.neighbors":
		if err := r.sendDiscover(); err != nil {
			return "ERR: " + err.Error(), true
		}
		return "OK - Discover sent", true
	case strings.HasPrefix(cmd, "discover.neighbors "):
		return "Err - discover.neighbors has no options", true
	case cmd == "neighbors":
		return r.neighborsList(), true
	// The command arrives trimmed, which eats the trailing space the firmware treats as
	// significant (memcmp of "neighbor.remove " is 16 chars), so the no-argument form has to be
	// matched separately or the app's "Remove all Neighbours" reads as an unknown command.
	case cmd == "neighbor.remove", strings.HasPrefix(cmd, "neighbor.remove "):
		return r.cliNeighborRemove(strings.TrimSpace(strings.TrimPrefix(cmd, "neighbor.remove"))), true
	case strings.HasPrefix(cmd, "get "):
		return r.cliGet(cmd[len("get "):])
	case strings.HasPrefix(cmd, "set "):
		key, val, ok := strings.Cut(cmd[len("set "):], " ")
		if !ok {
			return "", false
		}
		return r.cliSet(key, val)
	}
	return "", false
}

func (r *Repeater) cliGet(key string) (string, bool) {
	cfg := r.cfgSnapshot()
	switch key {
	case "repeat":
		if cfg.IsFwdDisabled() {
			return "> off", true
		}
		return "> on", true
	case "loop.detect":
		return "> " + cfg.LoopDetectOr(), true
	case "flood.max":
		return fmt.Sprintf("> %d", cfg.FloodMaxOr()), true
	case "flood.max.advert":
		return fmt.Sprintf("> %d", cfg.FloodMaxAdvertOr()), true
	case "flood.max.unscoped":
		return fmt.Sprintf("> %d", cfg.FloodMaxUnscopedOr()), true
	case "txdelay":
		v := cfg.TxDelayFactorOr()
		return "> " + server.FormatFloat(&v), true
	case "direct.txdelay":
		v := cfg.DirectTxDelayFactorOr()
		return "> " + server.FormatFloat(&v), true
	case "rxdelay":
		v := cfg.RxDelayBaseOr()
		return "> " + server.FormatFloat(&v), true
	}
	return "", false
}

// cliSet applies a relay setting; false leaves the key to the shared ones.
func (r *Repeater) cliSet(key, val string) (string, bool) {
	mutate, reply := setMutation(key, val)
	if mutate == nil {
		return reply, reply != ""
	}
	if r.reconfigure == nil {
		return server.NoConfigChanges, true
	}
	return r.AfterReply(func() error { return r.reconfigure(mutate) }, reply), true
}

// setMutation returns the config mutation plus success reply, or (nil, errorReply), mirroring the firmware CommonCLI set branch; an empty reply is not a relay setting.
func setMutation(key, val string) (func(*config.RepeaterConfig), string) {
	switch key {
	case "flood.max", "flood.max.advert", "flood.max.unscoped":
		n := int(uint8(server.Atoi(val))) // firmware: uint8_t m = atoi(...)
		if n > 64 {
			return nil, "Error, max 64"
		}
		switch key {
		case "flood.max":
			return func(c *config.RepeaterConfig) { c.FloodMax = &n }, "OK"
		case "flood.max.advert":
			return func(c *config.RepeaterConfig) { c.FloodMaxAdvert = &n }, "OK"
		default:
			return func(c *config.RepeaterConfig) { c.FloodMaxUnscoped = &n }, "OK"
		}
	case "loop.detect":
		var v string
		for _, level := range []string{"off", "minimal", "moderate", "strict"} { // firmware memcmp: prefix match
			if strings.HasPrefix(val, level) {
				v = level
				break
			}
		}
		if v == "" {
			return nil, "Error, must be: off, minimal, moderate, or strict"
		}
		return func(c *config.RepeaterConfig) { c.LoopDetect = &v }, "OK"
	case "repeat":
		disable := strings.HasPrefix(val, "off") // firmware: anything else is ON
		msg := "OK - repeat is now ON"
		if disable {
			msg = "OK - repeat is now OFF"
		}
		return func(c *config.RepeaterConfig) { c.DisableFwd = &disable }, msg
	case "txdelay", "direct.txdelay":
		f := server.Atof(val)
		if !(f >= 0 && f <= config.MaxTxDelayFactor) { // NaN-rejecting, like the firmware gate
			return nil, "Error, must be 0-2"
		}
		if key == "txdelay" {
			return func(c *config.RepeaterConfig) { c.TxDelayFactor = &f }, "OK"
		}
		return func(c *config.RepeaterConfig) { c.DirectTxDelayFactor = &f }, "OK"
	case "rxdelay":
		f := server.Atof(val)
		if !(f >= 0 && f <= config.MaxRxDelayBase) {
			return nil, "Error, must be 0-20"
		}
		return func(c *config.RepeaterConfig) { c.RxDelayBase = &f }, "OK"
	}
	return nil, ""
}

// cliNeighborRemove matches on the bytes supplied; the firmware accepts a prefix.
// An empty pubkey is a zero-length prefix that matches every entry, which is how the app sends
// "Remove all Neighbours": the firmware's fromHex(dest, 0, "") succeeds and its memcmp of 0 bytes
// is always equal (CommonCLI.cpp:230-239, examples/simple_repeater/MyMesh.cpp:1134-1142). Rejecting it broke that button.
func (r *Repeater) cliNeighborRemove(pubHex string) string {
	pub, err := hex.DecodeString(strings.ToLower(pubHex))
	if err != nil || len(pub) > 32 {
		return "ERR: bad pubkey"
	}
	r.removeNeighbor(pub)
	return "OK"
}

// clearRelayStats resets the counters only a repeater has.
func (r *Repeater) clearRelayStats() {
	r.fwdCount.Store(0)
	r.backupRelays.Store(0)
}

// neighborsList renders "hexprefix:secsAgo:snrX4" per line, newest first, or "-none-".
func (r *Repeater) neighborsList() string {
	list := r.snapshotNeighbors()
	if len(list) == 0 {
		return "-none-"
	}
	now := time.Now()
	var b strings.Builder
	for _, n := range list {
		if b.Len() >= neighborsTextMax {
			break
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s:%d:%d", hex.EncodeToString(n.pubkey[:4]), int64(now.Sub(n.heard).Seconds()), meshcore.SNRToWire(float32(n.snr)))
	}
	return b.String()
}
