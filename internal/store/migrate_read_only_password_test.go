package store

import (
	"path/filepath"
	"testing"
)

// 034 adds the read-only password and drops the saved guests, keeping everyone with a role.
func TestMigration034_ReadOnlyPassword(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "upgrade.db")
	db := dbAt(t, path, 33)
	exec(t, db, `INSERT INTO repeater (id, name, admin_password, guest_password) VALUES (1, 'r', 'same', 'same')`)
	for perms := range 4 {
		key := make([]byte, 32)
		key[0] = byte(perms)
		exec(t, db, `INSERT INTO repeater_acl (pubkey, permissions, last_timestamp, last_seen) VALUES (?, ?, 1, 1)`, key, perms)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if n := count(t, st.db, `SELECT COUNT(*) FROM repeater_acl`); n != 3 {
		t.Errorf("%d clients left, want the 3 with a role", n)
	}
	if n := count(t, st.db, `SELECT COUNT(*) FROM repeater_acl WHERE permissions = 0`); n != 0 {
		t.Errorf("%d guests still saved", n)
	}

	rep, err := st.Repeater.Get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if rep.ReadOnlyPassword != "" || !rep.PasswordsMatch() {
		t.Errorf("read-only password %q, match %v; want blank and the old pair reported", rep.ReadOnlyPassword, rep.PasswordsMatch())
	}
	rep.GuestPassword, rep.ReadOnlyPassword = "", "look"
	if err := st.Repeater.Set(t.Context(), rep); err != nil {
		t.Fatal(err)
	}

	backup := filepath.Join(t.TempDir(), "backup.db")
	if err := st.BackupTo(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(t.Context(), backup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restored.Close() })
	if rep, err = restored.Repeater.Get(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rep.ReadOnlyPassword != "look" || rep.PasswordsMatch() {
		t.Errorf("restored read-only password %q, match %v; want look and no match", rep.ReadOnlyPassword, rep.PasswordsMatch())
	}
}
