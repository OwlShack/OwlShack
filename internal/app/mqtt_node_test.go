package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/OwlShack/OwlShack/internal/api"
	"github.com/OwlShack/OwlShack/internal/config"
)

// mqttBackend stores a valid config of one companion, a broker and optionally a repeater, returning the companion's id.
func mqttBackend(t *testing.T, withRepeater bool) (*backend, int64) {
	t.Helper()
	b := newHealthBackend(t)
	cfg := config.DefaultConfig()
	seed, err := config.GenerateSeedHex()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Companions = []config.CompanionConfig{{Name: "one", PrivateKey: seed}}
	one := "one"
	cfg.Mqtt = &config.MqttConfig{Node: &one, Brokers: []config.BrokerConfig{{Name: "local", Enabled: true, Host: "localhost", Port: 1883}}}
	if withRepeater {
		cfg.Repeater = &config.RepeaterConfig{Name: "rp", AdminPassword: "pw", Regions: []config.RepeaterRegion{{Name: "*"}}}
	}
	if err := saveConfig(t.Context(), b.db, &cfg); err != nil {
		t.Fatal(err)
	}
	comps, err := b.db.Companions.List(t.Context())
	if err != nil || len(comps) != 1 {
		t.Fatalf("companions = %v, %v", comps, err)
	}
	return b, comps[0].ID
}

func statusOf(err error) int {
	if verr := (*api.ValidationError)(nil); errors.As(err, &verr) {
		return http.StatusUnprocessableEntity
	}
	if serr := (*api.StatusError)(nil); errors.As(err, &serr) {
		return serr.Status
	}
	if err != nil {
		return http.StatusInternalServerError
	}
	return http.StatusOK
}

// The MQTT save names the kind of node explicitly, and only one that exists.
func TestSaveMqtt_FeedingNode(t *testing.T) {
	t.Parallel()
	on := true
	b, c1 := mqttBackend(t, false)
	missing := int64(9999)
	for _, tc := range []struct {
		name string
		in   api.MqttInput
		want int
	}{
		{"no kind", api.MqttInput{Enabled: &on, NodeCompanionID: &c1}, http.StatusUnprocessableEntity},
		{"unknown kind", api.MqttInput{Enabled: &on, NodeKind: "bridge"}, http.StatusUnprocessableEntity},
		{"repeater with none configured", api.MqttInput{Enabled: &on, NodeKind: "repeater"}, http.StatusUnprocessableEntity},
		{"companion that doesn't exist", api.MqttInput{Enabled: &on, NodeKind: "companion", NodeCompanionID: &missing}, http.StatusUnprocessableEntity},
		{"companion without naming one", api.MqttInput{Enabled: &on, NodeKind: "companion"}, http.StatusUnprocessableEntity},
		{"companion", api.MqttInput{Enabled: &on, NodeKind: "companion", NodeCompanionID: &c1}, http.StatusOK},
	} {
		if got := statusOf(b.SaveMqtt(t.Context(), tc.in)); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}

	rb, rc1 := mqttBackend(t, true)
	if got := statusOf(rb.SaveMqtt(t.Context(), api.MqttInput{Enabled: &on, NodeKind: "repeater", NodeCompanionID: &rc1})); got != http.StatusUnprocessableEntity {
		t.Errorf("repeater with a companion id too: %d, want 422", got)
	}
	if err := rb.SaveMqtt(t.Context(), api.MqttInput{Enabled: &on, NodeKind: "repeater"}); err != nil {
		t.Fatalf("repeater: %v", err)
	}
	cfg, err := loadConfigFromDB(t.Context(), rb.db)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Mqtt.FedByRepeater() || cfg.Mqtt.Node != nil {
		t.Errorf("loaded mqtt = kind %v node %v, want the repeater", cfg.Mqtt.NodeKind, cfg.Mqtt.Node)
	}
}

