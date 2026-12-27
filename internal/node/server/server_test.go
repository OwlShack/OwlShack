package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/OwlShack/OwlShack/internal/config"
	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/node"
)

func TestCString(t *testing.T) {
	if got := cString([]byte{'h', 'i', 0, 0, 0}); got != "hi" {
		t.Errorf("cString padded = %q, want %q", got, "hi")
	}
	if got := cString([]byte("abc")); got != "abc" {
		t.Errorf("cString unterminated = %q, want %q", got, "abc")
	}
	if got := cString([]byte{0}); got != "" {
		t.Errorf("cString empty = %q, want %q", got, "")
	}
}

// TestCLIRadioReadOnly: radio settings can be fetched but never set over mesh.
func TestCLIRadioReadOnly(t *testing.T) {
	r := newTestServer(t, Settings{})
	for _, cmd := range []string{"set radio 915,250,11,1", "set freq 915", "set tx 20"} {
		if got := r.RunCLI(cmd); got != "ERR: radio settings are read-only over the mesh" {
			t.Errorf("%q = %q, want read-only error", cmd, got)
		}
	}
}

// TestUnsupportedCmd: N/A firmware commands return a clear error, not "unknown".
func TestUnsupportedCmd(t *testing.T) {
	r := newTestServer(t, Settings{})
	for _, cmd := range []string{"reboot", "gps on", "sensor list", "poweroff", "start ota", "get advert.loc", "set advert.loc share"} {
		if got := r.RunCLI(cmd); got != "ERR: not supported on this node" {
			t.Errorf("%q = %q, want not-supported error", cmd, got)
		}
	}
	if got := r.RunCLI("totallybogus"); got != "Unknown command" {
		t.Errorf("unknown = %q, want unknown-command error", got)
	}
}

// Region list filters by flood state, and removing a missing region must not touch config.
func TestRegionReads(t *testing.T) {
	r := newTestServer(t, Settings{Regions: []config.RepeaterRegion{
		{Name: "alpha"}, {Name: "bravo", DenyFlood: true},
	}})
	if got := r.RunCLI("region list allowed"); got != "*,alpha" { // no "*" entry ⇒ the wildcard allows, as on firmware
		t.Errorf("region list allowed = %q, want %q", got, "*,alpha")
	}
	if got := r.RunCLI("region list denied"); got != "bravo" {
		t.Errorf("region list denied = %q, want %q", got, "bravo")
	}
	if got := r.RunCLI("region remove ghost"); got != "Err - not found" {
		t.Errorf("region remove ghost = %q, want %q", got, "Err - not found")
	}
}

// Pins the "*" entry mapping to wildcard flags, and an absent "*" allowing unscoped flood as the firmware's wildcard does.
func TestRegionsFromConfig(t *testing.T) {
	cases := []struct {
		name      string
		regions   []config.RepeaterRegion
		wantNamed []string
		wantDeny  bool // wildcard denies unscoped flood
	}{
		{"empty ⇒ allow", nil, nil, false},
		{"* allow", []config.RepeaterRegion{{Name: "*"}}, nil, false},
		{"* deny", []config.RepeaterRegion{{Name: "*", DenyFlood: true}}, nil, true},
		{"named + *", []config.RepeaterRegion{{Name: "alpha"}, {Name: "*"}}, []string{"alpha"}, false},
		{"named only ⇒ allow unscoped", []config.RepeaterRegion{{Name: "alpha"}}, []string{"alpha"}, false},
		{"private region kept, keyless", []config.RepeaterRegion{{Name: "$p"}, {Name: "alpha"}}, []string{"$p", "alpha"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			named, flags := MeshRegions(c.regions)
			gotNames := make([]string, len(named))
			for i, r := range named {
				gotNames[i] = r.Name
				if r.Name == "*" {
					t.Errorf("wildcard leaked into named regions")
				}
			}
			if len(gotNames) != len(c.wantNamed) {
				t.Fatalf("named = %v, want %v", gotNames, c.wantNamed)
			}
			for i := range gotNames {
				if gotNames[i] != c.wantNamed[i] {
					t.Errorf("named[%d] = %q, want %q", i, gotNames[i], c.wantNamed[i])
				}
			}
			gotDeny := flags&meshcore.RegionDenyFlood != 0
			if gotDeny != c.wantDeny {
				t.Errorf("wildcard deny = %v, want %v", gotDeny, c.wantDeny)
			}
		})
	}
}

