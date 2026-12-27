package repeater

import (
	"encoding/binary"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/node/server"
	"github.com/OwlShack/OwlShack/internal/sensor"
	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/node"
)

// Advert intervals must report their effective values, not 0.
func TestCLIAdvertIntervalDefaults(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{}) // nil intervals → defaults
	if got := r.RunCLI("get advert.interval"); got != "> 0" {
		t.Errorf("default advert.interval = %q, want %q", got, "> 0")
	}
	if got := r.RunCLI("get flood.advert.interval"); got != "> 47" {
		t.Errorf("default flood.advert.interval = %q, want %q (firmware 47h)", got, "> 47")
	}
	m, h := 20*60, 4*3600
	r.cfg.AdvertInterval, r.cfg.FloodAdvertInterval = &m, &h
	if got := r.RunCLI("get advert.interval"); got != "> 20" {
		t.Errorf("advert.interval = %q, want %q", got, "> 20")
	}
	if got := r.RunCLI("get flood.advert.interval"); got != "> 4" {
		t.Errorf("flood.advert.interval = %q, want %q", got, "> 4")
	}
}

// Pins `set` validation, units and error strings against the firmware.
func TestSetMutation(t *testing.T) {
	cases := []struct {
		key, val, reply string
		wantMutate      bool
	}{
		{"flood.max", "40", "OK", true},
		{"flood.max", "100", "Error, max 64", false},
		{"flood.max.unscoped", "0", "OK", true},
		{"flood.max.unscoped", "100", "Error, max 64", false},
		{"advert.interval", "120", "OK", true},
		{"advert.interval", "30", "Error: interval range is 60-240 minutes", false},
		{"flood.advert.interval", "47", "OK", true},
		{"flood.advert.interval", "200", "Error: interval range is 3-168 hours", false},
		{"loop.detect", "strict", "OK", true},
		{"loop.detect", "bogus", "Error, must be: off, minimal, moderate, or strict", false},
		{"repeat", "off", "OK - repeat is now OFF", true},
		{"repeat", "on", "OK - repeat is now ON", true},
		{"name", "good", "OK", true},
		{"name", "bad,name", "Error, bad chars", false},
		// Firmware CommonCLI checks `mode < 3`, so 0-2 (= 1-3 byte hashes).
		{"path.hash.mode", "2", "OK", true},
		{"path.hash.mode", "3", "Error, must be 0,1, or 2", false},
		{"af", "1.5", "ERR: not supported on this node", false}, // firmware key we don't model
		{"txdelay", "1.5", "OK", true},
		{"txdelay", "2.5", "Error, must be 0-2", false},
		{"direct.txdelay", "0", "OK", true},
		{"rxdelay", "10", "OK", true},
		{"rxdelay", "21", "Error, must be 0-20", false},
		{"multi.acks", "1", "OK", true},
		{"nonsense", "x", "unknown config: nonsense x", false},
		// C atoi/atof leniency + uint8 truncation, as the firmware parses them.
		{"flood.max", "-1", "Error, max 64", false}, // (uint8_t)-1 = 255
		{"flood.max", "abc", "OK", true},            // atoi → 0
		{"flood.max", "300", "OK", true},            // (uint8_t)300 = 44
		{"path.hash.mode", "256", "OK", true},       // (uint8_t)256 = 0
		{"path.hash.mode", "-1", "Error, must be 0,1, or 2", false},
		{"advert.interval", "abc", "OK", true},           // _atoi → 0 = off
		{"lat", "abc", "OK", true},                       // atof → 0.0
		{"loop.detect", "offline", "OK", true},           // memcmp prefix match
		{"repeat", "foo", "OK - repeat is now ON", true}, // anything but "off" is on
	}
	synctest.Test(t, func(t *testing.T) {
		for _, c := range cases {
			mutated := 0
			r := newRepeater(config.RepeaterConfig{}, slog.New(slog.DiscardHandler), nil, nil, nil, Hooks{
				Reconfigure: func(m func(*config.RepeaterConfig)) error { mutated++; return nil },
			})
			if reply := r.RunCLI("set " + c.key + " " + c.val); reply != c.reply {
				t.Errorf("set %s %s: reply=%q want %q", c.key, c.val, reply, c.reply)
			}
			time.Sleep(2 * time.Second) // past the reply
			synctest.Wait()
			if (mutated == 1) != c.wantMutate || mutated > 1 {
				t.Errorf("set %s %s: mutated %d times, want change %v", c.key, c.val, mutated, c.wantMutate)
			}
		}
		// advert.interval is minutes on the wire, seconds in config.
		r := testRepeater(config.RepeaterConfig{})
		r.RunCLI("set advert.interval 120")
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := r.cfgSnapshot().AdvertInterval; got == nil || *got != 7200 {
			t.Errorf("advert.interval 120min → %v, want 7200s", got)
		}
	})
}

