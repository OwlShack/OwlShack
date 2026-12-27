// Package room is the room server personality we run: a bulletin board on top of the shared server, whose posts are pushed to each member in turn until acknowledged.
package room

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/node"

	"github.com/OwlShack/OwlShack/internal/api"
	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/node/server"
	"github.com/OwlShack/OwlShack/internal/store"
)

const firmwareVerLevel = 1 // simple_room_server's FIRMWARE_VER_LEVEL

// maxPeers bounds a table the room has no use for: its clients are in the ACL, and peers are read from the store.
const maxPeers = 1

type Room struct {
	*server.Server

	id    int64
	log   *slog.Logger
	store *store.Store
	hub   *api.Hub
	now   func() time.Time

	cfgMu sync.Mutex
	cfg   config.RoomConfig

	// postMu orders post timestamps; it is never held over a database write, or a slow disk would stall reception.
	postMu   sync.Mutex
	lastPost uint32

	posted atomic.Uint64
	pushed atomic.Uint64

	push pushState
	wake chan struct{}

	reconfigure func(mutate func(*config.RoomConfig)) error
}

// Hooks are the app-provided callbacks the room can't build itself.
type Hooks struct {
	// Reconfigure persists, validates and reloads a config change; nil disables config writes.
	Reconfigure func(mutate func(*config.RoomConfig)) error
	// BoardStats is the shared modem's readings, read per reply; nil leaves those fields 0.
	BoardStats func() server.DeviceStats
}

// New loads the members and joins the mux. The writer queue must hold no write of an earlier instance of this room, or it is loaded without them.
func New(cfg config.RoomConfig, mux *node.RadioMux, st *store.Store, hub *api.Hub, hooks Hooks) (*Room, error) {
	return newRoom(cfg, func() node.MuxRadio { return mux.NewRadio(node.WithSiblingPackets()) }, st, hub, hooks)
}

// newRoom asks for its radio only once nothing can fail, as one left on the mux would never be removed.
func newRoom(cfg config.RoomConfig, newRadio func() node.MuxRadio, st *store.Store, hub *api.Hub, hooks Hooks) (*Room, error) {
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		return nil, fmt.Errorf("room name is required")
	}
	if cfg.PrivateKey == "" {
		return nil, fmt.Errorf("the room has no private key")
	}
	id, err := config.LocalIdentityFromHex(cfg.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("room identity: %w", err)
	}
	log := slog.Default().With("component", "room", "id", cfg.ID, "name", name)
	r := &Room{
		id: cfg.ID, log: log, store: st, hub: hub, now: time.Now,
		cfg: cfg, wake: make(chan struct{}, 1), reconfigure: hooks.Reconfigure,
	}
	r.push.members = map[[32]byte]*member{}
	r.push.gen = 1
	newest, err := st.RoomPosts.NewestPostTimestamp(context.Background(), cfg.ID)
	if err != nil {
		return nil, err
	}
	r.lastPost = uint32(newest)
	acl, err := r.loadMembers()
	if err != nil {
		return nil, err
	}

	radio := newRadio()
	opts := server.Options{
		Log:               log,
		Store:             st,
		ACL:               acl,
		Role:              "room_server",
		AdvertType:        "ROOM",
		FirmwareLevel:     firmwareVerLevel,
		Settings:          r.settings,
		RoomLogin:         true,
		Authorise:         r.authorise,
		LoginReply:        loginReply,
		OnLogin:           r.onLogin,
		OnRequest:         r.onRequest,
		EqualReqTimestamp: true,
		OnText:            r.onText,
		OnPath:            r.onPath,
		OnForget:          r.onForget,
		CLI:               r.cli,
		BoardStats:        hooks.BoardStats,
	}
	if hooks.Reconfigure != nil {
		opts.Reconfigure = func(mutate func(*server.Settings)) error {
			return hooks.Reconfigure(func(c *config.RoomConfig) { mutateSettings(c, mutate) })
		}
	}
	r.Server = server.New(opts, radio)

	named, wildcardFlags := server.MeshRegions(cfg.Regions)
	nodeOpts := []node.Option{
		node.WithMaxPeers(maxPeers),
		node.WithErrorHandler(func(err error) { log.Error("node error", "error", err) }),
		node.WithoutReciprocalPath(),
	}
	if len(named) > 0 {
		nodeOpts = append(nodeOpts, node.WithRegions(named...))
	}
	n := node.New(id, radio, nodeOpts...) // no allowForward handler: a room never relays
	n.Regions().SetWildcardFlags(wildcardFlags)
	r.Attach(n, radio)
	n.OnPacket(meshcore.PayloadTypeAdvert, r.handleAdvert)
	return r, nil
}

