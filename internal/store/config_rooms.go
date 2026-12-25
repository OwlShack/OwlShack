package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// Room is a room server the bot runs; id is the stable key its members and posts hang off, everything else is mutable.
type Room struct {
	ID                  int64
	Name                string
	PrivateKey          string
	PubKey              string
	Latitude            *float64
	Longitude           *float64
	AdvertInterval      *int
	FloodAdvertInterval *int
	PathHashSize        *int
	MultiAcks           *int
	OwnerInfo           string
	AdminPassword       string
	GuestPassword       string // the room password; blank lets anyone post
	AllowReadOnly       bool
	KeepPosts           int // required, the newest this many posts are kept
	Regions             []RepeaterRegion
	HomeRegion          string
	FloodScope          string // "everywhere" or "region:<name>", one of its regions
}

type RoomRepo struct{ db *sql.DB }

const roomCols = `id, name, private_key, pubkey, latitude, longitude, advert_interval, flood_advert_interval, path_hash_size, multi_acks,
	owner_info, admin_password, guest_password, allow_read_only, keep_posts, regions, home_region, flood_scope`

func scanRoom(s interface{ Scan(...any) error }) (*Room, error) {
	var r Room
	var regions string
	if err := s.Scan(&r.ID, &r.Name, &r.PrivateKey, &r.PubKey, &r.Latitude, &r.Longitude, &r.AdvertInterval, &r.FloodAdvertInterval, &r.PathHashSize, &r.MultiAcks,
		&r.OwnerInfo, &r.AdminPassword, &r.GuestPassword, &r.AllowReadOnly, &r.KeepPosts, &regions, &r.HomeRegion, &r.FloodScope); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(regions), &r.Regions); err != nil {
		return nil, fmt.Errorf("decoding room regions: %w", err)
	}
	return &r, nil
}

// values are roomCols without the id.
func (r *Room) values() ([]any, error) {
	regions := r.Regions
	if regions == nil {
		regions = []RepeaterRegion{}
	}
	regionsJSON, err := json.Marshal(regions)
	if err != nil {
		return nil, fmt.Errorf("encoding room regions: %w", err)
	}
	return []any{r.Name, r.PrivateKey, r.PubKey, r.Latitude, r.Longitude, r.AdvertInterval, r.FloodAdvertInterval, r.PathHashSize, r.MultiAcks,
		r.OwnerInfo, r.AdminPassword, r.GuestPassword, r.AllowReadOnly, r.KeepPosts, string(regionsJSON), r.HomeRegion, cmp.Or(r.FloodScope, "everywhere")}, nil
}

func (r *RoomRepo) List(ctx context.Context) ([]Room, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+roomCols+` FROM rooms ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("querying rooms: %w", err)
	}
	defer rows.Close()
	var out []Room
	for rows.Next() {
		room, err := scanRoom(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning room row: %w", err)
		}
		out = append(out, *room)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating rooms: %w", err)
	}
	return out, nil
}

// Get returns a wrapped sql.ErrNoRows when there is no such room.
func (r *RoomRepo) Get(ctx context.Context, id int64) (*Room, error) {
	room, err := scanRoom(r.db.QueryRowContext(ctx, `SELECT `+roomCols+` FROM rooms WHERE id = ?`, id))
	if err != nil {
		return nil, fmt.Errorf("getting room: %w", err)
	}
	return room, nil
}

// Create inserts a room and sets room.ID to the new surrogate key.
func (r *RoomRepo) Create(ctx context.Context, room *Room) error {
	vals, err := room.values()
	if err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO rooms (name, private_key, pubkey, latitude, longitude, advert_interval, flood_advert_interval, path_hash_size, multi_acks,
			owner_info, admin_password, guest_password, allow_read_only, keep_posts, regions, home_region, flood_scope)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, vals...)
	if err != nil {
		return fmt.Errorf("inserting room: %w", err)
	}
	if room.ID, err = res.LastInsertId(); err != nil {
		return fmt.Errorf("reading inserted room id: %w", err)
	}
	return nil
}

// Update changes the row in place, as replacing it would cascade its members and posts away, then drops the posts a lower KeepPosts no longer keeps.
func (r *RoomRepo) Update(ctx context.Context, room *Room) error {
	vals, err := room.values()
	if err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("updating room: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		UPDATE rooms SET name=?, private_key=?, pubkey=?, latitude=?, longitude=?, advert_interval=?, flood_advert_interval=?, path_hash_size=?, multi_acks=?,
			owner_info=?, admin_password=?, guest_password=?, allow_read_only=?, keep_posts=?, regions=?, home_region=?, flood_scope=?
		WHERE id=?`, append(vals, room.ID)...); err != nil {
		return fmt.Errorf("updating room: %w", err)
	}
	if err := pruneRoomPosts(ctx, tx, room.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// Delete takes the room's members and posts with it.
func (r *RoomRepo) Delete(ctx context.Context, id int64) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM rooms WHERE id = ?`, id); err != nil {
		return fmt.Errorf("deleting room: %w", err)
	}
	return nil
}
