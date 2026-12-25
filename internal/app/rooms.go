package app

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/OwlShack/meshcore-go/node"

	"github.com/OwlShack/OwlShack/internal/api"
	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/modem"
	"github.com/OwlShack/OwlShack/internal/node/room"
	"github.com/OwlShack/OwlShack/internal/node/server"
	"github.com/OwlShack/OwlShack/internal/store"
)

// hostedRooms is one generation's rooms: those running, and why each of the others is not, both by room id. It is never changed once made, as a request may be reading it.
type hostedRooms struct {
	running  map[int64]*room.Room
	problems map[int64]roomProblem
}

type roomProblem struct{ name, why string }

func (h hostedRooms) stop() {
	for _, r := range h.running {
		r.Stop()
	}
}

// any is one running room, the lowest id, or nil.
func (h hostedRooms) any() *room.Room {
	var out *room.Room
	for id, r := range h.running {
		if out == nil || id < out.ID() {
			out = r
		}
	}
	return out
}

// roomDeps is what a room needs from the radio generation it runs on.
type roomDeps struct {
	mux    *node.RadioMux
	db     *store.Store
	hub    *api.Hub
	stats  modem.StatsProvider
	reload func() error
}

// effectiveRoomConfigs resolves inherited settings into each block by id, so a change to a global default shows in the reload diff.
func effectiveRoomConfigs(cfg *config.Config) map[int64]config.RoomConfig {
	out := map[int64]config.RoomConfig{}
	if cfg == nil {
		return out
	}
	for _, r := range cfg.Rooms {
		if r.PathHashSize == nil {
			v := cfg.PathHashSizeOr()
			r.PathHashSize = &v
		}
		r.AdvertInterval, r.FloodAdvertInterval = new(r.AdvertIntervalOr()), new(r.FloodAdvertIntervalOr())
		r.MultiAcks, r.KeepPosts = new(r.MultiAcksOr()), new(r.KeepPostsOr())
		out[r.ID] = r
	}
	return out
}

// reloadRooms matches rooms by id: an unchanged one keeps running, a region-only change applies live, and one that cannot start is reported rather than failing the others.
func reloadRooms(ctx context.Context, oldCfg, newCfg *config.Config, cur hostedRooms, d roomDeps) hostedRooms {
	was, want := effectiveRoomConfigs(oldCfg), effectiveRoomConfigs(newCfg)
	next := hostedRooms{running: map[int64]*room.Room{}, problems: map[int64]roomProblem{}}
	// All stopped before any starts, so two rooms can swap keys.
	for id, r := range cur.running {
		block, wanted := want[id]
		old, known := was[id]
		switch {
		case wanted && known && reflect.DeepEqual(old, block):
			next.running[id] = r
		case wanted && known && onlyRoomRegionsDiffer(old, block):
			r.ApplyRegions(block.Regions, block.FloodScope, block.HomeRegion)
			next.running[id] = r
		default:
			r.Stop()
		}
	}
	drained := false
	for _, cfg := range newCfg.Rooms {
		block := want[cfg.ID]
		if next.running[block.ID] != nil {
			continue
		}
		if !drained {
			d.db.WriteSync(func() {}) // a stopped room's last member writes, which its successor loads
			drained = true
		}
		r, err := startRoom(ctx, block, d)
		if err != nil {
			slog.Error("room not started", "room", block.Name, "error", err)
			next.problems[block.ID] = roomProblem{block.Name, err.Error()}
			continue
		}
		next.running[block.ID] = r
		slog.Info("started room", "room", block.Name)
	}
	return next
}

func startRoom(ctx context.Context, block config.RoomConfig, d roomDeps) (*room.Room, error) {
	r, err := room.New(block, d.mux, d.db, d.hub, room.Hooks{
		Reconfigure: roomReconfigurer(d.db, d.reload, block.ID),
		BoardStats:  boardStats(d.stats),
	})
	if err != nil {
		return nil, err
	}
	if err := r.Start(ctx); err != nil {
		r.Stop()
		return nil, err
	}
	return r, nil
}

// onlyRoomRegionsDiffer reports the differences ApplyRegions takes in place.
func onlyRoomRegionsDiffer(a, b config.RoomConfig) bool {
	for _, c := range []*config.RoomConfig{&a, &b} {
		c.Regions, c.FloodScope, c.HomeRegion = nil, "", ""
	}
	return reflect.DeepEqual(a, b)
}