func (r *Room) ID() int64 { return r.id }

func (r *Room) Start(ctx context.Context) error {
	if err := r.Server.Start(ctx); err != nil {
		return err
	}
	go r.pushLoop(r.Context())
	return nil
}

func (r *Room) handleAdvert(pkt *meshcore.Packet) {
	adv, err := meshcore.AdvertFromBytes(pkt.Payload)
	if err != nil || !adv.Verify() || adv.PublicKey.PublicKey() == r.Node().Identity().PublicKey() {
		return
	}
	r.RecordPeer(pkt, adv, r.hub)
}

func (r *Room) config() config.RoomConfig {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	return r.cfg
}

// settings is the shared part of the config with its defaults resolved.
func (r *Room) settings() server.Settings {
	cfg := r.config()
	s := sharedSettings(&cfg)
	advert, flood, hash, acks := cfg.AdvertIntervalOr(), cfg.FloodAdvertIntervalOr(), cfg.PathHashSizeOr(), cfg.MultiAcksOr()
	s.AdvertInterval, s.FloodAdvertInterval, s.PathHashSize, s.MultiAcks = &advert, &flood, &hash, &acks
	return s
}

func sharedSettings(c *config.RoomConfig) server.Settings {
	return server.Settings{
		Name: c.Name, Latitude: c.Latitude, Longitude: c.Longitude, OwnerInfo: c.OwnerInfo,
		AdminPassword: c.AdminPassword, GuestPassword: c.GuestPassword,
		AdvertInterval: c.AdvertInterval, FloodAdvertInterval: c.FloodAdvertInterval,
		PathHashSize: c.PathHashSize, MultiAcks: c.MultiAcks,
		Regions: c.Regions, HomeRegion: c.HomeRegion, FloodScope: c.FloodScope,
	}
}

func mutateSettings(c *config.RoomConfig, mutate func(*server.Settings)) {
	s := sharedSettings(c)
	mutate(&s)
	c.Name, c.Latitude, c.Longitude, c.OwnerInfo = s.Name, s.Latitude, s.Longitude, s.OwnerInfo
	c.AdminPassword, c.GuestPassword = s.AdminPassword, s.GuestPassword
	c.AdvertInterval, c.FloodAdvertInterval = s.AdvertInterval, s.FloodAdvertInterval
	c.PathHashSize, c.MultiAcks = s.PathHashSize, s.MultiAcks
	c.Regions, c.HomeRegion, c.FloodScope = s.Regions, s.HomeRegion, s.FloodScope
}

// authorise is simple_room_server's onAnonDataRecv: any other password reads only where that is allowed.
func (r *Room) authorise(password string) (server.Grant, bool) {
	cfg := r.config()
	switch {
	case password == cfg.AdminPassword:
		return server.Grant{Permissions: server.PermAdmin}, true
	case password == cfg.GuestPassword:
		return server.Grant{Permissions: server.PermReadWrite}, true
	case cfg.AllowReadOnly:
		return server.Grant{Permissions: server.PermGuest}, true
	}
	return server.Grant{}, false
}

func loginReply(reply *meshcore.LoginReply) {
	if reply.Permissions == 0 {
		reply.Admin = 2
	}
}

// ApplyRegions updates regions in place, so a region-only edit doesn't restart the room and leave its members waiting to be heard again.
func (r *Room) ApplyRegions(regions []config.RepeaterRegion, scope config.FloodScope, homeRegion string) {
	r.UpdateRegions(regions)

	r.cfgMu.Lock()
	r.cfg.Regions, r.cfg.FloodScope, r.cfg.HomeRegion = regions, scope, homeRegion
	r.cfgMu.Unlock()
}

// Stats are the room's own counters since it started, as its STATUS reply counts them.
func (r *Room) Stats() (posted, pushed uint64) { return r.posted.Load(), r.pushed.Load() }

func (r *Room) broadcast(event any) {
	if r.hub != nil {
		r.hub.Broadcast("rooms", event)
	}
}

func (r *Room) membersChanged() {
	r.broadcast(api.RoomMembersEvent{Action: "members", RoomID: r.id})
}
