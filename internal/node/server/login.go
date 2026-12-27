package server

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"

	meshcore "github.com/OwlShack/meshcore-go"
)

// AnonRequest is a decrypted anon request that is not a login, for an unauthenticated sender.
type AnonRequest struct {
	Packet *meshcore.Packet
	Sender [32]byte
	Secret []byte
	Tag    uint32 // sender timestamp, reflected in the reply
	Body   []byte // from the sub-type byte
}

// HandleAnonReq fires for every ANON_REQ we hear and self-filters by destination hash plus MAC.
func (s *Server) HandleAnonReq(pkt *meshcore.Packet) {
	anon, err := meshcore.AnonReqFromBytes(pkt.Payload)
	if err != nil || anon.Destination != s.node.Identity().PublicKey()[0] {
		return
	}

	// The client puts its STATIC pubkey in EphemeralPubKey so the ACL recognises it across sessions.
	clientPub := anon.EphemeralPubKey
	secret, err := s.node.SharedSecret(meshcore.NewIdentity(clientPub))
	if err != nil {
		return
	}
	plain := anon.Decrypt(secret)
	if plain == nil || len(plain) < 5 {
		return // MAC failed (not for us) or too short
	}
	pkt.MarkDoNotRetransmit()

	// A leading control byte marks an unauthenticated sub-request, except to a room.
	ts := binary.LittleEndian.Uint32(plain[:4])
	login, err := meshcore.ParseLoginRequest(plain[4:], s.opts.RoomLogin)
	if err != nil {
		if s.opts.OnAnonRequest != nil {
			s.opts.OnAnonRequest(AnonRequest{Packet: pkt, Sender: clientPub, Secret: secret, Tag: ts, Body: plain[4:]})
		}
		return
	}

	client, reauth, ok := s.login(clientPub, login.Password, ts)
	if !ok {
		return // bad password / replay: silent, matching the firmware
	}
	if s.opts.OnLogin != nil {
		s.opts.OnLogin(client, login, reauth)
	}

	reply := meshcore.LoginReply{Permissions: byte(client.Permissions), FirmwareLevel: s.opts.FirmwareLevel}
	if client.Role() == PermAdmin {
		reply.Admin = 1
	}
	if s.opts.LoginReply != nil {
		s.opts.LoginReply(&reply)
	}
	var random [4]byte
	rand.Read(random[:])
	resp := meshcore.BuildTaggedPlaintext(s.node.UniqueTimestamp(), meshcore.BuildLoginReply(reply, random))

	s.log.Info("client login", "client", hex.EncodeToString(clientPub[:6]), "perms", client.Permissions, "flood", pkt.IsRouteFlood())
	if err := s.Reply(pkt, clientPub, secret, resp); err != nil {
		s.log.Error("login reply failed", "error", err)
	}
}

// Grant is what a password is worth.
type Grant struct {
	Permissions int
	Shared      bool // others know this password too: the login is not saved, and never lowers a saved client's role
}

// login grants what the password is worth; a blank password reauths an existing client, keeping its role.
func (s *Server) login(clientPub [32]byte, password string, ts uint32) (c Client, reauth, ok bool) {
	if password == "" {
		if client, known := s.touchClient(clientPub, nil); known {
			return client, true, true
		}
	}

	grant, ok := s.opts.Authorise(password)
	if !ok {
		// The firmware answers a bad password with silence, so the client can only time out.
		// Log it, or the two silent rejections here are indistinguishable from a lost reply.
		s.log.Debug("login rejected: password did not match", "client", hex.EncodeToString(clientPub[:6]))
		return Client{}, false, false
	}

	// A guest is forgotten at a restart anyway, so it takes no saved client's place.
	c, ok = s.admit(clientPub, grant.Shared || grant.Permissions&permRoleMask == PermGuest, func(c *Client) bool {
		// Replay guard: the timestamp must strictly advance (a new client starts at 0).
		if ts <= c.LastTimestamp {
			s.log.Debug("login rejected: replay guard",
				"client", hex.EncodeToString(clientPub[:6]), "ts", ts, "lastTs", c.LastTimestamp)
			return false
		}
		c.LastTimestamp = ts
		if !grant.Shared || !c.Saved() {
			c.Permissions = c.Permissions&^permRoleMask | grant.Permissions // firmware keeps the upper (alert) bits
			c.SharedLogin = grant.Shared
		}
		return true
	})
	return c, false, ok
}