// roomReconfigurer applies an over-mesh CLI change; the room calls it off its dispatch path, as the reload may restart it.
func roomReconfigurer(db *store.Store, reload func() error, id int64) func(func(*config.RoomConfig)) error {
	return func(mutate func(*config.RoomConfig)) error {
		ctx := context.Background()
		return writeConfigTx(ctx, db, reload, func(rows *configRows) error {
			cfg := assembleFromRows(rows)
			i := slices.IndexFunc(cfg.Rooms, func(r config.RoomConfig) bool { return r.ID == id })
			if i < 0 {
				return errNoRoom(id)
			}
			mutate(&cfg.Rooms[i])
			if err := cfg.Validate(); err != nil {
				return err
			}
			row := roomToStore(cfg.Rooms[i])
			return db.Rooms.Update(ctx, &row)
		})
	}
}

func errNoRoom(id int64) error {
	return api.Failed(http.StatusNotFound, fmt.Errorf("no room with id %d", id))
}

// --- config ---

func (b *backend) RoomConfigs(ctx context.Context) ([]store.Room, error) {
	rows, err := b.db.Rooms.List(ctx)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		c := config.RoomConfig{AdvertInterval: rows[i].AdvertInterval, FloodAdvertInterval: rows[i].FloodAdvertInterval, MultiAcks: rows[i].MultiAcks}
		rows[i].AdvertInterval, rows[i].FloodAdvertInterval, rows[i].MultiAcks = new(c.AdvertIntervalOr()), new(c.FloodAdvertIntervalOr()), new(c.MultiAcksOr())
	}
	return rows, nil
}

func (b *backend) CreateRoom(ctx context.Context, in api.RoomCreateInput) (int64, error) {
	row := store.Room{
		Name: in.Name, AdminPassword: in.AdminPassword, GuestPassword: in.GuestPassword, AllowReadOnly: in.AllowReadOnly,
		KeepPosts: config.DefaultKeepPosts, Regions: []store.RepeaterRegion{{Name: config.WildcardRegion}}, FloodScope: string(config.ScopeEverywhere),
	}
	if in.PrivateKey != nil {
		if *in.PrivateKey == "" {
			return 0, api.Invalid(errors.New("private key cannot be blank: leave it out to have one made"))
		}
		row.PrivateKey = *in.PrivateKey
	} else {
		key, err := config.GenerateSeedHex()
		if err != nil {
			return 0, err
		}
		row.PrivateKey = key
	}
	err := b.configMutate(ctx,
		func(rows *configRows) error {
			var err error
			if row.PubKey, err = config.PubKeyHexFromSeed(row.PrivateKey); err != nil {
				return api.Invalid(err)
			}
			rows.rooms = append(rows.rooms, row)
			return nil
		},
		func(st *store.Store) error { return st.Rooms.Create(ctx, &row) },
	)
	return row.ID, err
}

// mutateRoom applies a partial change through one validated, reloaded write.
func (b *backend) mutateRoom(ctx context.Context, id int64, mutate func(*store.Room) error) error {
	var row store.Room
	return b.configMutate(ctx,
		func(rows *configRows) error {
			i := slices.IndexFunc(rows.rooms, func(r store.Room) bool { return r.ID == id })
			if i < 0 {
				return errNoRoom(id)
			}
			row = rows.rooms[i]
			if err := mutate(&row); err != nil {
				return err
			}
			rows.rooms[i] = row
			return nil
		},
		func(st *store.Store) error { return st.Rooms.Update(ctx, &row) },
	)
}

func (b *backend) UpdateRoom(ctx context.Context, id int64, in api.RoomInput) error {
	if in.AdminPassword != nil && strings.TrimSpace(*in.AdminPassword) == "" {
		return api.Invalid(errors.New("admin password cannot be blank: send null to keep the current one"))
	}
	if in.PrivateKey != nil && *in.PrivateKey == "" {
		return api.Invalid(errors.New("private key cannot be blank: send null to keep the current one"))
	}
	return b.mutateRoom(ctx, id, func(r *store.Room) error {
		r.Name, r.Latitude, r.Longitude, r.OwnerInfo = in.Name, in.Latitude, in.Longitude, in.OwnerInfo
		r.AdvertInterval, r.FloodAdvertInterval = in.AdvertInterval, in.FloodAdvertInterval
		r.PathHashSize, r.MultiAcks = in.PathHashSize, in.MultiAcks
		r.AllowReadOnly, r.KeepPosts = in.AllowReadOnly, *or(in.KeepPosts, new(config.DefaultKeepPosts))
		r.AdminPassword = keepSecret(in.AdminPassword, r.AdminPassword)
		r.GuestPassword = keepSecret(in.GuestPassword, r.GuestPassword)
		if in.PrivateKey != nil {
			pub, err := config.PubKeyHexFromSeed(*in.PrivateKey)
			if err != nil {
				return api.Invalid(err)
			}
			r.PrivateKey, r.PubKey = *in.PrivateKey, pub
		}
		return nil
	})
}