// Keys match the firmware's getTransportKeysFor: a bare name hashes as "#name" (MeshCore 7ae16421), so "nz" and "#nz" are one region.
func TestRegionKeyMatchesFirmware(t *testing.T) {
	want := sha256.Sum256([]byte("#nz"))
	for _, name := range []string{"nz", "#nz"} {
		named, _ := MeshRegions([]config.RepeaterRegion{{Name: name}})
		if len(named) != 1 || !bytes.Equal(named[0].Key[:], want[:meshcore.RegionKeySize]) {
			t.Errorf("region %q key = %x, want SHA256(\"#nz\")[:16] %x", name, named[0].Key, want[:meshcore.RegionKeySize])
		}
	}
}

// A "$" private region needs keys we cannot load, so it has none and never matches, as on firmware without them.
func TestPrivateRegionNeverMatches(t *testing.T) {
	named, _ := MeshRegions([]config.RepeaterRegion{{Name: "$p"}})
	if len(named) != 1 || !named[0].Key.IsZero() {
		t.Fatalf("$p = %+v, want one keyless region", named)
	}
}

// TestRateLimiter: max allows per window, denied until it slides.
func TestRateLimiter(t *testing.T) {
	l := NewRateLimiter(2, 30*time.Millisecond)
	if !l.Allow() || !l.Allow() {
		t.Fatal("first two allows should pass")
	}
	if l.Allow() {
		t.Fatal("third allow within window should be denied")
	}
	time.Sleep(35 * time.Millisecond)
	if !l.Allow() {
		t.Fatal("allow after window expiry should pass")
	}
}

// exportNamesTo skips a name that doesn't fit and carries on: `region list` gets 160 bytes.
func TestRegionNames_CappedAsFirmware(t *testing.T) {
	a, b, c, d, e := strings.Repeat("a", 30), strings.Repeat("b", 30), strings.Repeat("c", 30), strings.Repeat("d", 30), strings.Repeat("e", 30)
	r := newRegionServer(t, config.RepeaterRegion{Name: "*"})
	for _, n := range []string{a, b, c, d, "abcdefghijkl", e, "#nz", "denied"} {
		r.set.Regions = append(r.set.Regions, config.RepeaterRegion{Name: n, Parent: "*", DenyFlood: n == "denied"})
	}
	// After "*,", four 30-byte names and a 12-byte one, 139 bytes are written: e needs 171 < max, "nz" 143.
	if got, want := r.RunCLI("region list allowed"), "*,"+a+","+b+","+c+","+d+",abcdefghijkl,nz"; got != want {
		t.Errorf("list allowed = %q\nwant           %q", got, want)
	}
	if got := r.RunCLI("region list denied"); got != "denied" {
		t.Errorf("list denied = %q", got)
	}
}

