package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/OwlShack/meshcore-go/hardware"

	"github.com/OwlShack/OwlShack/internal/api"
	"github.com/OwlShack/OwlShack/internal/modem"
	"github.com/OwlShack/OwlShack/internal/store"
)

// boostModem has receive boost and the AGC reset, as a RAK4631 does.
type boostModem struct {
	modem.KissControls
	boost bool
	agc   time.Duration
	fail  error
}

func (m *boostModem) Capabilities(context.Context) (hardware.Capabilities, error) {
	return hardware.HW_CAP_AGC_RESET | hardware.HW_CAP_RX_BOOSTED_GAIN, nil
}
func (m *boostModem) AGCResetInterval(context.Context) (time.Duration, error) { return m.agc, nil }
func (m *boostModem) SetAGCResetInterval(_ context.Context, d time.Duration) (time.Duration, error) {
	m.agc = d
	return d, nil
}
func (m *boostModem) RxBoostedGain(context.Context) (bool, error) { return m.boost, nil }
func (m *boostModem) SetRxBoostedGain(_ context.Context, on bool) (bool, error) {
	if m.fail == nil {
		m.boost = on
	}
	return m.boost, m.fail
}

func TestSaveModemTuning(t *testing.T) {
	b, db := regionBackend(t)
	conn := "serial:///dev/ttyACM0"
	var err error
	db.WriteSync(func() {
		err = db.Settings.Set(t.Context(), &store.Settings{Connection: &conn, PacketRetentionDays: 7, MapProvider: "osm", MapDarkStyle: "original"})
	})
	if err != nil {
		t.Fatal(err)
	}
	m := &boostModem{boost: true, agc: 32 * time.Second}
	b.tuner = modem.NewKissTuner(m)
	save := func(body string) (api.ModemTuning, error) {
		var in api.ModemTuningInput
		if err := json.Unmarshal([]byte(body), &in); err != nil {
			return api.ModemTuning{}, err
		}
		return b.SaveModemTuning(t.Context(), in)
	}
	stored := func() store.KissTuning {
		s, err := db.Settings.Get(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return s.KissTuning
	}

	for body, want := range map[string]string{
		`{"rxBoost":"on","femRxGain":"modem","femTxGain":"modem"}`:                      "agcResetSecs is required",
		`{"femRxGain":"modem","femTxGain":"modem","agcResetSecs":null}`:                 "rxBoost must be",
		`{"rxBoost":"on","femRxGain":"modem","femTxGain":"modem","agcResetSecs":3}`:     "multiple of 4",
		`{"rxBoost":"on","femRxGain":"on","femTxGain":"modem","agcResetSecs":null}`:     "no femRxGain control",
		`{"rxBoost":"maybe","femRxGain":"modem","femTxGain":"modem","agcResetSecs":60}`: "rxBoost must be",
	} {
		if _, err := save(body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", body, err, want)
		}
	}
	if stored() != (store.KissTuning{}) || !m.boost || m.agc != 32*time.Second {
		t.Fatalf("a refused save changed something: %+v, modem %+v", stored(), m)
	}

	got, err := save(`{"rxBoost":"off","femRxGain":"modem","femTxGain":"modem","agcResetSecs":0}`)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Kiss || !got.Connected || got.RxBoost.Setting != api.TuneOff || *got.RxBoost.Current || got.FEMRxGain.Supported || *got.AGCReset.SettingSecs != 0 || *got.AGCReset.CurrentSecs != 0 {
		t.Errorf("answer = %+v", got)
	}
	if s := stored(); s.RxBoost == nil || *s.RxBoost || s.AGCResetSecs == nil || *s.AGCResetSecs != 0 || s.FEMRxGain != nil {
		t.Errorf("stored = %+v", s)
	}

	// The settings page replaces the row and knows nothing of these.
	if err := b.SaveSettings(t.Context(), api.SettingsInput{Connection: &conn, PacketRetentionDays: new(7)}); err != nil {
		t.Fatal(err)
	}
	if s := stored(); s.RxBoost == nil || s.AGCResetSecs == nil {
		t.Errorf("saving other settings lost them: %+v", s)
	}

	m.fail = errors.New("no answer")
	var failed *api.StatusError
	if _, err := save(`{"rxBoost":"on","femRxGain":"modem","femTxGain":"modem","agcResetSecs":null}`); !errors.As(err, &failed) || failed.Status != http.StatusBadGateway {
		t.Errorf("a modem that won't take it: %v, want 502", err)
	}
	if s := stored(); s.RxBoost == nil || *s.RxBoost {
		t.Errorf("stored %+v, which the modem never took", s)
	}

	b.tuner = nil
	if _, err := save(`{"rxBoost":"on","femRxGain":"modem","femTxGain":"modem","agcResetSecs":null}`); !errors.As(err, &failed) || failed.Status != http.StatusConflict {
		t.Errorf("no modem: %v, want 409", err)
	}
	if got, err := b.ModemTuning(t.Context()); err != nil || got.Connected || !got.Kiss || got.RxBoost.Setting != api.TuneOff {
		t.Errorf("offline = %+v, %v", got, err)
	}
}
