package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/OwlShack/OwlShack/internal/api"
	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/modem"
	"github.com/OwlShack/OwlShack/internal/store"
)

func tunerOf(ms *modem.State) *modem.KissTuner {
	if ms == nil {
		return nil
	}
	return ms.Tuner
}

func (b *backend) ModemTuning(ctx context.Context) (api.ModemTuning, error) {
	s, err := b.db.Settings.Get(ctx)
	if err != nil {
		return api.ModemTuning{}, err
	}
	var now config.KissTuning
	if b.tuner != nil {
		if now, err = b.tuner.Current(ctx); err != nil {
			return api.ModemTuning{}, api.Failed(http.StatusBadGateway, err)
		}
	}
	sw := func(set, now *bool) api.ModemSwitch {
		out := api.ModemSwitch{Supported: now != nil, Setting: api.TuneModem, Current: now}
		if set != nil {
			out.Setting = map[bool]string{true: api.TuneOn, false: api.TuneOff}[*set]
		}
		return out
	}
	scheme, _, _ := config.ParseConnection(strDeref(s.Connection))
	t := s.KissTuning
	return api.ModemTuning{
		Kiss: scheme == "serial" || scheme == "tcp", Connected: b.tuner != nil,
		RxBoost: sw(t.RxBoost, now.RxBoost), FEMRxGain: sw(t.FEMRxGain, now.FEMRxGain), FEMTxGain: sw(t.FEMTxGain, now.FEMTxGain),
		AGCReset: api.AGCReset{Supported: now.AGCResetSecs != nil, SettingSecs: t.AGCResetSecs, CurrentSecs: now.AGCResetSecs},
	}, nil
}

// SaveModemTuning tries the settings on the modem first, so what is stored is what it took.
func (b *backend) SaveModemTuning(ctx context.Context, in api.ModemTuningInput) (api.ModemTuning, error) {
	want := config.KissTuning{AGCResetSecs: in.AGCResetSecs}
	for _, f := range []struct {
		name, in string
		to       **bool
	}{{"rxBoost", in.RxBoost, &want.RxBoost}, {"femRxGain", in.FEMRxGain, &want.FEMRxGain}, {"femTxGain", in.FEMTxGain, &want.FEMTxGain}} {
		switch f.in {
		case api.TuneModem:
		case api.TuneOn, api.TuneOff:
			*f.to = new(f.in == api.TuneOn)
		default:
			return api.ModemTuning{}, api.Invalid(fmt.Errorf(`%s must be "modem", "on" or "off"`, f.name))
		}
	}
	if err := want.Validate(); err != nil {
		return api.ModemTuning{}, api.Invalid(err)
	}
	if b.tuner == nil {
		return api.ModemTuning{}, api.Failed(http.StatusConflict, errors.New("no KISS modem is connected"))
	}
	now, err := b.tuner.Current(ctx)
	if err != nil {
		return api.ModemTuning{}, api.Failed(http.StatusBadGateway, err)
	}
	for _, f := range []struct {
		name    string
		missing bool
	}{
		{"rxBoost", want.RxBoost != nil && now.RxBoost == nil}, {"femRxGain", want.FEMRxGain != nil && now.FEMRxGain == nil},
		{"femTxGain", want.FEMTxGain != nil && now.FEMTxGain == nil}, {"agcResetSecs", want.AGCResetSecs != nil && now.AGCResetSecs == nil},
	} {
		if f.missing {
			return api.ModemTuning{}, api.Invalid(fmt.Errorf("this modem has no %s control", f.name))
		}
	}
	if err := b.tuner.Apply(ctx, want); err != nil {
		return api.ModemTuning{}, api.Failed(http.StatusBadGateway, err)
	}
	var row store.Settings
	if err := b.configMutate(ctx, func(rows *configRows) error {
		row = *rows.settings
		row.KissTuning = store.KissTuning(want)
		rows.settings = &row
		return nil
	}, func(st *store.Store) error { return st.Settings.Set(ctx, &row) }); err != nil {
		return api.ModemTuning{}, err
	}
	return b.ModemTuning(ctx)
}
