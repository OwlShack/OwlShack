package config

import "testing"

func TestKissTuning_Validate(t *testing.T) {
	for secs, ok := range map[int]bool{0: true, 4: true, 32: true, 1020: true, -4: false, 3: false, 30: false, 1024: false} {
		c := &Config{KissTuning: KissTuning{AGCResetSecs: &secs}}
		if err := c.Validate(); (err == nil) != ok {
			t.Errorf("AGC reset every %d s: %v, want ok %v", secs, err, ok)
		}
	}
}

func TestModemSettingsChanged_BoardTokenAndTuning(t *testing.T) {
	a, b := "one", "two"
	for name, tc := range map[string]struct {
		from, to Config
		want     bool
	}{
		"SPI board":   {Config{SPIBoard: &a}, Config{SPIBoard: &b}, true},
		"modem token": {Config{ModemToken: &a}, Config{ModemToken: &b}, true},
		"unchanged":   {Config{SPIBoard: &a, ModemToken: &a}, Config{SPIBoard: &a, ModemToken: &a}, false},
		"KISS tuning": {Config{}, Config{KissTuning: KissTuning{RxBoost: new(true)}}, false}, // set on the running modem instead
	} {
		if got := ModemSettingsChanged(&tc.from, &tc.to); got != tc.want {
			t.Errorf("%s: reconnect = %v, want %v", name, got, tc.want)
		}
	}
}
