// Package repeater is the repeater personality we run: relay policy and neighbours on top of the shared server, with meshcore-go's router doing the forwarding.
package repeater

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OwlShack/meshcore-go/node"

	"github.com/OwlShack/OwlShack/internal/api"
	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/node/server"
	"github.com/OwlShack/OwlShack/internal/sensor"
	"github.com/OwlShack/OwlShack/internal/store"
)

const firmwareVerLevel = 2 // FIRMWARE_VER_LEVEL advertised in the login reply

// neighbor is a directly-heard zero-hop repeater (firmware NeighbourInfo), in memory only and lost on restart.
type neighbor struct {
	pubkey [32]byte
	name   string
	snr    float64
	heard  time.Time
}

type Repeater struct {
	*server.Server

	cfg   config.RepeaterConfig // guarded by mu
	mu    sync.Mutex
	log   *slog.Logger
	store *store.Store
	hub   *api.Hub

	fwdCount atomic.Uint64 // packets we relayed (allowForward returned true)

	// relayPeers is fixed for the node's life: a relay-policy save restarts it.
	relayPeers   []relayPeer
	hasDedupe    bool
	backupRelays atomic.Uint64 // floods relayed while a dedupe peer is set: the ones it missed

	sf uint8 // spreading factor, for the rx-delay packet score (0 = unknown)

	// reconfigure persists + validates + reloads a config change; nil disables config writes, and it restarts this node so it must stay off the dispatch path.
	reconfigure func(mutate func(*config.RepeaterConfig)) error

	// discover tracks an in-flight `discover.neighbors` request; responses matching the tag inside the window become neighbours.
	discover struct {
		sync.Mutex
		tag   uint32
		until time.Time
	}

	// Gate unauthenticated replies (firmware anon_limiter / discover_limiter) so a spammer can't turn us into a beacon.
	anonLimiter     *server.RateLimiter
	discoverLimiter *server.RateLimiter

	neighbors struct {
		sync.Mutex
		m map[[32]byte]*neighbor
	}
}

// Hooks are the app-provided callbacks the repeater can't build itself.
type Hooks struct {
	// Reconfigure persists + validates + reloads a config change; nil disables config writes.
	Reconfigure func(mutate func(*config.RepeaterConfig)) error
	// BoardStats is the shared modem's readings as it vouches for them now, read per reply so it must not query the board; nil leaves those fields 0.
	BoardStats func() server.DeviceStats
	// Telemetry is the operator's channel map and the readings behind it; nil publishes no sensors.
	Telemetry func() ([]sensor.ChannelEntry, []sensor.Status)
}

func NewRepeater(cfg config.RepeaterConfig, mux *node.RadioMux, st *store.Store, hub *api.Hub, hooks Hooks) (*Repeater, error) {
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		return nil, fmt.Errorf("repeater name is required")
	}

	id, err := config.LocalIdentityFromHex(cfg.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("repeater identity: %w", err)
	}

	radio := mux.NewRadio(node.WithSiblingPackets())
	log := slog.Default().With("component", "repeater", "name", name)
	r := newRepeater(cfg, log, radio, st, hub, hooks)

	opts := []node.Option{
		node.WithMaxPeers(100_000),
		node.WithErrorHandler(func(err error) { log.Error("node error", "error", err) }),
		node.WithFloodRelayDelay(r.floodRelayDelay),
		node.WithDirectRelayDelay(r.directRelayDelay),
		node.WithRxDelay(r.rxDelay),
		node.WithRxHold(r.rxHold),
		node.WithExtraAckTransmitCount(r.extraAcks),
		// A node with no allowForward handler never relays — this is what makes it a repeater.
		node.WithAllowForwardHandler(r.allowForward),
		// Firmware repeaters never answer a client's flood PATH with their own; the server learns the route.
		node.WithoutReciprocalPath(),
	}
	// Registering named scopes is what lets allowForward's FindFloodMatch relay their transport-flood packets.
	named, wildcardFlags := server.MeshRegions(cfg.Regions)
	if len(named) > 0 {
		opts = append(opts, node.WithRegions(named...))
	}
	n := node.New(id, radio, opts...)
	n.Regions().SetWildcardFlags(wildcardFlags)

	r.Attach(n, radio)
	r.registerHandlers()

	return r, nil
}

// newRepeater is the repeater before it has a node; radio is only asked for its airtime.
func newRepeater(cfg config.RepeaterConfig, log *slog.Logger, radio any, st *store.Store, hub *api.Hub, hooks Hooks) *Repeater {
	r := &Repeater{
		cfg:             cfg,
		log:             log,
		store:           st,
		hub:             hub,
		reconfigure:     hooks.Reconfigure,
		anonLimiter:     server.NewRateLimiter(4, 3*time.Minute), // firmware anon_limiter(4, 180)
		discoverLimiter: server.NewRateLimiter(4, 2*time.Minute), // firmware discover_limiter(4, 120)
	}
	r.neighbors.m = make(map[[32]byte]*neighbor)
	r.relayPeers, r.hasDedupe = parseRelayPeers(cfg.RelayPeers)

	opts := server.Options{
		Log:           log,
		Store:         st,
		Role:          "repeater",
		AdvertType:    "REPEATER",
		FirmwareLevel: firmwareVerLevel,
		Settings:      r.settings,
		Authorise:     r.authorise,
		OnAnonRequest: r.handleAnonSubReq,
		OnRequest:     r.buildReqResponse,
		CLI:           r.cli,
		ClearStats:    r.clearRelayStats,
		BoardStats:    hooks.BoardStats,
		Telemetry:     hooks.Telemetry,
	}
	if hooks.Reconfigure != nil {
		opts.Reconfigure = func(mutate func(*server.Settings)) error {
			return hooks.Reconfigure(func(c *config.RepeaterConfig) { mutateSettings(c, mutate) })
		}
	}
	if st != nil {
		r.sf = settingsSF(st)
		opts.ACL = aclStore{st: st, log: log}
	}
	r.Server = server.New(opts, radio)
	return r
}

