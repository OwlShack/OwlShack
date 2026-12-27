package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"
)

// RoomMember is a saved client of a room, one with a role above guest.
type RoomMember struct {
	RoomID        int64
	PubKey        []byte // 32 bytes
	Permissions   int    // firmware PERM_ACL_*, role in the low 2 bits
	LastTimestamp int64  // the replay guard: its newest login or text, unix seconds by its clock
	LastSeen      time.Time
	SyncSince     int64 // post_timestamp of the newest post it has
}

type RoomMemberRepo struct{ db *sql.DB }

func (r *RoomMemberRepo) List(ctx context.Context, roomID int64) ([]RoomMember, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT room_id, pubkey, permissions, last_timestamp, last_seen, sync_since
		FROM room_members WHERE room_id = ? ORDER BY pubkey`, roomID)
	if err != nil {
		return nil, fmt.Errorf("querying room members: %w", err)
	}
	defer rows.Close()
	var out []RoomMember
	for rows.Next() {
		var m RoomMember
		if err := rows.Scan(&m.RoomID, &m.PubKey, &m.Permissions, &m.LastTimestamp, unixMS(&m.LastSeen), &m.SyncSince); err != nil {
			return nil, fmt.Errorf("scanning room member row: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating room members: %w", err)
	}
	return out, nil
}

// Upsert fails on the foreign key once the room is deleted.
func (r *RoomMemberRepo) Upsert(ctx context.Context, m *RoomMember) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO room_members (room_id, pubkey, permissions, last_timestamp, last_seen, sync_since)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(room_id, pubkey) DO UPDATE SET
			permissions    = excluded.permissions,
			last_timestamp = excluded.last_timestamp,
			last_seen      = excluded.last_seen,
			sync_since     = excluded.sync_since`,
		m.RoomID, m.PubKey, m.Permissions, m.LastTimestamp, m.LastSeen.UnixMilli(), m.SyncSince)
	if err != nil {
		return fmt.Errorf("upserting room member: %w", err)
	}
	return nil
}

// SetSyncSince changes only a member still saved, so it cannot bring back one removed meanwhile.
func (r *RoomMemberRepo) SetSyncSince(ctx context.Context, roomID int64, pubkey []byte, since int64) error {
	if _, err := r.db.ExecContext(ctx, `UPDATE room_members SET sync_since = ? WHERE room_id = ? AND pubkey = ?`, since, roomID, pubkey); err != nil {
		return fmt.Errorf("saving a room member's sync time: %w", err)
	}
	return nil
}

func (r *RoomMemberRepo) Delete(ctx context.Context, roomID int64, pubkey []byte) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM room_members WHERE room_id = ? AND pubkey = ?`, roomID, pubkey); err != nil {
		return fmt.Errorf("deleting room member: %w", err)
	}
	return nil
}

type RoomPost struct {
	ID            int64
	RoomID        int64
	Author        []byte // 32-byte pubkey, the room's own for a post it made
	Text          string
	PostTimestamp int64 // unix seconds as sent to members, unique in the room
	ReceivedAt    time.Time
}

// MaxUnsyncedPosts is the most a member is offered at once, the firmware's MAX_UNSYNCED_POSTS; anything older is skipped.
const MaxUnsyncedPosts = 32

type RoomPostRepo struct{ db *sql.DB }

const roomPostCols = `id, room_id, author, text, post_timestamp, received_at`

// Insert sets p.ID and drops the room's oldest posts past its keep_posts.
func (r *RoomPostRepo) Insert(ctx context.Context, p *RoomPost) error {
	if p.ReceivedAt.IsZero() {
		return errors.New("inserting room post: no receive time")
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO room_posts (room_id, author, text, post_timestamp, received_at) VALUES (?, ?, ?, ?, ?)`,
		p.RoomID, p.Author, p.Text, p.PostTimestamp, p.ReceivedAt.UnixMilli())
	if err != nil {
		return fmt.Errorf("inserting room post: %w", err)
	}
	if p.ID, err = res.LastInsertId(); err != nil {
		return fmt.Errorf("reading inserted room post id: %w", err)
	}
	if _, err := r.db.ExecContext(ctx, `UPDATE rooms SET last_post_timestamp = max(last_post_timestamp, ?) WHERE id = ?`, p.PostTimestamp, p.RoomID); err != nil {
		return fmt.Errorf("recording the room's newest post time: %w", err)
	}
	return pruneRoomPosts(ctx, r.db, p.RoomID)
}