func (b *backend) SetRoomRegions(ctx context.Context, id int64, in api.RoomRegionsInput) error {
	if err := config.RequireScope(in.FloodScope, false); err != nil {
		return err
	}
	if in.HomeRegion == "" {
		return api.Invalid(errors.New(`homeRegion is required: "*" for none`))
	}
	regions := make([]store.RepeaterRegion, 0, len(in.Regions))
	for _, rg := range in.Regions {
		if rg.Parent == nil || rg.DenyFlood == nil {
			return api.Invalid(fmt.Errorf("region %q needs both parent and denyFlood", rg.Name))
		}
		if (*rg.Parent == "") != (rg.Name == config.WildcardRegion) {
			return api.Invalid(fmt.Errorf(`region %q: only "*" itself has no parent; use "*" for the top`, rg.Name))
		}
		regions = append(regions, store.RepeaterRegion{Name: rg.Name, Parent: *rg.Parent, DenyFlood: *rg.DenyFlood})
	}
	for i := range regions {
		if regions[i].Name != config.WildcardRegion {
			regions[i].Parent = storedRegionName(regions, regions[i].Parent)
		}
	}
	home := ""
	if in.HomeRegion != config.WildcardRegion {
		home = storedRegionName(regions, in.HomeRegion)
	}
	return b.mutateRoom(ctx, id, func(r *store.Room) error {
		r.Regions, r.HomeRegion, r.FloodScope = regions, home, in.FloodScope
		return nil
	})
}

func (b *backend) DeleteRoom(ctx context.Context, id int64) error {
	return b.configMutate(ctx,
		func(rows *configRows) error {
			if !slices.ContainsFunc(rows.rooms, func(r store.Room) bool { return r.ID == id }) {
				return errNoRoom(id)
			}
			rows.rooms = filterOut(rows.rooms, func(r store.Room) bool { return r.ID == id })
			return nil
		},
		func(st *store.Store) error { return st.Rooms.Delete(ctx, id) },
	)
}

// --- runtime ---

// storedRoom is the room's row, or a 404.
func (b *backend) storedRoom(ctx context.Context, id int64) (*store.Room, error) {
	r, err := b.db.Rooms.Get(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoRoom(id)
	}
	return r, err
}

func (b *backend) roomProblem(id int64) string {
	switch p := b.rooms.problems[id]; {
	case b.stats == nil:
		return "the radio is not connected"
	case p.why != "":
		return p.why
	}
	return "it is still starting"
}

// runningRoom is the live room, a 404 for one that does not exist and a 409 for one not running.
func (b *backend) runningRoom(ctx context.Context, id int64) (*room.Room, error) {
	if _, err := b.storedRoom(ctx, id); err != nil {
		return nil, err
	}
	if r := b.rooms.running[id]; r != nil {
		return r, nil
	}
	return nil, api.Failed(http.StatusConflict, fmt.Errorf("the room is not running: %s", b.roomProblem(id)))
}

func (b *backend) Rooms(ctx context.Context) ([]api.RoomStatus, error) {
	rows, err := b.db.Rooms.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]api.RoomStatus, 0, len(rows))
	for _, row := range rows {
		st := api.RoomStatus{ID: row.ID, Name: row.Name, PubKey: row.PubKey}
		posts, last, err := b.db.RoomPosts.Summary(ctx, row.ID)
		if err != nil {
			return nil, err
		}
		st.Posts = posts
		if !last.IsZero() {
			at := last.UTC().Format(time.RFC3339)
			st.LastPostAt = &at
		}
		if r := b.rooms.running[row.ID]; r != nil {
			st.Running, st.Members = true, len(r.Clients())
			st.PostsReceived, st.PostsPushed = r.Stats()
			c := r.Counters()
			st.UptimeSecs, st.PacketsReceived = c.UptimeSecs, c.Received
			st.FloodTx, st.DirectTx, st.FloodRx, st.DirectRx = c.SentFlood, c.SentDirect, c.Route.FloodReceived, c.Route.DirectReceived
			st.RxAirSecs, st.TxAirSecs = c.RxAirSecs, c.TxAirSecs
			st.LastSNR, st.LastRSSI, st.NoiseFloor, st.BatteryMV = c.LastSNR, c.LastRSSI, c.NoiseFloor, c.BatteryMV
		} else {
			st.Problem = b.roomProblem(row.ID)
			members, err := b.db.RoomMembers.List(ctx, row.ID)
			if err != nil {
				return nil, err
			}
			st.Members = len(members)
		}
		out = append(out, st)
	}
	return out, nil
}