// Pins `region default`; the config write lands after the reply-TX delay, so it polls.
func TestRegionDefaultCLI(t *testing.T) {
	r := newTestServer(t, Settings{Name: "rp"})

	await := func(region config.FloodScope, nRegions int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if cfg := r.Settings(); cfg.FloodScope == region && len(cfg.Regions) == nRegions {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		cfg := r.Settings()
		t.Fatalf("cfg never became {region=%q nRegions=%d}; have region=%q regions=%+v",
			region, nRegions, cfg.FloodScope, cfg.Regions)
	}

	if got := r.RunCLI("region default"); got != " default scope is <null>" {
		t.Fatalf("read empty = %q", got)
	}
	if got := r.RunCLI("region default alpha"); got != " default scope is now alpha" {
		t.Fatalf("set = %q", got)
	}
	await("region:alpha", 1)
	if rg := r.Settings().Regions[0]; rg.Name != "alpha" || rg.DenyFlood {
		t.Fatalf("auto-created region wrong: %+v", rg)
	}
	if got := r.RunCLI("region default"); got != " default scope is alpha" {
		t.Fatalf("read set = %q", got)
	}
	if got := r.RunCLI("region default <null>"); got != " default scope is now <null>" {
		t.Fatalf("clear = %q", got)
	}
	await(config.ScopeEverywhere, 1) // clearing keeps the region itself
}

// Pins the firmware asymmetry: a revoke accepts a pubkey prefix, a grant does not.
func TestSetACLPrefix(t *testing.T) {
	full := "aabbccddeeff00112233445566778899aabbccddeeff00112233445566778899"
	b, _ := hex.DecodeString(full)
	key := [32]byte(b)
	r := newTestServer(t, Settings{})
	r.putClient(Client{PubKey: key, Permissions: PermAdmin})

	if got, ok := r.aclMatchPrefix(key[:6]); !ok || got != key {
		t.Errorf("prefix match = %x,%v, want %s,true", got, ok, full)
	}
	if got, ok := r.aclMatchPrefix(key[:]); !ok || got != key {
		t.Errorf("exact match = %x,%v, want %s,true", got, ok, full)
	}
	if _, ok := r.aclMatchPrefix(bytes.Repeat([]byte{0xff}, 6)); ok {
		t.Error("unknown prefix matched")
	}

	if err := r.SetACL("aabbccddeeff", PermAdmin); err == nil {
		t.Error("granting a role by prefix should fail")
	}
	if err := r.SetACL("ffffffffffff", 0); err == nil {
		t.Error("revoking an unknown prefix should fail")
	}
	if err := r.SetACL("zz", 0); err == nil {
		t.Error("non-hex pubkey should fail")
	}
}

func TestRegionTree(t *testing.T) {
	r := newTestServer(t, Settings{
		HomeRegion: "alpha",
		Regions: []config.RepeaterRegion{
			{Name: "*"}, {Name: "alpha", Parent: "*"}, {Name: "bravo", Parent: "*", DenyFlood: true},
		},
	})
	want := "* F\n alpha^ F\n bravo\n"
	if got := r.RunCLI("region"); got != want {
		t.Errorf("region tree = %q, want %q", got, want)
	}

	r.set.Regions = []config.RepeaterRegion{{Name: "alpha", Parent: "*"}} // no "*" ⇒ the wildcard allows, printed "* F" as printChildRegions does
	if got := r.RunCLI("region"); got != "* F\n alpha^ F\n" {
		t.Errorf("region tree without wildcard = %q", got)
	}
}

func TestRegionGetHomeSaveLoad(t *testing.T) {
	r := newTestServer(t, Settings{Regions: []config.RepeaterRegion{
		{Name: "alpha", Parent: "*"}, {Name: "bravo", Parent: "*", DenyFlood: true},
	}})

	if got := r.RunCLI("region get alpha"); got != " alpha F" {
		t.Errorf("get alpha = %q", got)
	}
	if got := r.RunCLI("region get bravo"); got != " bravo " { // sprintf(" %s %s") leaves a trailing space
		t.Errorf("get bravo = %q", got)
	}
	if got := r.RunCLI("region get ghost"); got != "Err - unknown region" {
		t.Errorf("get ghost = %q", got)
	}
	if got := r.RunCLI("region save"); got != "OK" {
		t.Errorf("save = %q", got)
	}
	if got := r.RunCLI("region home"); got != " home is *" {
		t.Errorf("home read = %q", got)
	}
	if got := r.RunCLI("region home ghost"); got != "Err - unknown region" {
		t.Errorf("home ghost = %q", got)
	}
	if got := r.RunCLI("region home alpha"); got != " home is now alpha" {
		t.Errorf("home set = %q", got)
	}
	deadline := time.Now().Add(3 * time.Second)
	for r.Settings().HomeRegion != "alpha" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := r.RunCLI("region home"); got != " home is alpha" {
		t.Errorf("home read back = %q", got)
	}
}

// Removing the home or default region clears it, as the firmware's home_id and default_id then find nothing.
func TestRegionRemoveClearsHomeAndScope(t *testing.T) {
	r := newTestServer(t, Settings{
		FloodScope: "region:alpha", HomeRegion: "alpha",
		Regions: []config.RepeaterRegion{{Name: "alpha", Parent: "*"}},
	})

	if got := r.RunCLI("region remove alpha"); got != "OK" {
		t.Fatalf("remove = %q", got)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(r.Settings().Regions) != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if cfg := r.Settings(); cfg.FloodScope != config.ScopeEverywhere || cfg.HomeRegion != "" {
		t.Errorf("after remove: scope=%q home=%q, want everywhere and none", cfg.FloodScope, cfg.HomeRegion)
	}
}

// setperm stores the whole permission byte and revokes on any guest role (perms&3 == 0).
func TestSetPermByte(t *testing.T) {
	full := "aabbccddeeff00112233445566778899aabbccddeeff00112233445566778899"
	b, _ := hex.DecodeString(full)
	key := [32]byte(b)
	r := newTestServer(t, Settings{}) // no store: the ACL cache is memory-only
	r.putClient(Client{PubKey: key, Permissions: PermAdmin})
	if err := r.SetACL(full, 0xC3); err != nil {
		t.Fatalf("grant 0xC3: %v", err)
	}
	if got := r.acl.m[key].Permissions; got != 0xC3 {
		t.Errorf("stored perms = %#x, want 0xc3 (whole byte)", got)
	}
	if err := r.SetACL("aabbccddeeff", 4); err != nil { // 4&3 == 0 → revoke by prefix
		t.Fatalf("revoke with perms 4: %v", err)
	}
	if _, ok := r.acl.m[key]; ok {
		t.Error("client not revoked")
	}
}

// Pins findByNamePrefix: exact wins, else the last prefix match, and the wildcard is always known.
func TestRegionPrefixLookup(t *testing.T) {
	r := newTestServer(t, Settings{Regions: []config.RepeaterRegion{
		{Name: "alpha"}, {Name: "alphabet", DenyFlood: true}, {Name: "al"},
	}})
	for cmd, want := range map[string]string{
		"region get al":    " al F",
		"region get alp":   " alphabet ",
		"region get alpha": " alpha F",
		"region get *":     " * F", // no "*" entry: the wildcard allows, as on firmware
		"region get zz":    "Err - unknown region",
	} {
		if got := r.RunCLI(cmd); got != want {
			t.Errorf("%q = %q, want %q", cmd, got, want)
		}
	}
}

// A wrong "XX|" correlation-prefix offset breaks every CLI reply on the air.
func TestRunCLIPrefix(t *testing.T) {
	r := newTestServer(t, Settings{Name: "rp"})
	if got := r.RunCLI("A5|get name"); got != "A5|> rp" {
		t.Errorf("prefixed = %q, want %q", got, "A5|> rp")
	}
	if got := r.RunCLI("get name"); got != "> rp" {
		t.Errorf("unprefixed = %q, want %q", got, "> rp")
	}
	if got := r.RunCLI("  get name"); got != "> rp" { // leading spaces skipped
		t.Errorf("indented = %q, want %q", got, "> rp")
	}
	if got := r.RunCLI("bogus"); got != "Unknown command" {
		t.Errorf("unknown = %q, want %q", got, "Unknown command")
	}
}

// Pins the RepeaterStats field offsets for the counters.
func TestStatusBodyCounters(t *testing.T) {
	r := newTestServer(t, Settings{})
	r.sentFlood.Store(11)
	r.sentDirect.Store(22)
	r.routeStats = func() node.RouteStats {
		return node.RouteStats{FloodReceived: 33, DirectReceived: 44, DirectDuplicates: 55, FloodDuplicates: 66}
	}

	status := func() []byte {
		return meshcore.BuildRepeaterStats(meshcore.RepeaterStats{CommonStats: r.CommonStats()})
	}
	b := status()
	if len(b) != 56 {
		t.Fatalf("status body is %d bytes, want the firmware's 56 (MyMesh.h:44-60)", len(b))
	}
	for _, c := range []struct {
		name string
		off  int
		want uint32
	}{
		{"n_sent_flood", 24, 11},
		{"n_sent_direct", 28, 22},
		{"n_recv_flood", 32, 33},
		{"n_recv_direct", 36, 44},
		{"n_packets_sent", 12, 33}, // radio getPacketsSent: every TX, flood + direct
	} {
		if got := binary.LittleEndian.Uint32(b[c.off : c.off+4]); got != c.want {
			t.Errorf("%s = %d, want %d", c.name, got, c.want)
		}
	}
	if got := binary.LittleEndian.Uint16(b[44:46]); got != 55 {
		t.Errorf("n_direct_dups = %d, want 55", got)
	}
	if got := binary.LittleEndian.Uint16(b[46:48]); got != 66 {
		t.Errorf("n_flood_dups = %d, want 66", got)
	}

	r.ClearStats()
	b = status()
	for off := 24; off < 40; off += 4 {
		if got := binary.LittleEndian.Uint32(b[off : off+4]); got != 0 {
			t.Errorf("clearStats left offset %d = %d", off, got)
		}
	}
}

// Our own sends count alongside relays, as the firmware Dispatcher does.
func TestCountTx(t *testing.T) {
	r := newTestServer(t, Settings{})
	r.CountTx(true)
	r.CountTx(false)
	r.CountTx(false)
	if r.sentFlood.Load() != 1 || r.sentDirect.Load() != 2 {
		t.Errorf("flood = %d direct = %d, want 1/2", r.sentFlood.Load(), r.sentDirect.Load())
	}
}

// Pins the reply shapes clients parse against the firmware's own sprintf formats.
func TestCLIReplyFormats(t *testing.T) {
	lat, lon, freq := -41.28, 174.0, 915.0
	r := newTestServer(t, Settings{Latitude: &lat, Longitude: &lon})

	if got := formatClock(time.Date(2026, 9, 3, 7, 5, 30, 0, time.UTC)); got != "07:05 - 3/9/2026 UTC" {
		t.Errorf("formatClock = %q, want %q", got, "07:05 - 3/9/2026 UTC")
	}
	if got := r.RunCLI("clock"); !strings.HasSuffix(got, " UTC") {
		t.Errorf("clock = %q, want a DateTime string, not a unix timestamp", got)
	}
	if got := r.RunCLI("clock sync"); !strings.HasPrefix(got, "OK - clock set: ") {
		t.Errorf("clock sync = %q", got)
	}

	// A whole number still carries ".0", as StrHelper::ftoa does.
	if got := r.RunCLI("get lon"); got != "> 174.0" {
		t.Errorf("get lon = %q, want %q", got, "> 174.0")
	}
	if got := r.RunCLI("get lat"); got != "> -41.28" {
		t.Errorf("get lat = %q, want %q", got, "> -41.28")
	}
	r.set.Latitude = nil
	if got := r.RunCLI("get lat"); got != "> 0.0" {
		t.Errorf("unset lat = %q, want %q", got, "> 0.0")
	}
	if got := FormatFloat(&freq); got != "915.0" {
		t.Errorf("freq = %q, want %q", got, "915.0")
	}

	if got := r.RunCLI("ver"); !strings.Contains(got, "(Build: ") {
		t.Errorf("ver = %q, want the firmware's \"<ver> (Build: <date>)\" shape", got)
	}
}

// `power` answers in CommonCLI's layout (CommonCLI.cpp:287), with 0 mV when the board has no cell.
func TestCLIPower_FirmwareLayout(t *testing.T) {
	ds := DeviceStats{BatteryMV: 4168, HaveBattery: true}
	r := newTestServer(t, Settings{}, func(o *Options) { o.BoardStats = func() DeviceStats { return ds } })
	if got, want := r.dispatchCLI("power"), "batt:4168 mV usb:n/a solar_chg:n/a ext:no charger:no"; got != want {
		t.Errorf("power = %q, want %q", got, want)
	}
	ds = DeviceStats{}
	if got, want := r.dispatchCLI("power"), "batt:0 mV usb:n/a solar_chg:n/a ext:no charger:no"; got != want {
		t.Errorf("power without a cell = %q, want %q", got, want)
	}
	if got := r.dispatchCLI("powersaving"); got != NotSupported {
		t.Errorf("powersaving = %q, want %q", got, NotSupported)
	}
}

// Pins the C number parsing behind `set`.
func TestCNumbers(t *testing.T) {
	for s, want := range map[string]int{"12": 12, " -7x": -7, "+3": 3, "abc": 0, "": 0, "2.9": 2} {
		if got := Atoi(s); got != want {
			t.Errorf("atoi(%q) = %d, want %d", s, got, want)
		}
	}
	for s, want := range map[string]float64{"1.5": 1.5, "-41.28abc": -41.28, "abc": 0, "": 0, " 3": 3} {
		if got := Atof(s); got != want {
			t.Errorf("atof(%q) = %v, want %v", s, got, want)
		}
	}
	if got := Digits("-5"); got != 0 {
		t.Errorf("digits(-5) = %d, want 0 (no sign in _atoi)", got)
	}
}

// A `clear stats` landing while the counters are read must not take a count below zero, which wraps to a huge one.
func TestRouteCounters_ClearedMidRead(t *testing.T) {
	s := &Server{}
	s.routeStats = func() node.RouteStats {
		s.mu.Lock()
		s.statsBase = node.RouteStats{FloodReceived: 7}
		s.mu.Unlock()
		return node.RouteStats{FloodReceived: 5}
	}
	if got := s.routeCounters().FloodReceived; got != 5 {
		t.Errorf("FloodReceived = %d, want 5", got)
	}
}

// TestClearStats zeroes the counters.
func TestClearStats(t *testing.T) {
	r := newTestServer(t, Settings{})
	r.recvCount.Store(5)
	r.haveSignal.Store(true)
	r.ClearStats()
	if r.recvCount.Load() != 0 {
		t.Errorf("clearStats left a non-zero counter")
	}
	if !r.haveSignal.Load() {
		t.Errorf("clearStats cleared the last signal reading; the firmware's doesn't")
	}
}

// Firmware 1.19 holds the duplicate counters at 0xFFFF.
func TestCommonStats_DupsSaturate(t *testing.T) {
	r := newTestServer(t, Settings{})
	r.routeStats = func() node.RouteStats { return node.RouteStats{DirectDuplicates: 65535, FloodDuplicates: 65536 + 7} }
	if s := r.CommonStats(); s.DirectDups != 0xFFFF || s.FloodDups != 0xFFFF {
		t.Errorf("dups %d and %d, want both 65535", s.DirectDups, s.FloodDups)
	}
}

func TestSelfReadings_DropsNaN(t *testing.T) {
	r := newTestServer(t, Settings{}, func(o *Options) {
		o.BoardStats = func() DeviceStats { return DeviceStats{MCUTempC: math.NaN(), HaveMCUTemp: true} }
	})
	if got := r.selfReadings().TempC; got != nil {
		t.Errorf("temperature %v, want none", *got)
	}
}