func pruneRoomPosts(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, roomID int64) error {
	if _, err := db.ExecContext(ctx, `
		DELETE FROM room_posts WHERE room_id = ?1 AND id <= (
			SELECT id FROM room_posts WHERE room_id = ?1 ORDER BY id DESC
			LIMIT 1 OFFSET (SELECT keep_posts FROM rooms WHERE id = ?1))`, roomID); err != nil {
		return fmt.Errorf("pruning room posts: %w", err)
	}
	return nil
}

func (r *RoomPostRepo) query(ctx context.Context, q string, args ...any) ([]RoomPost, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+roomPostCols+` FROM room_posts `+q, args...)
	if err != nil {
		return nil, fmt.Errorf("querying room posts: %w", err)
	}
	defer rows.Close()
	var out []RoomPost
	for rows.Next() {
		var p RoomPost
		if err := rows.Scan(&p.ID, &p.RoomID, &p.Author, &p.Text, &p.PostTimestamp, unixMS(&p.ReceivedAt)); err != nil {
			return nil, fmt.Errorf("scanning room post row: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating room posts: %w", err)
	}
	return out, nil
}

// ListBefore returns up to limit posts with id < beforeID, newest first; pass math.MaxInt64 for the first page.
func (r *RoomPostRepo) ListBefore(ctx context.Context, roomID, beforeID int64, limit int) ([]RoomPost, error) {
	if limit <= 0 {
		limit = 100
	}
	return r.query(ctx, `WHERE room_id = ? AND id < ? ORDER BY id DESC LIMIT ?`, roomID, beforeID, limit)
}

// unsynced is what a member still has to get, never its own posts.
const unsynced = `WHERE room_id = ? AND post_timestamp > ? AND author <> ? ORDER BY post_timestamp DESC LIMIT ?`

// Unsynced returns the member's newest MaxUnsyncedPosts posts after syncSince, oldest first, the order they are pushed in.
func (r *RoomPostRepo) Unsynced(ctx context.Context, roomID int64, member []byte, syncSince int64) ([]RoomPost, error) {
	posts, err := r.query(ctx, unsynced, roomID, syncSince, member, MaxUnsyncedPosts)
	slices.Reverse(posts)
	return posts, err
}

// UnsyncedCount is how many posts Unsynced would return.
func (r *RoomPostRepo) UnsyncedCount(ctx context.Context, roomID int64, member []byte, syncSince int64) (int, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM room_posts `+unsynced+`)`,
		roomID, syncSince, member, MaxUnsyncedPosts).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting unsynced room posts: %w", err)
	}
	return n, nil
}

// NewestPostTimestamp is the newest the room ever used, 0 when it has had no posts; deleting the post does not lower it.
func (r *RoomPostRepo) NewestPostTimestamp(ctx context.Context, roomID int64) (int64, error) {
	var ts int64
	if err := r.db.QueryRowContext(ctx, `
		SELECT max(coalesce((SELECT last_post_timestamp FROM rooms WHERE id = ?1), 0),
			coalesce((SELECT max(post_timestamp) FROM room_posts WHERE room_id = ?1), 0))`, roomID).Scan(&ts); err != nil {
		return 0, fmt.Errorf("getting newest room post time: %w", err)
	}
	return ts, nil
}

// Summary is how many posts the room keeps and when the newest came in, zero when there is none.
func (r *RoomPostRepo) Summary(ctx context.Context, roomID int64) (n int, last time.Time, err error) {
	if err = r.db.QueryRowContext(ctx, `SELECT count(*) FROM room_posts WHERE room_id = ?`, roomID).Scan(&n); err != nil {
		return 0, time.Time{}, fmt.Errorf("counting room posts: %w", err)
	}
	if n == 0 {
		return 0, time.Time{}, nil
	}
	newest, err := r.ListBefore(ctx, roomID, math.MaxInt64, 1)
	if err != nil || len(newest) == 0 {
		return n, time.Time{}, err
	}
	return n, newest[0].ReceivedAt, nil
}

// Delete reports false when the room has no such post.
func (r *RoomPostRepo) Delete(ctx context.Context, roomID, id int64) (bool, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM room_posts WHERE room_id = ? AND id = ?`, roomID, id)
	if err != nil {
		return false, fmt.Errorf("deleting room post: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