// `clear stats` reaches the repeater's own counters, not only the shared ones.
func TestClearStats(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{})
	r.fwdCount.Store(3)
	r.backupRelays.Store(2)
	if got := r.RunCLI("clear stats"); got != "(OK - stats reset)" {
		t.Errorf("reply = %q", got)
	}
	if r.fwdCount.Load() != 0 || r.backupRelays.Load() != 0 {
		t.Errorf("clear stats left forwarded %d, backup %d", r.fwdCount.Load(), r.backupRelays.Load())
	}
}

// Pins the neighbours layout the client decodes, and the telemetry order (voltage then temperature, temperature only when measurable).
func TestTelemetryBody(t *testing.T) {
	ds := server.DeviceStats{BatteryMV: 4168, HaveBattery: true}
	r := testRepeater(config.RepeaterConfig{}, board(func() server.DeviceStats { return ds }))

	body, ok := r.buildReqResponse(server.Request{Client: server.Client{Permissions: server.PermAdmin}, Body: []byte{meshcore.ReqTypeGetTelemetryData}, MaxBody: sensor.MaxReplyBody(nil)})
	if !ok {
		t.Fatal("telemetry request answered nothing")
	}
	readings, err := meshcore.LPPDecode(body)
	if err != nil {
		t.Fatalf("LPPDecode: %v", err)
	}
	if len(readings) != 1 {
		t.Fatalf("got %d readings without an MCU temp, want 1 (voltage only)", len(readings))
	}
	// LPP voltage resolution is 0.01 V and the encoder rounds, so 4168 mV encodes as 4.17.
	if readings[0].Channel != sensor.ChannelSelf || readings[0].Value != 4.17 {
		t.Errorf("voltage = ch%d %v, want ch%d 4.17", readings[0].Channel, readings[0].Value, sensor.ChannelSelf)
	}

	ds.MCUTempC, ds.HaveMCUTemp = 22.7, true
	body, _ = r.buildReqResponse(server.Request{Client: server.Client{Permissions: server.PermAdmin}, Body: []byte{meshcore.ReqTypeGetTelemetryData}, MaxBody: sensor.MaxReplyBody(nil)})
	readings, err = meshcore.LPPDecode(body)
	if err != nil {
		t.Fatalf("LPPDecode with temp: %v", err)
	}
	if len(readings) != 2 {
		t.Fatalf("got %d readings with an MCU temp, want 2", len(readings))
	}
	if readings[1].Channel != sensor.ChannelSelf || readings[1].Value != 22.7 {
		t.Errorf("temperature = ch%d %v, want ch%d 22.7", readings[1].Channel, readings[1].Value, sensor.ChannelSelf)
	}
}

func TestNeighboursBody(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{})
	var a, b [32]byte
	a[0], a[1] = 0xAA, 0x01
	b[0], b[1] = 0xBB, 0x02
	now := time.Now()
	r.neighbors.m[a] = &neighbor{pubkey: a, snr: 5.0, heard: now}
	r.neighbors.m[b] = &neighbor{pubkey: b, snr: -2.5, heard: now.Add(-30 * time.Second)}

	params := meshcore.NeighboursRequest{Count: 10, OrderBy: 2, PrefixLen: 6}
	body := r.neighboursBody(params)

	if total := binary.LittleEndian.Uint16(body[0:2]); total != 2 {
		t.Fatalf("total = %d, want 2", total)
	}
	results := int(binary.LittleEndian.Uint16(body[2:4]))
	if results != 2 {
		t.Fatalf("results = %d, want 2", results)
	}
	const entrySize = 6 + 4 + 1
	if len(body) != 4+results*entrySize {
		t.Fatalf("body len = %d, want %d", len(body), 4+results*entrySize)
	}
	// Newest first: entry 0 is neighbour a (heard now, snr 5.0 → +20 quarter-dB).
	if body[4] != 0xAA {
		t.Errorf("entry0 prefix[0] = %#x, want 0xAA", body[4])
	}
	if snr := int8(body[4+6+4]); snr != 20 {
		t.Errorf("entry0 snr = %d, want 20 (quarter-dB)", snr)
	}
}

