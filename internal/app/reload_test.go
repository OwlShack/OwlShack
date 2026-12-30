package app

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/OwlShack/OwlShack/internal/store"
)

// Windows cannot send a signal, so a save must reload without one.
func TestRun_SaveReloadsWithoutASignal(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Both addresses refuse at once; the second is a listener that shows the reload dialled it.
	modem, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer modem.Close()
	dialled := make(chan struct{}, 1)
	go func() {
		for {
			c, err := modem.Accept()
			if err != nil {
				return
			}
			c.Close()
			signalOnce(dialled)
		}
	}()

	db, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := initConfigTables(ctx, db); err != nil {
		t.Fatal(err)
	}
	db.WriteSync(func() {
		var s *store.Settings
		if s, err = db.Settings.Get(ctx); err == nil {
			s.Connection = new("tcp://127.0.0.1:1")
			err = db.Settings.Set(ctx, s)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	_, port, _ := net.SplitHostPort(addr)
	t.Setenv("HOST", "127.0.0.1")
	t.Setenv("PORT", port)

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)

	done := make(chan error, 1)
	go func() { done <- Run(ctx, "", 0) }()

	body := `{"connection":"tcp://` + modem.Addr().String() + `","packetRetentionDays":7,"pathHashSize":1}`
	var status int
	var reply []byte
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, "http://"+addr+"/api/config/settings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			continue
		}
		status = resp.StatusCode
		reply, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if status != http.StatusServiceUnavailable {
			break
		}
	}
	if status != http.StatusNoContent {
		t.Fatalf("save = %d %s", status, reply)
	}
	select {
	case <-dialled:
	case <-time.After(10 * time.Second):
		t.Fatal("the saved connection was never tried, so nothing reloaded")
	}
	select {
	case <-hup:
		t.Error("the save sent this process a SIGHUP, which Windows refuses")
	default:
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Error("Run did not stop")
	}
}
