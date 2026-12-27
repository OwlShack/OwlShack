package store

import (
	"path/filepath"
	"testing"
)

// 038 drops the admins a blank admin password let in, and leaves a repeater that had one alone.
func TestMigration038_BlankAdminLogins(t *testing.T) {
	t.Parallel()
	for password, want := range map[string]int{"": 1, "pw": 3} {
		path := filepath.Join(t.TempDir(), "upgrade.db")
		db := dbAt(t, path, 37)
		exec(t, db, `INSERT INTO repeater (id, name, admin_password) VALUES (1, 'r', ?)`, password)
		for i, perms := range []int{2, 3, 0x80 | 3} {
			key := make([]byte, 32)
			key[0] = byte(i)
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
		if n := count(t, st.db, `SELECT COUNT(*) FROM repeater_acl`); n != want {
			t.Errorf("admin password %q: %d clients left, want %d", password, n, want)
		}
	}
}