// With no "*" entry the wildcard allows flood, as on firmware, so it is listed alone.
func TestAnonRegions_NoRegions(t *testing.T) {
	r, radio, client := anonRepeater(t)
	if got := anonReply(t, r, radio, client, meshcore.AnonReqTypeRegions, 0, nil); string(got) != "*" {
		t.Errorf("empty export = %q, want %q", got, "*")
	}
}

// Pins the order_by selector: 0/absent=newest, 1=oldest, 2=strongest, 3=weakest.
func TestNeighboursOrderBy(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{})
	var a, b, c [32]byte
	a[0], b[0], c[0] = 0x01, 0x02, 0x03
	now := time.Now()
	r.neighbors.m[a] = &neighbor{pubkey: a, snr: 5.0, heard: now.Add(-60 * time.Second)} // oldest, strongest
	r.neighbors.m[b] = &neighbor{pubkey: b, snr: -3.0, heard: now}                       // newest, weakest
	r.neighbors.m[c] = &neighbor{pubkey: c, snr: 0.0, heard: now.Add(-30 * time.Second)}

	firstPrefix := func(orderBy byte) byte {
		params := meshcore.NeighboursRequest{Count: 10, OrderBy: orderBy, PrefixLen: 6}
		return r.neighboursBody(params)[4]
	}
	if got := firstPrefix(0); got != 0x02 {
		t.Errorf("order_by 0 (newest): first=%#x, want b(0x02)", got)
	}
	if got := firstPrefix(1); got != 0x01 {
		t.Errorf("order_by 1 (oldest): first=%#x, want a(0x01)", got)
	}
	if got := firstPrefix(2); got != 0x01 {
		t.Errorf("order_by 2 (strongest): first=%#x, want a(0x01)", got)
	}
	if got := firstPrefix(3); got != 0x02 {
		t.Errorf("order_by 3 (weakest): first=%#x, want b(0x02)", got)
	}
}

// `neighbor.remove` matches on the bytes supplied, prefix included.
func TestNeighborRemove(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{})
	var a [32]byte
	a[0], a[1] = 0xAA, 0xBB
	r.neighbors.m[a] = &neighbor{pubkey: a}

	if got := r.RunCLI("neighbor.remove zz"); got != "ERR: bad pubkey" {
		t.Errorf("bad hex = %q", got)
	}
	if got := r.RunCLI("neighbor.remove aabb"); got != "OK" {
		t.Errorf("prefix remove = %q, want OK", got)
	}
	if len(r.neighbors.m) != 0 {
		t.Errorf("neighbour not removed: %+v", r.neighbors.m)
	}
	if got := r.RunCLI("neighbor.remove aabb"); got != "OK" {
		t.Errorf("removing a missing neighbour = %q, want OK (firmware always replies OK)", got)
	}
}

// Pins the bare `region` reply against the firmware's exportTo.
// "Remove all Neighbours" in the app sends an empty pubkey: a zero-length prefix matches every
// entry, matching fromHex(dest, 0, "") plus a 0-byte memcmp in the firmware.
func TestCLINeighborRemoveAll(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{})
	var a, b [32]byte
	a[0], b[0] = 0xaa, 0xcc
	r.neighbors.m[a] = &neighbor{pubkey: a}
	r.neighbors.m[b] = &neighbor{pubkey: b}

	if got := r.RunCLI("neighbor.remove "); got != "OK" {
		t.Fatalf("empty pubkey = %q, want OK (this is the app's Remove all Neighbours)", got)
	}
	if len(r.neighbors.m) != 0 {
		t.Errorf("%d neighbours left, want all cleared: %+v", len(r.neighbors.m), r.neighbors.m)
	}
}