// settingsSF returns 0 when the radio params aren't set.
func settingsSF(st *store.Store) uint8 {
	s, err := st.Settings.Get(context.Background())
	if err != nil || s.SF == nil {
		return 0
	}
	return uint8(*s.SF)
}

// settings is the shared part of the config with its defaults resolved.
func (r *Repeater) settings() server.Settings {
	cfg := r.cfgSnapshot()
	s := sharedSettings(&cfg)
	advert, flood, hash, acks := cfg.AdvertIntervalOr(), cfg.FloodAdvertIntervalOr(), cfg.PathHashSizeOr(), cfg.MultiAcksOr()
	s.AdvertInterval, s.FloodAdvertInterval, s.PathHashSize, s.MultiAcks = &advert, &flood, &hash, &acks
	return s
}

func sharedSettings(c *config.RepeaterConfig) server.Settings {
	return server.Settings{
		Name: c.Name, Latitude: c.Latitude, Longitude: c.Longitude, OwnerInfo: c.OwnerInfo,
		AdminPassword: c.AdminPassword, GuestPassword: c.GuestPassword, ReadOnlyPassword: c.ReadOnlyPassword,
		AdvertInterval: c.AdvertInterval, FloodAdvertInterval: c.FloodAdvertInterval,
		PathHashSize: c.PathHashSize, MultiAcks: c.MultiAcks,
		Regions: c.Regions, HomeRegion: c.HomeRegion, FloodScope: c.FloodScope,
	}
}

func mutateSettings(c *config.RepeaterConfig, mutate func(*server.Settings)) {
	s := sharedSettings(c)
	mutate(&s)
	c.Name, c.Latitude, c.Longitude, c.OwnerInfo = s.Name, s.Latitude, s.Longitude, s.OwnerInfo
	c.AdminPassword, c.GuestPassword, c.ReadOnlyPassword = s.AdminPassword, s.GuestPassword, s.ReadOnlyPassword
	c.AdvertInterval, c.FloodAdvertInterval = s.AdvertInterval, s.FloodAdvertInterval
	c.PathHashSize, c.MultiAcks = s.PathHashSize, s.MultiAcks
	c.Regions, c.HomeRegion, c.FloodScope = s.Regions, s.HomeRegion, s.FloodScope
}

// cfgSnapshot copies the config under the lock.
func (r *Repeater) cfgSnapshot() config.RepeaterConfig {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg
}

// authorise is simple_repeater's handleLoginReq: a blank guest password admits a blank login, but unlike there a blank admin password admits nobody.
func (r *Repeater) authorise(password string) (server.Grant, bool) {
	cfg := r.cfgSnapshot()
	switch {
	case cfg.AdminPassword != "" && password == cfg.AdminPassword:
		return server.Grant{Permissions: server.PermAdmin}, true
	case cfg.ReadOnlyPassword != "" && password == cfg.ReadOnlyPassword:
		return server.Grant{Permissions: server.PermReadOnly, Shared: true}, true
	case password == cfg.GuestPassword:
		return server.Grant{Permissions: server.PermGuest, Shared: true}, true
	}
	return server.Grant{}, false
}

// ApplyRegions updates regions in place so a region-only edit doesn't restart the node and wipe neighbours, routes and counters.
func (r *Repeater) ApplyRegions(regions []config.RepeaterRegion, scope config.FloodScope, homeRegion string) {
	r.UpdateRegions(regions)

	r.mu.Lock()
	r.cfg.Regions = regions
	r.cfg.FloodScope = scope
	r.cfg.HomeRegion = homeRegion
	r.mu.Unlock()
}

// aclStore keeps the ACL in repeater_acl.
type aclStore struct {
	st  *store.Store
	log *slog.Logger
}

func (a aclStore) Load() ([]server.Client, error) {
	rows, err := a.st.RepeaterACL.List(context.Background())
	if err != nil {
		return nil, err
	}
	var out []server.Client
	for _, e := range rows {
		pub, err := hex.DecodeString(e.PubKey)
		if err != nil || len(pub) != 32 {
			continue
		}
		out = append(out, server.Client{PubKey: [32]byte(pub), Permissions: e.Permissions, LastTimestamp: e.LastTimestamp, LastSeen: e.LastSeen})
	}
	return out, nil
}

func (a aclStore) Save(c server.Client) {
	e := store.RepeaterACLEntry{PubKey: hex.EncodeToString(c.PubKey[:]), Permissions: c.Permissions, LastTimestamp: c.LastTimestamp, LastSeen: c.LastSeen}
	a.st.WriteAsync(func() {
		if err := a.st.RepeaterACL.Upsert(context.Background(), &e); err != nil {
			a.log.Error("acl upsert failed", "error", err)
		}
	})
}

func (a aclStore) Delete(pub [32]byte) {
	a.st.WriteAsync(func() {
		if err := a.st.RepeaterACL.Delete(context.Background(), hex.EncodeToString(pub[:])); err != nil {
			a.log.Error("acl delete failed", "error", err)
		}
	})
}
