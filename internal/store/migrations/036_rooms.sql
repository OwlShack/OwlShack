-- Room servers this install hosts; regions is JSON as in repeater.regions, and a blank guest_password lets anyone post.
CREATE TABLE rooms (
	id                    INTEGER PRIMARY KEY AUTOINCREMENT,
	name                  TEXT    NOT NULL,
	private_key           TEXT    NOT NULL,
	pubkey                TEXT    NOT NULL UNIQUE,
	latitude              REAL,
	longitude             REAL,
	advert_interval       INTEGER,
	flood_advert_interval INTEGER,
	path_hash_size        INTEGER,
	multi_acks            INTEGER,
	owner_info            TEXT    NOT NULL DEFAULT '',
	admin_password        TEXT    NOT NULL,
	guest_password        TEXT    NOT NULL DEFAULT '',
	allow_read_only       INTEGER NOT NULL DEFAULT 0,
	keep_posts            INTEGER NOT NULL DEFAULT 500 CHECK (keep_posts > 0),
	regions               TEXT    NOT NULL DEFAULT '[]',
	home_region           TEXT    NOT NULL DEFAULT '',
	flood_scope           TEXT    NOT NULL DEFAULT 'everywhere',
	-- The newest post_timestamp ever used, kept when that post is deleted: a later post at or below it would never reach a member that has it.
	last_post_timestamp   INTEGER NOT NULL DEFAULT 0
);

-- The members with a role above guest. last_timestamp and sync_since are the members' own unix seconds, last_seen our unix milliseconds.
CREATE TABLE room_members (
	room_id        INTEGER NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
	pubkey         BLOB    NOT NULL CHECK (length(pubkey) = 32),
	permissions    INTEGER NOT NULL,
	last_timestamp INTEGER NOT NULL,
	last_seen      INTEGER NOT NULL,
	sync_since     INTEGER NOT NULL,
	PRIMARY KEY (room_id, pubkey)
);

-- post_timestamp is the unix seconds sent to members, which each member's sync_since is compared with; received_at is unix milliseconds.
CREATE TABLE room_posts (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	room_id        INTEGER NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
	author         BLOB    NOT NULL CHECK (length(author) = 32),
	text           TEXT    NOT NULL,
	post_timestamp INTEGER NOT NULL,
	received_at    INTEGER NOT NULL,
	UNIQUE (room_id, post_timestamp)
);
-- Pages and prunes a room by id, which the index carries.
CREATE INDEX idx_room_posts_room ON room_posts(room_id);