// A reply carries at most what fits the firmware's 130-byte results_buffer, however many the client asks for.
func TestNeighboursBodyCap(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{})
	now := time.Now()
	for i := 0; i < 40; i++ {
		var k [32]byte
		k[0] = byte(i)
		r.neighbors.m[k] = &neighbor{pubkey: k, heard: now}
	}
	body := r.neighboursBody(meshcore.NeighboursRequest{Count: 255, PrefixLen: 6})
	if total := binary.LittleEndian.Uint16(body[0:2]); total != 40 {
		t.Errorf("total = %d, want 40", total)
	}
	results := int(binary.LittleEndian.Uint16(body[2:4]))
	if results != 130/11 {
		t.Errorf("results = %d, want %d", results, 130/11)
	}
	if len(body) != 4+results*11 {
		t.Errorf("body len = %d, want %d", len(body), 4+results*11)
	}
}

// Pins the rand[0, 5·airtime·factor] envelope and rxdelay being off at base 0.
func TestRelayDelay(t *testing.T) {
	for range 200 {
		if d := relayDelay(100, 0.5); d < 0 || d > 250*time.Millisecond {
			t.Fatalf("relayDelay = %v, want 0-250ms", d)
		}
	}
	if d := relayDelay(100, 0); d != 0 {
		t.Errorf("factor 0 delay = %v, want 0", d)
	}
	r := testRepeater(config.RepeaterConfig{})
	r.sf = 7
	if d := r.rxDelay(&meshcore.Packet{}, 40, 100); d != 0 {
		t.Errorf("rxdelay base 0 = %v, want 0", d)
	}
	base := 10.0
	r.cfg.RxDelayBase = &base
	weak := r.rxDelay(&meshcore.Packet{SNR: -7}, 40, 100)
	strong := r.rxDelay(&meshcore.Packet{SNR: 10}, 40, 100)
	// score 0.042 → (10^0.808-1)×100ms ≈ 543ms; score 1 → negative, which the library treats as "now".
	if weak < 500*time.Millisecond || weak > 600*time.Millisecond || strong > 0 {
		t.Errorf("rxdelay weak %v strong %v", weak, strong)
	}
}

// `get` must report back in the same firmware units `set` accepts; the stored value is seconds.
func TestAdvertIntervalRoundTrip(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{})

	await := func(read, want string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if r.RunCLI(read) == want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("%q never became %q; have %q", read, want, r.RunCLI(read))
	}

	if got := r.RunCLI("set advert.interval 60"); got != "OK" {
		t.Fatalf("set advert.interval 60 = %q", got)
	}
	await("get advert.interval", "> 60")
	if v := *r.cfgSnapshot().AdvertInterval; v != 3600 {
		t.Errorf("stored %d seconds, want 3600", v)
	}

	// Firmware keeps this in 2-minute units, so odd minutes round down.
	if got := r.RunCLI("set advert.interval 61"); got != "OK" {
		t.Fatalf("set advert.interval 61 = %q", got)
	}
	await("get advert.interval", "> 60")

	if got := r.RunCLI("set flood.advert.interval 12"); got != "OK" {
		t.Fatalf("set flood.advert.interval 12 = %q", got)
	}
	await("get flood.advert.interval", "> 12")

	// 1 minute is what a seconds-based UI produces, and the firmware range rejects it.
	if got := r.RunCLI("set advert.interval 1"); got != "Error: interval range is 60-240 minutes" {
		t.Errorf("set advert.interval 1 = %q, want the range error", got)
	}
}

// The text reply stays inside the firmware's 134-byte buffer however many neighbours are known.
func TestNeighborsListCap(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{})
	if got := r.RunCLI("neighbors"); got != "-none-" {
		t.Errorf("empty = %q, want -none-", got)
	}
	now := time.Now()
	for i := 0; i < 40; i++ {
		var k [32]byte
		k[0] = byte(i)
		r.neighbors.m[k] = &neighbor{pubkey: k, heard: now}
	}
	got := r.RunCLI("neighbors")
	lines := strings.Split(got, "\n")
	if len(lines) < 2 {
		t.Fatalf("expected several neighbours, got %q", got)
	}
	// Firmware appends while `dp - reply < 134`, so everything but the last entry fits under the bound.
	if before := len(strings.Join(lines[:len(lines)-1], "\n")); before >= neighborsTextMax {
		t.Errorf("appended an entry at %d bytes, past the %d bound", before, neighborsTextMax)
	}
	if len(got) < neighborsTextMax {
		t.Errorf("stopped at %d bytes with neighbours left over", len(got))
	}
}

