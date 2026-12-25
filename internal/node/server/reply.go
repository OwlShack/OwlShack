package server

import (
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/node"

	"github.com/OwlShack/OwlShack/internal/meshpath"
)

// ReplyDelay is the firmware's SERVER_RESPONSE_DELAY: hold the reply until the half-duplex requester is back in RX.
const ReplyDelay = 300 * time.Millisecond

// clientRoute is a learned return path to a client plus its per-hop hash width.
type clientRoute struct {
	path     []byte
	hashSize uint8
}

// HandlePath learns a client's return route from a PATH packet; no reciprocal path is sent, matching the firmware.
func (s *Server) HandlePath(pkt *meshcore.Packet) {
	p, err := meshcore.PathFromBytes(pkt.Payload)
	if err != nil || p.Destination != s.node.Identity().PublicKey()[0] {
		return
	}
	client, secret, ok := s.findClient(p.Source, p.VerifyMAC)
	if !ok {
		return // not one of our logged-in clients
	}
	pp, err := meshcore.ParsePathPayload(p.Decrypt(secret))
	if err != nil {
		return
	}
	pkt.MarkDoNotRetransmit()
	s.learnRoute(client.PubKey, pp.Path, pp.PathHashSize())
	s.touchClient(client.PubKey, nil)
	if s.opts.OnPath != nil {
		s.opts.OnPath(client, pp.ExtraType, pp.Extra)
	}
}

// Reply answers a flood request with a flooded PATH return and a direct one with a RESPONSE datagram, flooding when no route is cached.
func (s *Server) Reply(req *meshcore.Packet, clientPub [32]byte, secret, plaintext []byte) error {
	me := s.node.Identity().PublicKey()

	if req.IsRouteFlood() {
		s.learnFloodRoute(clientPub, req)

		// Refused past MAX_COMBINED_PATH, as the firmware's createPathReturn returns NULL (Mesh.cpp:452).
		inner, err := (&meshcore.PathPayload{PathLength: req.PathLength, Path: req.Path, ExtraType: meshcore.PayloadTypeResponse, Extra: plaintext}).ToBytes()
		if err != nil {
			return err
		}
		payload, err := EncryptPayload(secret, func(mac [2]byte, enc []byte) ([]byte, error) {
			return (&meshcore.Path{Destination: clientPub[0], Source: me[0], MAC: mac, EncryptedPayload: enc}).ToBytes()
		}, inner)
		if err != nil {
			return err
		}
		return s.sendFloodReply(&meshcore.Packet{
			Header:  meshcore.MakeHeader(meshcore.RouteTypeFlood, meshcore.PayloadTypePath, 0),
			Payload: payload,
		}, req, ReplyDelay)
	}

	payload, err := EncryptPayload(secret, func(mac [2]byte, enc []byte) ([]byte, error) {
		return (&meshcore.Response{Destination: clientPub[0], Source: me[0], MAC: mac, EncryptedPayload: enc}).ToBytes()
	}, plaintext)
	if err != nil {
		return err
	}
	return s.SendToClient(req, clientPub, meshcore.PayloadTypeResponse, payload, ReplyDelay)
}

// SendToClient goes direct along the client's learned route, else floods; req is the packet being answered, which lends the flood its scope and hash size.
func (s *Server) SendToClient(req *meshcore.Packet, clientPub [32]byte, payloadType byte, payload []byte, delay time.Duration) error {
	routeType, pathLen, path := s.route(clientPub)
	out := &meshcore.Packet{
		Header:     meshcore.MakeHeader(routeType, payloadType, 0),
		PathLength: pathLen,
		Path:       path,
		Payload:    payload,
	}
	if routeType == meshcore.RouteTypeFlood {
		return s.sendFloodReply(out, req, delay)
	}
	return s.SendPacket(out, nil, delay)
}

// PushToClient sends what no request asked for: direct along the client's learned route, else flooded in scope at our own path hash size.
func (s *Server) PushToClient(clientPub [32]byte, payloadType byte, payload []byte, scope *meshcore.Region, delay time.Duration) error {
	routeType, pathLen, path := s.route(clientPub)
	if routeType == meshcore.RouteTypeFlood {
		pathLen = meshcore.MakePathLen(uint8(*s.Settings().PathHashSize), 0)
	}
	return s.SendPacket(&meshcore.Packet{
		Header:     meshcore.MakeHeader(routeType, payloadType, 0),
		PathLength: pathLen,
		Path:       path,
		Payload:    payload,
	}, scope, delay)
}

