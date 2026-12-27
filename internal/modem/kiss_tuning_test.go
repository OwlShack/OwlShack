package modem

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/OwlShack/meshcore-go/hardware"

	"github.com/OwlShack/OwlShack/internal/config"
)

// fakeKiss answers as the firmware does: 4 s steps, busy while transmitting, and an error for a gain it lacks.
type fakeKiss struct {
	caps  hardware.Capabilities
	agc   time.Duration
	boost bool
	fem   byte
	busy  int // how many gain requests still find it transmitting
	stuck bool
	sets  int
}

func (f *fakeKiss) tx() error {
	if f.busy > 0 {
		f.busy--
		return hardware.ErrHwTxBusy
	}
	return nil
}
func (f *fakeKiss) Capabilities(context.Context) (hardware.Capabilities, error) { return f.caps, nil }
func (f *fakeKiss) AGCResetInterval(context.Context) (time.Duration, error)     { return f.agc, nil }
func (f *fakeKiss) SetAGCResetInterval(_ context.Context, d time.Duration) (time.Duration, error) {
	f.sets++
	f.agc = d / (4 * time.Second) * 4 * time.Second
	return f.agc, nil
}
func (f *fakeKiss) state() hardware.FEMState { return hardware.FEMState{Supported: 3, Enabled: f.fem} }
func (f *fakeKiss) FEMState(context.Context) (hardware.FEMState, error) {
	return f.state(), f.tx()
}
func (f *fakeKiss) SetFEMState(_ context.Context, apply, enable byte) (hardware.FEMState, error) {
	if err := f.tx(); err != nil {
		return hardware.FEMState{}, err
	}
	f.sets++
	f.fem = f.fem&^apply | enable
	return f.state(), nil
}
func (f *fakeKiss) RxBoostedGain(context.Context) (bool, error) { return f.boost, nil }
func (f *fakeKiss) SetRxBoostedGain(_ context.Context, on bool) (bool, error) {
	if err := f.tx(); err != nil {
		return false, err
	}
	f.sets++
	if !f.stuck {
		f.boost = on
	}
	return f.boost, nil
}

const allCaps = hardware.HW_CAP_AGC_RESET | hardware.HW_CAP_FEM_RX_GAIN | hardware.HW_CAP_FEM_TX_GAIN | hardware.HW_CAP_RX_BOOSTED_GAIN

func TestKissTuner_AppliesOnlyWhatIsSet(t *testing.T) {
	t.Parallel()
	f := &fakeKiss{caps: allCaps, agc: 32 * time.Second, boost: true, fem: hardware.HW_FEM_TX_GAIN, busy: 2}
	if err := NewKissTuner(f).Apply(t.Context(), config.KissTuning{RxBoost: new(false), FEMRxGain: new(true)}); err != nil {
		t.Fatal(err)
	}
	if f.boost || f.agc != 32*time.Second || f.fem != hardware.HW_FEM_RX_GAIN|hardware.HW_FEM_TX_GAIN {
		t.Errorf("modem = %+v, want boost off, the receive gain on and the rest as it was", *f)
	}
	now, err := NewKissTuner(f).Current(t.Context())
	if err != nil || now.RxBoost == nil || *now.RxBoost || now.AGCResetSecs == nil || *now.AGCResetSecs != 32 || !*now.FEMRxGain || !*now.FEMTxGain {
		t.Errorf("current = %+v, %v", now, err)
	}
}

func TestKissTuner_ReportsWhatDidNotTake(t *testing.T) {
	t.Parallel()
	f := &fakeKiss{caps: hardware.HW_CAP_AGC_RESET | hardware.HW_CAP_RX_BOOSTED_GAIN, stuck: true}
	err := NewKissTuner(f).Apply(t.Context(), config.KissTuning{AGCResetSecs: new(60), RxBoost: new(true), FEMTxGain: new(true)})
	for _, want := range []string{"did not change its receive boost", "no transmit amplifier control"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to mention %q", err, want)
		}
	}
	if f.agc != time.Minute {
		t.Errorf("AGC reset %v: one control failing stopped the others", f.agc)
	}
	// Firmware before 1.19 reports none, and is asked nothing more.
	old := &fakeKiss{}
	if now, err := NewKissTuner(old).Current(t.Context()); err != nil || now != (config.KissTuning{}) {
		t.Errorf("an old modem's controls = %+v, %v, want none", now, err)
	}
	if err := NewKissTuner(old).Apply(t.Context(), config.KissTuning{}); err != nil || old.sets != 0 {
		t.Errorf("nothing set: %v, %d sent", err, old.sets)
	}
}

func TestKissTuner_GivesUpOnABusyModem(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	f := &fakeKiss{caps: allCaps, busy: 1 << 20}
	if err := NewKissTuner(f).Apply(ctx, config.KissTuning{RxBoost: new(true)}); !errors.Is(err, hardware.ErrHwTxBusy) {
		t.Errorf("err = %v, want it busy", err)
	}
}