// Pins the firmware's unknown-command reply strings and the parsing helpers behind `set`.
func TestCLIFirmwareReplies(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{Name: "rp"})
	for cmd, want := range map[string]string{
		"get nonsense":         "??: nonsense",
		"get af":               "ERR: not supported on this node",
		"get bridge.type":      "> none",
		"set name":             "unknown config: name",
		"discover.neighbors x": "Err - discover.neighbors has no options",
		"region bogus":         "Err - ??",
		"region list":          "Err - ??",
		"region list foo":      "Err - use 'allowed' or 'denied'",
		"region remove *":      "Err - not empty",
		"region put":           "Err - ??",
		"region put bad name":  "Err - unknown parent",
		"region put a,b":       "Err - unable to put",
		"region default":       " default scope is <null>",
		"setperm abc":          "Err - bad params",
		"setperm abc 3":        "Err - bad pubkey",
		"setperm zz 3":         "Err - bad pubkey",
		"setperm aabb 3":       "Err - invalid params",
		"setperm aabb 0":       "Err - invalid params",
		"neighbor.remove aab":  "ERR: bad pubkey",
	} {
		if got := r.RunCLI(cmd); got != want {
			t.Errorf("%q = %q, want %q", cmd, got, want)
		}
	}
	// `password` echoes the stored value, truncated to the firmware's 15 chars.
	if got := r.RunCLI("password 0123456789abcdefX"); got != "password now: 0123456789abcde" {
		t.Errorf("password = %q", got)
	}
}

// A guest is answered too, payload[0] is an INVERSE mask, and base goes out whatever it says (firmware handleRequest).
func TestTelemetryHonoursTheRequestersInverseMask(t *testing.T) {
	newRepeater := func() *Repeater {
		return testRepeater(config.RepeaterConfig{}, board(func() server.DeviceStats {
			return server.DeviceStats{BatteryMV: 4168, HaveBattery: true, MCUTempC: 21.5, HaveMCUTemp: true}
		}))
	}

	for _, tc := range []struct {
		name   string
		params []byte
		want   int // readings on the self channel
	}{
		{"no params means everything", nil, 2},
		{"zero mask means everything", []byte{0x00}, 2},
		{"excluding environment leaves base alone", []byte{meshcore.TelemPermEnvironment}, 2},
		{"excluding location leaves base alone", []byte{meshcore.TelemPermLocation}, 2},
		{"excluding base still sends it", []byte{meshcore.TelemPermBase}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, ok := newRepeater().buildReqResponse(server.Request{Client: server.Client{Permissions: server.PermGuest}, Body: append([]byte{meshcore.ReqTypeGetTelemetryData}, tc.params...), MaxBody: sensor.MaxReplyBody(nil)})
			if !ok {
				t.Fatal("telemetry request was not answered; the firmware answers a guest too")
			}
			readings, err := meshcore.LPPDecode(body)
			if err != nil {
				t.Fatalf("LPPDecode: %v", err)
			}
			if len(readings) != tc.want {
				t.Fatalf("got %d readings, want %d: %+v", len(readings), tc.want, readings)
			}
			for _, rd := range readings {
				if rd.Channel != sensor.ChannelSelf {
					t.Errorf("reading on channel %d, want %d", rd.Channel, sensor.ChannelSelf)
				}
			}
		})
	}
}

