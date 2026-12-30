package modem

import (
	"net"
	"strings"
	"testing"

	"github.com/OwlShack/OwlShack/internal/config"
)

func setupError(t *testing.T, conn string) string {
	t.Helper()
	cfg := &config.Config{Connection: &conn}
	cfg.ApplyDefaults()
	ms, err := Setup(t.Context(), cfg)
	if err == nil {
		ms.Close()
		t.Fatalf("%s connected", conn)
	}
	return err.Error()
}

func TestSetup_NamesWhatItTried(t *testing.T) {
	t.Parallel()
	for conn, want := range map[string]string{
		"serial:///dev/no-such-port":  "KISS modem on /dev/no-such-port: ",
		"openhop:///dev/no-such-port": "openHop Modem on /dev/no-such-port: ",
		// A COM port must be opened, not dialled.
		"openhop://COM250": "open serial port COM250",
	} {
		if got := setupError(t, conn); !strings.Contains(got, want) {
			t.Errorf("%s: %q, want it to say %q", conn, got, want)
		}
	}
}

func TestSetup_SaysWhenNothingAnswers(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	addr := ln.Addr().String()
	if got := setupError(t, "tcp://"+addr); !strings.Contains(got, addr+" opened but nothing answered") {
		t.Errorf("%q does not say the modem never answered", got)
	}
}
