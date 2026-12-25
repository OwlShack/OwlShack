package modem

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/OwlShack/meshcore-go/hardware"

	"github.com/OwlShack/OwlShack/internal/config"
)

// tuneTimeout covers a long packet on air, which the modem finishes before it takes a gain change.
const tuneTimeout = 8 * time.Second

// KissControls is the part of a KISS modem that its optional controls need.
type KissControls interface {
	Capabilities(ctx context.Context) (hardware.Capabilities, error)
	AGCResetInterval(ctx context.Context) (time.Duration, error)
	SetAGCResetInterval(ctx context.Context, d time.Duration) (time.Duration, error)
	FEMState(ctx context.Context) (hardware.FEMState, error)
	SetFEMState(ctx context.Context, apply, enable byte) (hardware.FEMState, error)
	RxBoostedGain(ctx context.Context) (bool, error)
	SetRxBoostedGain(ctx context.Context, on bool) (bool, error)
}

// KissTuner reads and sets the controls a KISS modem reports having.
type KissTuner struct{ m KissControls }

func NewKissTuner(m KissControls) *KissTuner { return &KissTuner{m} }

// Current is what the modem runs with now; nil is a control it does not have.
func (t *KissTuner) Current(ctx context.Context) (config.KissTuning, error) {
	ctx, cancel := context.WithTimeout(ctx, tuneTimeout)
	defer cancel()
	var out config.KissTuning
	caps, err := t.m.Capabilities(ctx)
	if err != nil {
		return out, fmt.Errorf("reading the modem's controls: %w", err)
	}
	if caps.Has(hardware.HW_CAP_AGC_RESET) {
		d, err := t.m.AGCResetInterval(ctx)
		if err != nil {
			return out, fmt.Errorf("reading the AGC reset interval: %w", err)
		}
		out.AGCResetSecs = new(int(d / time.Second))
	}
	if caps.Has(hardware.HW_CAP_RX_BOOSTED_GAIN) {
		on, err := whenIdle(ctx, func() (bool, error) { return t.m.RxBoostedGain(ctx) })
		if err != nil {
			return out, fmt.Errorf("reading the receive boost: %w", err)
		}
		out.RxBoost = &on
	}
	if caps&(hardware.HW_CAP_FEM_RX_GAIN|hardware.HW_CAP_FEM_TX_GAIN) != 0 {
		s, err := whenIdle(ctx, func() (hardware.FEMState, error) { return t.m.FEMState(ctx) })
		if err != nil {
			return out, fmt.Errorf("reading the amplifier gains: %w", err)
		}
		if caps.Has(hardware.HW_CAP_FEM_RX_GAIN) {
			out.FEMRxGain = new(s.Enabled&hardware.HW_FEM_RX_GAIN != 0)
		}
		if caps.Has(hardware.HW_CAP_FEM_TX_GAIN) {
			out.FEMTxGain = new(s.Enabled&hardware.HW_FEM_TX_GAIN != 0)
		}
	}
	return out, nil
}

// Apply sends what want sets and checks the modem took it. One control failing does not stop the others.
func (t *KissTuner) Apply(ctx context.Context, want config.KissTuning) error {
	if want == (config.KissTuning{}) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, tuneTimeout)
	defer cancel()
	caps, err := t.m.Capabilities(ctx)
	if err != nil {
		return fmt.Errorf("reading the modem's controls: %w", err)
	}
	var errs []error
	// can reports whether to send a control, noting one the modem lacks.
	can := func(set bool, c hardware.Capabilities, name string) bool {
		if set && !caps.Has(c) {
			errs = append(errs, fmt.Errorf("this modem has no %s control", name))
		}
		return set && caps.Has(c)
	}
	if can(want.AGCResetSecs != nil, hardware.HW_CAP_AGC_RESET, "AGC reset") {
		d := time.Duration(*want.AGCResetSecs) * time.Second
		if got, err := t.m.SetAGCResetInterval(ctx, d); err != nil {
			errs = append(errs, fmt.Errorf("setting the AGC reset interval: %w", err))
		} else if got != d {
			errs = append(errs, fmt.Errorf("the modem kept an AGC reset interval of %v, not %v", got, d))
		}
	}
	if can(want.RxBoost != nil, hardware.HW_CAP_RX_BOOSTED_GAIN, "receive boost") {
		if got, err := whenIdle(ctx, func() (bool, error) { return t.m.SetRxBoostedGain(ctx, *want.RxBoost) }); err != nil {
			errs = append(errs, fmt.Errorf("setting the receive boost: %w", err))
		} else if got != *want.RxBoost {
			errs = append(errs, errors.New("the modem did not change its receive boost"))
		}
	}
	var apply, enable byte
	fem := func(on *bool, bit byte) {
		apply |= bit
		if *on {
			enable |= bit
		}
	}
	if can(want.FEMRxGain != nil, hardware.HW_CAP_FEM_RX_GAIN, "receive amplifier") {
		fem(want.FEMRxGain, hardware.HW_FEM_RX_GAIN)
	}
	if can(want.FEMTxGain != nil, hardware.HW_CAP_FEM_TX_GAIN, "transmit amplifier") {
		fem(want.FEMTxGain, hardware.HW_FEM_TX_GAIN)
	}
	if apply != 0 {
		if s, err := whenIdle(ctx, func() (hardware.FEMState, error) { return t.m.SetFEMState(ctx, apply, enable) }); err != nil {
			errs = append(errs, fmt.Errorf("setting the amplifier gains: %w", err))
		} else if s.Enabled&apply != enable {
			errs = append(errs, errors.New("the modem did not change its amplifier gains"))
		}
	}
	return errors.Join(errs...)
}

// whenIdle asks again while the modem says it is transmitting.
func whenIdle[T any](ctx context.Context, ask func() (T, error)) (T, error) {
	for {
		v, err := ask()
		if !errors.Is(err, hardware.ErrHwTxBusy) {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, err
		case <-time.After(100 * time.Millisecond):
		}
	}
}
