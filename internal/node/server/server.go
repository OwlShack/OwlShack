// Package server is what a firmware server node (simple_repeater, simple_room_server) does for its clients over the mesh: logins and their ACL, requests, the admin CLI, regions and self-adverts. A personality fills in the rest through Options.
package server

import (
	"context"
	"encoding/hex"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/node"

	"github.com/OwlShack/OwlShack/internal/sensor"
	"github.com/OwlShack/OwlShack/internal/store"
)

// Options are what a personality supplies; every hook but Settings and Authorise may be nil.
type Options struct {
	Log   *slog.Logger
	Store *store.Store // radio settings and peer names; nil has neither
	ACL   ACLStore     // nil keeps the ACL in memory only

	Role          string // the CLI's `get role`
	AdvertType    string // the type in our adverts, e.g. "REPEATER"
	FirmwareLevel byte   // FIRMWARE_VER_LEVEL in the login reply

	// Settings is a snapshot with every default resolved; only the location may be nil.
	Settings func() Settings
	// Reconfigure persists, validates and applies a change to the stored settings, where nil means default; it may restart the node, so it is never called on the dispatch path. nil disables config writes.
	Reconfigure func(mutate func(*Settings)) error

	// RoomLogin reads [sync_since:4] ahead of the password and treats every anon request as a login.
	RoomLogin bool
	// Authorise says what a password is worth, a blank one only from a client we don't know; false answers nothing.
	Authorise func(password string) (Grant, bool)
	// LoginReply fills in the personality's reply for these permissions; FirmwareLevel and Permissions are already set.
	LoginReply func(reply *meshcore.LoginReply)
	// OnLogin runs before the reply is sent; reauth is a blank-password login, which leaves the client's state alone.
	OnLogin func(client Client, login meshcore.LoginRequest, reauth bool)
	// OnAnonRequest gets an anon request that is not a login.
	OnAnonRequest func(r AnonRequest)
	// OnRequest answers a REQ with everything after the reflected tag; false or an empty body sends nothing.
	OnRequest func(r Request) (body []byte, ok bool)
	// EqualReqTimestamp accepts a REQ whose timestamp equals the last one, as a room server does and a repeater doesn't.
	EqualReqTimestamp bool
	// OnText sees every accepted text from any role before the CLI does; with none, only an admin's text is read at all.
	OnText func(m Text) (handled bool)
	// OnPath sees what a client's PATH packet carried besides the route, already learned.
	OnPath func(client Client, extraType byte, extra []byte)
	// OnForget runs once a client has left the ACL, revoked or making room for another, outside the ACL lock.
	OnForget func(pub [32]byte)
	// CLI gets each command before the shared ones, trimmed and without its correlation prefix.
	CLI func(cmd string) (reply string, handled bool)
	// ClearStats resets the personality's own counters after the shared ones.
	ClearStats func()

	// BoardStats is the shared modem's readings as it vouches for them now, read per reply so it must not query the board; nil leaves those fields 0.
	BoardStats func() DeviceStats
	// Telemetry is the operator's channel map and the readings behind it; nil publishes no sensors.
	Telemetry func() ([]sensor.ChannelEntry, []sensor.Status)
}

// DeviceStats are the shared modem's board readings for STATUS and telemetry replies; a false Have flag means no reading, never 0.
type DeviceStats struct {
	NoiseFloor     int16
	HaveNoiseFloor bool
	BatteryMV      uint16
	HaveBattery    bool
	MCUTempC       float64
	HaveMCUTemp    bool
}

type Server struct {
	opts Options
	log  *slog.Logger
	node *node.Node

	startedAt time.Time
	recvCount atomic.Uint64 // raw packets received (radio raw handler)

	// TX counters; RX / dup counters come from the router, rebased at `clear stats` via statsBase.
	sentFlood  atomic.Uint64
	sentDirect atomic.Uint64
	routeStats func() node.RouteStats
	statsBase  node.RouteStats

	// Last heard signal and accumulated airtime; airtime is the radio's estimate, nil while its params are unknown.
	lastRSSI    atomic.Int32
	lastSNRx4   atomic.Int32
	haveSignal  atomic.Bool
	rxAirtimeMs atomic.Uint64
	txAirtimeMs atomic.Uint64
	airtime     func(packetLen int) uint32
	logging     atomic.Bool // `log start/stop`: per-packet trace to the bot log

	// routes caches each client's return path; an unknown client gets a flooded reply, so a restart just relearns.
	routes struct {
		sync.Mutex
		m map[[32]byte]clientRoute
	}

	acl  aclCache
	subs subscriptions

	replyEcho replyEchoGuard
	errFlags  atomic.Uint32 // the STATUS reply's err_events bits, cleared by `clear stats`

	regionLoad *regionLoad // non-nil between `region load` and the blank line ending it; guarded by mu

	mu     sync.Mutex
	cancel context.CancelFunc
	runCtx context.Context
}

// New loads the ACL; radio is only asked for its airtime, and Attach puts the server on a node.
func New(opts Options, radio any) *Server {
	s := &Server{opts: opts, log: opts.Log}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	s.routes.m = make(map[[32]byte]clientRoute)
	s.acl.m = make(map[[32]byte]*Client)
	s.subs.m = make(map[[32]byte]*subscription)
	if src, ok := radio.(node.AirtimeSource); ok {
		s.airtime = src.EstAirtime
	}
	s.aclLoad()
	return s
}

// Attach takes over the node's client traffic: logins, requests, texts and paths.
func (s *Server) Attach(n *node.Node, radio node.MuxRadio) {
	s.SetNode(n)
	radio.SetRawDataHandler(s.countRx)
	n.OnPacket(meshcore.PayloadTypeAnonReq, s.HandleAnonReq)
	n.OnPacket(meshcore.PayloadTypeReq, s.HandleReq)
	n.OnPacket(meshcore.PayloadTypeTxtMsg, s.HandleText)
	n.OnPacket(meshcore.PayloadTypePath, s.HandlePath)
}

// SetNode is Attach without the handlers.
func (s *Server) SetNode(n *node.Node) {
	s.node = n
	s.routeStats = n.RouteStats
}

// Node exposes the running node so callers that only need to send or observe packets do not have to be part of the personality.
func (s *Server) Node() *node.Node { return s.node }

func (s *Server) Settings() Settings { return s.opts.Settings() }

func (s *Server) Name() string { return s.Settings().Name }

func (s *Server) Start(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.cancel = cancel
	s.runCtx = ctx
	s.startedAt = time.Now()
	s.mu.Unlock()

	go s.advertLoop(ctx)
	go s.pushLoop(ctx)

	s.log.Info(s.opts.Role+" started", "pubkey", hex.EncodeToString(s.node.Identity().PublicKeyBytes()[:8]))
	return nil
}

func (s *Server) Stop() error {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	s.node.Stop()
	return nil
}

// Context ends with the node; it is Background before Start, as the radio handler is live from node.New.
func (s *Server) Context() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runCtx == nil {
		return context.Background()
	}
	return s.runCtx
}

// deviceStats is read per reply, never kept: the provider drops a reading once the board goes quiet, so a stale one can't go out.
func (s *Server) deviceStats() DeviceStats {
	if s.opts.BoardStats == nil {
		return DeviceStats{}
	}
	return s.opts.BoardStats()
}
