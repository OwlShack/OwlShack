package server

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// No CLI input may reach the mutation with a blank password: a blank one compares equal to the
// blank a login sends, granting admin to any node in range. Asserted on the reply, which is the
// only thing observable without a live config callback.
func TestCLIPassword_NeverAcceptsBlank(t *testing.T) {
	for _, pass := range []string{"", " ", "  ", "\t"} {
		r := newTestServer(t, Settings{Name: "rp", AdminPassword: "keepme"})
		if got := r.cliPassword(pass); got != "Error, password cannot be blank" {
			t.Errorf("cliPassword(%q) = %q, want a refusal", pass, got)
		}
	}
	// And no command string can route a blank through dispatch.
	for _, cmd := range []string{"password ", "password  ", "password \t", "  password   "} {
		r := newTestServer(t, Settings{Name: "rp", AdminPassword: "keepme"})
		if got := r.RunCLI(cmd); strings.HasPrefix(got, "password now:") {
			t.Errorf("%q was accepted as a password change: %q", cmd, got)
		}
	}
}

// A login's password decides its role, so the three must differ (CommonCLI.cpp's handling of password, guest.password and ro.password).
func TestCLIPasswords_MustDiffer(t *testing.T) {
	base := Settings{Name: "rp", AdminPassword: "adm", GuestPassword: "gst", ReadOnlyPassword: "ro"}
	for _, c := range []struct {
		cmd, want string
		admin     string
		guest     string
		readOnly  string
	}{
		{"password gst", "Error, must differ from guest and ro passwords", "adm", "gst", "ro"},
		{"password ro", "Error, must differ from guest and ro passwords", "adm", "gst", "ro"},
		{"password new", "password now: new", "new", "gst", "ro"},
		{"set guest.password adm", "Error, must differ from admin and ro passwords", "adm", "gst", "ro"},
		{"set guest.password ro", "Error, must differ from admin and ro passwords", "adm", "gst", "ro"},
		{"set guest.password new", "OK", "adm", "new", "ro"},
		{"set guest.password ", "OK", "adm", "", "ro"},
		{"set ro.password adm", "Error, must differ from admin and guest passwords", "adm", "gst", "ro"},
		{"set ro.password gst", "Error, must differ from admin and guest passwords", "adm", "gst", "ro"},
		{"set ro.password new", "OK", "adm", "gst", "new"},
		{"set ro.password", "OK", "adm", "gst", ""},
		{"set ro.password 0123456789abcdefgh", "OK", "adm", "gst", "0123456789abcde"},
		{"get ro.password", "> ro", "adm", "gst", "ro"},
	} {
		synctest.Test(t, func(t *testing.T) {
			r := newTestServer(t, base)
			if got := r.RunCLI(c.cmd); got != c.want {
				t.Errorf("%q: reply %q, want %q", c.cmd, got, c.want)
			}
			time.Sleep(2 * time.Second)
			synctest.Wait()
			if s := r.Settings(); s.AdminPassword != c.admin || s.GuestPassword != c.guest || s.ReadOnlyPassword != c.readOnly {
				t.Errorf("%q: passwords %q %q %q, want %q %q %q", c.cmd, s.AdminPassword, s.GuestPassword, s.ReadOnlyPassword, c.admin, c.guest, c.readOnly)
			}
		})
	}
}