// roomKey is the room's public key, zero when the row holds none.
func roomKey(r *store.Room) (key [32]byte) {
	_, _ = hex.Decode(key[:], []byte(r.PubKey))
	return key
}

func (b *backend) RoomPosts(ctx context.Context, id, before int64, limit int) ([]api.RoomPost, error) {
	row, err := b.storedRoom(ctx, id)
	if err != nil {
		return nil, err
	}
	posts, err := b.db.RoomPosts.ListBefore(ctx, id, before, limit)
	if err != nil {
		return nil, err
	}
	out := make([]api.RoomPost, 0, len(posts))
	for _, p := range posts {
		out = append(out, room.PostInfo(b.db, p, row.Name, roomKey(row)))
	}
	return out, nil
}

func (b *backend) PostToRoom(ctx context.Context, id int64, text string) (api.RoomPost, error) {
	r, err := b.runningRoom(ctx, id)
	if err != nil {
		return api.RoomPost{}, err
	}
	p, err := r.Post(text)
	if errors.Is(err, room.ErrBadPost) {
		return api.RoomPost{}, api.Invalid(err)
	}
	if err != nil {
		return api.RoomPost{}, err
	}
	return room.PostInfo(b.db, p, r.Name(), r.Node().Identity().PublicKey()), nil
}

func (b *backend) DeleteRoomPost(ctx context.Context, id, postID int64) error {
	var deleted bool
	var err error
	b.db.WriteSync(func() { deleted, err = b.db.RoomPosts.Delete(ctx, id, postID) })
	if err == nil && !deleted {
		return api.Failed(http.StatusNotFound, fmt.Errorf("room %d has no post %d", id, postID))
	}
	return err
}

func (b *backend) RoomMembers(ctx context.Context, id int64) ([]api.RoomMember, error) {
	if _, err := b.storedRoom(ctx, id); err != nil {
		return nil, err
	}
	if r := b.rooms.running[id]; r != nil {
		return r.Members(), nil
	}
	rows, err := b.db.RoomMembers.List(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]api.RoomMember, 0, len(rows))
	for _, m := range rows {
		unsynced, err := b.db.RoomPosts.UnsyncedCount(ctx, id, m.PubKey, m.SyncSince)
		if err != nil {
			return nil, err
		}
		out = append(out, api.RoomMember{
			PubKey: hex.EncodeToString(m.PubKey), Name: server.PeerName(b.db, [32]byte(m.PubKey)), Permission: m.Permissions, Saved: true,
			LastSeen: m.LastSeen.Unix(), SyncSince: m.SyncSince, Unsynced: unsynced, Delivery: room.DeliveryNotHeard,
		})
	}
	slices.SortStableFunc(out, func(a, b api.RoomMember) int { return cmp.Compare(b.LastSeen, a.LastSeen) })
	return out, nil
}

func (b *backend) SetRoomMember(ctx context.Context, id int64, pubkey string, permission int) error {
	r, err := b.runningRoom(ctx, id)
	if err != nil {
		return err
	}
	key, err := hex.DecodeString(pubkey)
	if err != nil || len(key) != 32 {
		return api.Invalid(errors.New("the member's full public key is needed"))
	}
	if _, ok := r.Client([32]byte(key)); !ok {
		return api.Failed(http.StatusNotFound, errors.New("the room has no such member"))
	}
	if err := r.SetACL(pubkey, permission); err != nil {
		return api.Invalid(err)
	}
	return nil
}

func (b *backend) RemoveRoomMember(ctx context.Context, id int64, pubkey string) error {
	r, err := b.runningRoom(ctx, id)
	if err != nil {
		return err
	}
	if err := r.RevokeACL(pubkey); err != nil {
		return api.Failed(http.StatusNotFound, errors.New("the room has no such member"))
	}
	return nil
}

func (b *backend) AdvertiseRoom(ctx context.Context, id int64, flood bool) error {
	r, err := b.runningRoom(ctx, id)
	if err != nil {
		return err
	}
	return sendErr(r.SendAdvert(flood))
}

func (b *backend) ClearRoomStats(ctx context.Context, id int64) error {
	r, err := b.runningRoom(ctx, id)
	if err != nil {
		return err
	}
	r.ClearStats()
	return nil
}
