-- The firmware's ro.password: a login with it may read but not change anything. Blank turns it off.
ALTER TABLE repeater ADD COLUMN read_only_password TEXT NOT NULL DEFAULT '';

-- A guest login is now forgotten at a restart, as in the firmware, so the ones already saved go.
DELETE FROM repeater_acl WHERE (permissions & 3) = 0;