// The node feeding MQTT can't be deleted while MQTT is on, so the feed never changes identity unasked; with MQTT off the choice is cleared.
func TestDelete_NodeFeedingMqtt(t *testing.T) {
	t.Parallel()
	on, off := true, false

	b, c1 := mqttBackend(t, true)
	if err := b.SaveMqtt(t.Context(), api.MqttInput{Enabled: &on, NodeKind: "companion", NodeCompanionID: &c1}); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(b.DeleteCompanion(t.Context(), c1)); got != http.StatusConflict {
		t.Errorf("deleting the companion feeding MQTT: %d, want 409", got)
	}
	if err := b.SaveMqtt(t.Context(), api.MqttInput{Enabled: &on, NodeKind: "repeater"}); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(b.DeleteRepeater(t.Context())); got != http.StatusConflict {
		t.Errorf("deleting the repeater feeding MQTT: %d, want 409", got)
	}
	if err := b.DeleteCompanion(t.Context(), c1); err != nil {
		t.Errorf("deleting a companion that doesn't feed MQTT: %v", err)
	}

	if err := b.SaveMqtt(t.Context(), api.MqttInput{Enabled: &off, NodeKind: "repeater"}); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteRepeater(t.Context()); err != nil {
		t.Fatalf("deleting the repeater with MQTT off: %v", err)
	}
	m, err := b.db.Mqtt.Get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if m.NodeKind != config.MqttNodeCompanion {
		t.Errorf("after the repeater went, MQTT is fed by %q, want the choice cleared to companion", m.NodeKind)
	}
}

// With every broker disabled nothing publishes, so the feeding node is free to go.
func TestDelete_FeedingNodeWithBrokersOff(t *testing.T) {
	t.Parallel()
	on := true
	b, c1 := mqttBackend(t, false)
	if err := b.SaveMqtt(t.Context(), api.MqttInput{Enabled: &on, NodeKind: "companion", NodeCompanionID: &c1}); err != nil {
		t.Fatal(err)
	}
	brokers, err := b.db.Brokers.List(t.Context())
	if err != nil || len(brokers) != 1 {
		t.Fatalf("brokers = %v, %v", brokers, err)
	}
	br := brokers[0]
	if _, err := b.SaveBroker(t.Context(), api.BrokerInput{ID: br.ID, Name: br.Name, Enabled: false, Host: br.Host, Port: br.Port}); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteCompanion(t.Context(), c1); err != nil {
		t.Errorf("deleting the companion with every broker off: %v", err)
	}
}

