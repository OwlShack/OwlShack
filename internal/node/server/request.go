package server

import (
	"encoding/binary"
	"math"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/buildinfo"
	"github.com/OwlShack/OwlShack/internal/sensor"
)

// Request is a decrypted REQ from a logged-in client.
type Request struct {
	Packet  *meshcore.Packet
	Client  Client
	Tag     uint32 // client timestamp, reflected in the reply
	Body    []byte // from the request type byte, never empty
	MaxBody int    // the most a telemetry reply body can carry
}

// HandleReq fires for every REQ we hear and self-filters by destination hash plus MAC-against-ACL.
func (s *Server) HandleReq(pkt *meshcore.Packet) {
	req, err := meshcore.RequestFromBytes(pkt.Payload)
	if err != nil || req.Destination != s.node.Identity().PublicKey()[0] {
		return
	}
	client, secret, ok := s.findClient(req.Source, req.VerifyMAC)
	if !ok {
		return
	}
	plain := req.Decrypt(secret)
	if len(plain) < 5 {
		return
	}
	pkt.MarkDoNotRetransmit()
	tag := binary.LittleEndian.Uint32(plain[:4])
	if tag < client.LastReqTimestamp || tag == client.LastReqTimestamp && !s.opts.EqualReqTimestamp {
		return // a replay
	}
	if s.opts.OnRequest == nil {
		return
	}
	body, ok := s.opts.OnRequest(Request{Packet: pkt, Client: client, Tag: tag, Body: plain[4:], MaxBody: sensor.MaxReplyBody(pkt)})
	if !ok {
		return
	}
	s.touchClient(client.PubKey, func(c *Client) { c.LastReqTimestamp = tag })
	if len(body) == 0 {
		return
	}
	// The client matches its pending request by the reflected tag.
	if err := s.Reply(pkt, client.PubKey, secret, meshcore.BuildTaggedPlaintext(tag, body)); err != nil {
		s.log.Error("request reply failed", "reqType", plain[4], "error", err)
	}
}

// OwnerInfoBody answers GET_OWNER_INFO.
func (s *Server) OwnerInfoBody() []byte {
	set := s.Settings()
	return meshcore.BuildOwnerInfoReply(meshcore.OwnerInfo{FirmwareVersion: buildinfo.Version, Name: set.Name, Owner: set.OwnerInfo})
}

// AccessListBody answers an admin's GET_ACCESS_LIST with every client include accepts, capped like the firmware's `ofs + 7 <= sizeof(reply_data) - 4`.
func (s *Server) AccessListBody(r Request, include func(Client) bool) ([]byte, bool) {
	if r.Client.Role() != PermAdmin {
		return nil, false
	}
	if len(r.Body) >= 3 && (r.Body[1] != 0 || r.Body[2] != 0) {
		return nil, false // reserved query params
	}
	var entries []meshcore.ACLEntry
	for _, c := range s.Clients() {
		if !include(c) || 4+7*(len(entries)+1) > meshcore.MaxPacketPayload-4 {
			continue
		}
		entries = append(entries, meshcore.ACLEntry{Prefix: [6]byte(c.PubKey[:6]), Permissions: byte(c.Permissions)})
	}
	return meshcore.BuildAccessListReply(entries), true
}

// TelemetryBody answers GET_TELEMETRY_DATA: handleRequest sends base whatever the mask says, and a guest nothing more.
func (s *Server) TelemetryBody(r Request) []byte {
	perms, err := meshcore.ParseTelemetryRequest(r.Body)
	if err != nil {
		perms = sensor.PermAll
	}
	if r.Client.Role() == PermGuest {
		perms = 0
	}
	return s.telemetry(perms|meshcore.TelemPermBase, r.MaxBody)
}

func (s *Server) telemetry(perms byte, maxBody int) []byte {
	var entries []sensor.ChannelEntry
	var statuses []sensor.Status
	if s.opts.Telemetry != nil {
		entries, statuses = s.opts.Telemetry()
	}
	body, dropped := sensor.BuildReply(perms, s.selfReadings(), entries, statuses, maxBody)
	if dropped {
		s.log.Info("telemetry map too long for one packet, sending the node's own readings only", "max", maxBody)
	}
	return body
}

// selfReadings is what the radio board says about itself; one with no cell, or gone quiet, leaves the battery at 0 rather than a stale reading.
func (s *Server) selfReadings() sensor.SelfReadings {
	var out sensor.SelfReadings
	ds := s.deviceStats()
	if ds.HaveBattery {
		out.BatteryVolts = float64(ds.BatteryMV) / 1000
	}
	if ds.HaveMCUTemp && !math.IsNaN(ds.MCUTempC) {
		out.TempC = &ds.MCUTempC
	}
	return out
}