// A host with no battery still sends one at 0 V, as every firmware node does.
func TestTelemetryReportsZeroVoltsWhenTheHostHasNoBattery(t *testing.T) {
	ds := server.DeviceStats{MCUTempC: 35.2, HaveMCUTemp: true} // no battery, as on a Raspberry Pi
	r := testRepeater(config.RepeaterConfig{}, board(func() server.DeviceStats { return ds }))

	body, _ := r.buildReqResponse(server.Request{Client: server.Client{Permissions: server.PermAdmin}, Body: []byte{meshcore.ReqTypeGetTelemetryData}, MaxBody: sensor.MaxReplyBody(nil)})
	readings, err := meshcore.LPPDecode(body)
	if err != nil {
		t.Fatalf("LPPDecode: %v", err)
	}
	// LPPReading.Value is an any, so the 0 has to be written as a float or it never compares equal.
	if len(readings) != 2 || readings[0].Value != 0.0 || readings[1].Value != 35.2 {
		t.Fatalf("got %+v, want 0 V and the 35.2 C temperature", readings)
	}

	// A board that does report a battery still publishes it.
	ds.BatteryMV, ds.HaveBattery = 4168, true
	body, _ = r.buildReqResponse(server.Request{Client: server.Client{Permissions: server.PermAdmin}, Body: []byte{meshcore.ReqTypeGetTelemetryData}, MaxBody: sensor.MaxReplyBody(nil)})
	readings, _ = meshcore.LPPDecode(body)
	// LPP voltage has 0.01 V resolution and the encoder rounds, so 4168 mV comes back as 4.17.
	if len(readings) != 2 || readings[0].Value != 4.17 {
		t.Errorf("got %+v, want the battery plus the temperature", readings)
	}
}

// handleLoginReq: the read-only password is worth READ_ONLY, and a blank one is no password at all.
func TestAuthorise(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{AdminPassword: "adm", GuestPassword: "gst", ReadOnlyPassword: "look"})
	for password, want := range map[string]int{"adm": server.PermAdmin, "gst": server.PermGuest, "look": server.PermReadOnly} {
		if g, ok := r.authorise(password); !ok || g != (server.Grant{Permissions: want, Shared: want != server.PermAdmin}) {
			t.Errorf("%q: %+v %v, want %d", password, g, ok, want)
		}
	}
	if _, ok := r.authorise(""); ok {
		t.Error("a blank login got in with every password set")
	}
	blank := testRepeater(config.RepeaterConfig{AdminPassword: "adm"})
	if g, ok := blank.authorise(""); !ok || g.Permissions != server.PermGuest {
		t.Errorf("blank login with a blank guest password: %+v %v, want a guest", g, ok)
	}
	open := testRepeater(config.RepeaterConfig{})
	if g, ok := open.authorise(""); !ok || g.Permissions != server.PermGuest {
		t.Errorf("blank login with no passwords set: %+v %v, want a guest, never an admin", g, ok)
	}
}

// A full neighbour table drops the one heard longest ago, and hearing a known one again drops nobody.
func TestPutNeighbor_Evicts(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{})
	start := time.Now()
	key := func(i int) [32]byte { return [32]byte{byte(i), byte(i >> 8)} }
	for i := range maxNeighbors {
		r.putNeighbor(&neighbor{pubkey: key(i), heard: start.Add(time.Duration(i) * time.Second)})
	}
	r.putNeighbor(&neighbor{pubkey: key(0), heard: start.Add(time.Hour)})
	if len(r.neighbors.m) != maxNeighbors {
		t.Fatalf("%d neighbours, want %d", len(r.neighbors.m), maxNeighbors)
	}
	r.putNeighbor(&neighbor{pubkey: key(9999), heard: start.Add(2 * time.Hour)})
	if len(r.neighbors.m) != maxNeighbors || r.neighbors.m[key(1)] != nil || r.neighbors.m[key(0)] == nil || r.neighbors.m[key(9999)] == nil {
		t.Errorf("%d neighbours; want the oldest gone and the new one in", len(r.neighbors.m))
	}
}

// Adverts are the way in for forged neighbours, so the limit has to hold there.
func TestHandleAdvert_KeepsTheNeighbourLimit(t *testing.T) {
	r := testRepeater(config.RepeaterConfig{})
	r.SetNode(node.New(meshcore.NewLocalIdentityFromSeed([32]byte{1}), &recordingRadio{}))
	for i := range maxNeighbors + 5 {
		id := meshcore.NewLocalIdentityFromSeed([32]byte{byte(i), byte(i >> 8), 7})
		adv, err := meshcore.NewAdvert(id, meshcore.AdvertAppData{Type: "REPEATER"}, 1)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := adv.ToBytes()
		if err != nil {
			t.Fatal(err)
		}
		r.handleAdvert(&meshcore.Packet{Header: meshcore.MakeHeader(meshcore.RouteTypeDirect, meshcore.PayloadTypeAdvert, 0), Payload: payload})
	}
	if n := len(r.neighbors.m); n != maxNeighbors {
		t.Errorf("%d neighbours, want %d", n, maxNeighbors)
	}
}