// sendFloodReply ports MyMesh::sendFloodReply + chooseReplyScope: reuse the request's scope, else the default, else unscoped.
func (s *Server) sendFloodReply(out, req *meshcore.Packet, delay time.Duration) error {
	out.PathLength = meshcore.MakePathLen(req.PathHashSize(), 0)
	return s.SendPacket(out, s.replyScope(req), delay)
}

// SendPacket queues a packet we originate at the firmware's priority for it, counting it (and its airtime) first; scope applies to a flood.
func (s *Server) SendPacket(pkt *meshcore.Packet, scope *meshcore.Region, delay time.Duration) error {
	s.CountTx(pkt.IsRouteFlood())
	s.CountTxAirtime(pkt)
	return meshpath.Send(s.node, pkt, scope, delay)
}

// learnFloodRoute caches a flood request's accumulated path, reversed into send order.
func (s *Server) learnFloodRoute(clientPub [32]byte, pkt *meshcore.Packet) {
	s.learnRoute(clientPub, node.ReverseHops(pkt.Path, int(pkt.PathHashSize())), pkt.PathHashSize())
}

// learnRoute caches a client's return path, already in send order.
func (s *Server) learnRoute(clientPub [32]byte, path []byte, hashSize uint8) {
	cp := append([]byte(nil), path...)
	s.routes.Lock()
	s.routes.m[clientPub] = clientRoute{path: cp, hashSize: hashSize}
	s.routes.Unlock()
}

// dropClientState forgets what we keep beside the ACL for a client that has left it.
func (s *Server) dropClientState(clientPub [32]byte) {
	s.routes.Lock()
	delete(s.routes.m, clientPub)
	s.routes.Unlock()
	s.subs.Lock()
	delete(s.subs.m, clientPub)
	s.subs.Unlock()
	if s.opts.OnForget != nil {
		s.opts.OnForget(clientPub)
	}
}

// RouteHops is how many hops SendToClient would go direct over; false when it would flood.
func (s *Server) RouteHops(clientPub [32]byte) (int, bool) {
	routeType, pathLen, _ := s.route(clientPub)
	return int(pathLen & 63), routeType == meshcore.RouteTypeDirect
}

// HasRoute reports whether SendToClient would go direct.
func (s *Server) HasRoute(clientPub [32]byte) bool {
	routeType, _, _ := s.route(clientPub)
	return routeType == meshcore.RouteTypeDirect
}

func (s *Server) route(clientPub [32]byte) (routeType byte, pathLen uint8, path []byte) {
	s.routes.Lock()
	route, ok := s.routes.m[clientPub]
	s.routes.Unlock()
	if !ok {
		return meshcore.RouteTypeFlood, 0, nil
	}
	if len(route.path) == 0 {
		return meshcore.RouteTypeDirect, 0, nil // direct neighbour, 0 hops
	}
	hashSize := int(route.hashSize)
	if hashSize == 0 {
		hashSize = int(meshcore.PathHashSize)
	}
	return meshcore.RouteTypeDirect, meshcore.MakePathLen(uint8(hashSize), uint8(len(route.path)/hashSize)), route.path
}

// defaultScope is the region for our own floods; it need not be one we relay, so it is not the library's map default.
func (s *Server) defaultScope() *meshcore.Region { return s.Settings().FloodScope.MeshRegion() }

// replyScope is the firmware's chooseReplyScope with our own region as the fallback: the request's region, none for an allowed unscoped flood.
func (s *Server) replyScope(req *meshcore.Packet) *meshcore.Region {
	rm := s.node.Regions()
	if req.IsRouteFlood() {
		if m := rm.FindFloodMatch(req); m != nil {
			if rm.IsWildcard(m) {
				return nil
			}
			return m
		}
	}
	return s.defaultScope()
}

// EncryptPayload splits the 2-byte MAC prefix off the ciphertext and hands both to build.
func EncryptPayload(secret []byte, build func(mac [2]byte, enc []byte) ([]byte, error), plaintext []byte) ([]byte, error) {
	encrypted, err := meshcore.EncryptThenMAC(secret, plaintext)
	if err != nil {
		return nil, err
	}
	var mac [2]byte
	copy(mac[:], encrypted[:2])
	return build(mac, encrypted[2:])
}