// A config file that names no MQTT node is stored naming the first companion, so the choice is explicit from then on.
func TestImport_NamesTheFirstCompanion(t *testing.T) {
	t.Parallel()
	b := newHealthBackend(t)
	cfg := config.DefaultConfig()
	seed, err := config.GenerateSeedHex()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Companions = []config.CompanionConfig{{Name: "one", PrivateKey: seed}}
	cfg.Mqtt = &config.MqttConfig{Brokers: []config.BrokerConfig{{Name: "local", Enabled: true, Host: "localhost", Port: 1883}}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := importConfigFile(t.Context(), b.db, path, false); err != nil {
		t.Fatal(err)
	}
	comps, err := b.db.Companions.List(t.Context())
	if err != nil || len(comps) != 1 {
		t.Fatalf("companions = %v, %v", comps, err)
	}
	m, err := b.db.Mqtt.Get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if m.NodeCompanionID == nil || *m.NodeCompanionID != comps[0].ID {
		t.Fatalf("stored node = %v, want companion %d", m.NodeCompanionID, comps[0].ID)
	}
}

// A file the MQTT page would refuse to save is refused at import, rather than stored and then refused at every save.
func TestImport_RefusesAFeedTheMqttPageWould(t *testing.T) {
	t.Parallel()
	b := newHealthBackend(t)
	seed, err := config.GenerateSeedHex()
	if err != nil {
		t.Fatal(err)
	}
	thirty, slash := 30, "akl/nz"
	for want, m := range map[string]*config.MqttConfig{
		"statusInterval must be 60-3600 seconds": {StatusInterval: &thirty},
		"iataCode may only hold":                 {IataCode: &slash},
	} {
		cfg := config.DefaultConfig()
		cfg.Companions = []config.CompanionConfig{{Name: "one", PrivateKey: seed}}
		cfg.Mqtt = m
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := importConfigFile(t.Context(), b.db, path, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("import err = %v, want %q", err, want)
		}
	}
	if comps, err := b.db.Companions.List(t.Context()); err != nil || len(comps) != 0 {
		t.Errorf("companions = %v, %v; want nothing stored from a refused file", comps, err)
	}
}

// A legacy config blob that names no MQTT node is moved into the tables naming the first companion, as a file import is.
func TestLegacyBlob_NamesTheFirstCompanion(t *testing.T) {
	t.Parallel()
	b := newHealthBackend(t)
	cfg := config.DefaultConfig()
	seed, err := config.GenerateSeedHex()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Companions = []config.CompanionConfig{{Name: "one", PrivateKey: seed}}
	cfg.Mqtt = &config.MqttConfig{Brokers: []config.BrokerConfig{{Name: "local", Enabled: true, Host: "localhost", Port: 1883}}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var werr error
	b.db.WriteSync(func() { werr = b.db.AppConfig.Set(t.Context(), string(raw)) })
	if werr != nil {
		t.Fatal(werr)
	}
	if _, err := initConfigTables(t.Context(), b.db); err != nil {
		t.Fatal(err)
	}
	comps, err := b.db.Companions.List(t.Context())
	if err != nil || len(comps) != 1 {
		t.Fatalf("companions = %v, %v", comps, err)
	}
	m, err := b.db.Mqtt.Get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if m.NodeCompanionID == nil || *m.NodeCompanionID != comps[0].ID {
		t.Fatalf("stored node = %v, want companion %d", m.NodeCompanionID, comps[0].ID)
	}
}

// Only an import names a node; a whole-config rewrite (the channel save) stores the feed as given, never picking one.
func TestWriteConfig_PicksNoFeedNode(t *testing.T) {
	t.Parallel()
	b, _ := mqttBackend(t, false)
	cfg, err := loadConfigFromDB(t.Context(), b.db)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Mqtt.Node = nil
	if err := saveConfig(t.Context(), b.db, cfg); err != nil {
		t.Fatal(err)
	}
	m, err := b.db.Mqtt.Get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if m.NodeCompanionID != nil {
		t.Errorf("a rewrite picked companion %d to feed MQTT", *m.NodeCompanionID)
	}
}

// Turning on a broker can't leave MQTT publishing with no node, which would look on and send nothing.
func TestSaveBroker_NeedsAFeedNode(t *testing.T) {
	t.Parallel()
	b, c1 := mqttBackend(t, false)
	brokers, err := b.db.Brokers.List(t.Context())
	if err != nil || len(brokers) != 1 {
		t.Fatalf("brokers = %v, %v", brokers, err)
	}
	br := api.BrokerInput{ID: brokers[0].ID, Name: brokers[0].Name, Host: brokers[0].Host, Port: brokers[0].Port}
	if _, err := b.SaveBroker(t.Context(), br); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteCompanion(t.Context(), c1); err != nil {
		t.Fatal(err)
	}
	br.Enabled = true
	if _, err := b.SaveBroker(t.Context(), br); statusOf(err) != http.StatusUnprocessableEntity {
		t.Errorf("enabling a broker with no node to feed it: %v, want 422", err)
	}
	if _, err := b.SaveBroker(t.Context(), api.BrokerInput{Name: "two", Enabled: true, Host: "localhost", Port: 1884}); statusOf(err) != http.StatusUnprocessableEntity {
		t.Errorf("adding an enabled broker with no node to feed it: %v, want 422", err)
	}
	if _, err := b.SaveBroker(t.Context(), api.BrokerInput{Name: "two", Host: "localhost", Port: 1884}); err != nil {
		t.Errorf("adding a disabled broker: %v", err)
	}

	// A database already publishing with no node (an upgrade) can still be edited.
	var werr error
	b.db.WriteSync(func() {
		brokers[0].Enabled = true
		werr = b.db.Brokers.Update(t.Context(), &brokers[0])
	})
	if werr != nil {
		t.Fatal(werr)
	}
	if _, err := b.SaveBroker(t.Context(), api.BrokerInput{Name: "three", Host: "localhost", Port: 1885}); err != nil {
		t.Errorf("an edit that leaves the feed as it was: %v", err)
	}
}

// The IATA code is one level of every topic, and each status polls the board, so both are bounded with a message saying how.
func TestSaveMqtt_IataAndStatusInterval(t *testing.T) {
	t.Parallel()
	b, c1 := mqttBackend(t, false)
	str := func(s string) *string { return &s }
	num := func(n int) *int { return &n }
	const iataMsg = "iataCode may only hold letters, digits, - and _, as it is one level of every topic"
	const intervalMsg = "statusInterval must be 60-3600 seconds"
	for _, tc := range []struct {
		iata     *string
		interval *int
		want     string
	}{
		{str("AKL"), num(300), ""},
		{str("nz-akl_2"), num(60), ""},
		{nil, num(3600), ""},
		{str(""), nil, ""},
		{str("AK#L"), num(300), iataMsg},
		{str("AK+L"), num(300), iataMsg},
		{str("NZ/AKL"), num(300), iataMsg},
		{str("AKL "), num(300), iataMsg},
		{str("AKL"), num(1), intervalMsg},
		{str("AKL"), num(59), intervalMsg},
		{str("AKL"), num(-5), intervalMsg},
		{str("AKL"), num(3601), intervalMsg},
	} {
		err := b.SaveMqtt(t.Context(), api.MqttInput{NodeKind: "companion", NodeCompanionID: &c1, IataCode: tc.iata, StatusInterval: tc.interval})
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != tc.want || (tc.want != "" && statusOf(err) != http.StatusUnprocessableEntity) {
			t.Errorf("iata %v interval %v: %d %q, want %q", deref(tc.iata), deref(tc.interval), statusOf(err), got, tc.want)
		}
	}
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// A companion-fed MQTT with no companion would publish nothing while looking on.
func TestSaveMqtt_CompanionFeedNeedsACompanion(t *testing.T) {
	t.Parallel()
	on := true
	b, c1 := mqttBackend(t, true)
	if err := b.SaveMqtt(t.Context(), api.MqttInput{Enabled: &on, NodeKind: "repeater"}); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteCompanion(t.Context(), c1); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(b.SaveMqtt(t.Context(), api.MqttInput{Enabled: &on, NodeKind: "companion"})); got != http.StatusUnprocessableEntity {
		t.Errorf("companion feed with no companions: %d, want 422", got)
	}
}

// A config written whole (an import, or the channel save that rewrites the config) keeps the repeater as the feeding node.
func TestWriteConfig_KeepsTheRepeaterFeed(t *testing.T) {
	t.Parallel()
	b, _ := mqttBackend(t, true)
	cfg, err := loadConfigFromDB(t.Context(), b.db)
	if err != nil {
		t.Fatal(err)
	}
	kind := config.MqttNodeRepeater
	cfg.Mqtt.NodeKind = &kind
	if err := saveConfig(t.Context(), b.db, cfg); err != nil {
		t.Fatal(err)
	}
	m, err := b.db.Mqtt.Get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if m.NodeKind != config.MqttNodeRepeater {
		t.Errorf("stored node kind = %q, want repeater", m.NodeKind)
	}
}

// A stored password goes only to the broker it was entered for, and never newly in the clear.
func TestSaveBroker_MovedNeedsItsPasswordAgain(t *testing.T) {
	t.Parallel()
	b, _ := mqttBackend(t, false)
	brokers, err := b.db.Brokers.List(t.Context())
	if err != nil || len(brokers) != 1 {
		t.Fatalf("brokers = %v, %v", brokers, err)
	}
	pw := "s3cret"
	br := api.BrokerInput{ID: brokers[0].ID, Name: "a", Host: "one.example", Port: 8883, TLSEnabled: true, AuthType: "basic", Password: &pw}
	if _, err := b.SaveBroker(t.Context(), br); err != nil {
		t.Fatal(err)
	}
	br.Password = nil
	for name, change := range map[string]func(*api.BrokerInput){
		"host": func(x *api.BrokerInput) { x.Host = "two.example" },
		"port": func(x *api.BrokerInput) { x.Port = 1883 },
		"TLS":  func(x *api.BrokerInput) { x.TLSEnabled = false },
	} {
		moved := br
		change(&moved)
		if _, err := b.SaveBroker(t.Context(), moved); statusOf(err) != http.StatusUnprocessableEntity {
			t.Errorf("changed %s and kept the password: %v, want 422", name, err)
		}
		moved.Password = &pw
		if _, err := b.SaveBroker(t.Context(), moved); err != nil {
			t.Errorf("changed %s with the password entered again: %v", name, err)
		}
		br.Password = &pw
		if _, err := b.SaveBroker(t.Context(), br); err != nil {
			t.Fatal(err)
		}
		br.Password = nil
	}
	br.Name = "renamed"
	if _, err := b.SaveBroker(t.Context(), br); err != nil {
		t.Errorf("a rename: %v", err)
	}
	if brokers, _ = b.db.Brokers.List(t.Context()); brokers[0].Password != pw {
		t.Errorf("a rename left the password %q", brokers[0].Password)
	}
	br.AuthType, br.Host = "token", "two.example"
	if _, err := b.SaveBroker(t.Context(), br); err != nil {
		t.Errorf("moved to token auth on a new host: %v", err)
	}
	if brokers, _ = b.db.Brokers.List(t.Context()); brokers[0].Password != "" {
		t.Error("the password stayed stored, to follow the broker to its new host")
	}
}

// An uploaded config file may not have this host read a file of its choosing.
func TestImportConfig_UploadCannotNameAKeyFile(t *testing.T) {
	t.Parallel()
	b := newHealthBackend(t)
	dir := t.TempDir()
	seed, err := config.GenerateSeedHex()
	if err != nil {
		t.Fatal(err)
	}
	key, path := filepath.Join(dir, "node.key"), filepath.Join(dir, "c.yaml")
	if err := os.WriteFile(key, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("companions:\n  - name: one\n    keyFile: "+key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := importConfigFile(t.Context(), b.db, path, true); err == nil || !strings.Contains(err.Error(), "privateKey") {
		t.Errorf("an upload naming a key file: %v, want it refused", err)
	}
	if _, err := importConfigFile(t.Context(), b.db, path, false); err != nil {
		t.Errorf("the same file with -config: %v", err)
	}
}

// With no keyFile named, the old default looks for one under the companion's name, which an upload could point anywhere.
func TestImportConfig_UploadReadsNoKeyFile(t *testing.T) {
	t.Parallel()
	b := newHealthBackend(t)
	dir := t.TempDir()
	seed, err := config.GenerateSeedHex()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "c.yaml")
	for f, body := range map[string]string{filepath.Join(dir, "one_companion.key"): seed, path: "companions:\n  - name: one\n"} {
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := importConfigFile(t.Context(), b.db, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if k := cfg.Companions[0].PrivateKey; k == seed || k == "" {
		t.Errorf("an upload's companion got the key %q, want a new one", k)
	}
	if cfg, err = importConfigFile(t.Context(), b.db, path, false); err != nil || cfg.Companions[0].PrivateKey != seed {
		t.Errorf("the same file with -config: %v, want the key file's key", err)
	}
}

// Dropping the name in use would lock out whoever is importing.
func TestImportConfig_KeepsAllowedHosts(t *testing.T) {
	t.Parallel()
	b, _ := mqttBackend(t, false)
	hosts := []string{"owl.example.com"}
	if err := b.SaveAllowedHosts(t.Context(), api.AllowedHostsInput{Hosts: &hosts}); err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]int{"companions:\n  - name: one\n": 1, "allowedHosts: [new.example.com, owl.example.com]\ncompanions:\n  - name: one\n": 2} {
		path := filepath.Join(t.TempDir(), "c.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := importConfigFile(t.Context(), b.db, path, true); err != nil {
			t.Fatal(err)
		}
		got, err := b.db.Settings.AllowedHosts(t.Context())
		if err != nil || !slices.Contains(got, hosts[0]) || len(got) < want {
			t.Errorf("after importing %q: %v, %v", body, got, err)
		}
	}
}

func TestSaveSettings_MovedModemNeedsItsTokenAgain(t *testing.T) {
	t.Parallel()
	b, _ := mqttBackend(t, false)
	days, token, none := 7, "t0k", ""
	save := func(conn string, tok *string) error {
		return b.SaveSettings(t.Context(), api.SettingsInput{PacketRetentionDays: &days, Connection: &conn, ModemToken: tok})
	}
	stored := func() string {
		s, err := b.db.Settings.Get(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return strDeref(s.ModemToken)
	}
	const one, two = "openhop://192.0.2.1:5055", "openhop://192.0.2.2:5055"
	if err := save(one, &token); err != nil {
		t.Fatal(err)
	}
	if err := save(one, nil); err != nil || stored() != token {
		t.Errorf("same address: %v, token %q", err, stored())
	}
	if err := save(two, nil); statusOf(err) != http.StatusUnprocessableEntity {
		t.Errorf("a new address kept the token: %v, want 422", err)
	}
	if err := save("serial:///dev/ttyACM0", nil); err != nil || stored() != token {
		t.Errorf("a serial radio, which sends no token: %v, token %q", err, stored())
	}
	if err := save(two, nil); statusOf(err) != http.StatusUnprocessableEntity {
		t.Errorf("a new address by way of serial kept the token: %v, want 422", err)
	}
	if err := save(two, &none); err != nil || stored() != "" {
		t.Errorf("a modem with no token: %v, token %q", err, stored())
	}
}

func TestKeepPrivate(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no unix permissions")
	}
	path := filepath.Join(t.TempDir(), "meshcore.db")
	for _, f := range []string{path, path + "-wal", path + ".pre-v1-to-v2"} {
		if err := os.WriteFile(f, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := path + "-backups"
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	keepPrivate(path)
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("a folder beside the database became %v, %v", st.Mode(), err)
	}
	for _, f := range []string{path, path + "-wal", path + ".pre-v1-to-v2"} {
		if st, err := os.Stat(f); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v, want 0600", f, st.Mode(), err)
		}
	}
}
