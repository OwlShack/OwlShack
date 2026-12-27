package room

import (
	"encoding/binary"
	"strings"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/node/server"
)

// multiAckSpacing is the firmware's gap between a multi-ack and the plain ACK behind it.
const multiAckSpacing = 300 * time.Millisecond

func (r *Room) onLogin(c server.Client, login meshcore.LoginRequest, reauth bool) {
	r.heard(c.PubKey, func(m *member) {
		if reauth {
			return
		}
		m.setSince(login.SyncSince)
		m.waiting, m.failures = false, 0
	})
	if !reauth {
		r.saveSince(c.PubKey)
	}
	r.holdPushes()
	r.membersChanged()
}

// onText takes a post from anyone but a guest, an admin's included, so only the CLI text types reach the CLI.
func (r *Room) onText(m server.Text) bool {
	r.heard(m.Client.PubKey, func(st *member) { st.failures = 0 })
	guest := m.Client.Role() == server.PermGuest
	if m.Type != meshcore.TxtTypePlain {
		return m.Client.Role() != server.PermAdmin
	}
	if guest {
		return true
	}
	if !m.Retry {
		r.addPost(m.Client.PubKey, m.Text)
	}
	r.ackText(m)
	return true
}

func (r *Room) ackText(m server.Text) {
	ack := binary.LittleEndian.AppendUint32(nil, m.AckHash())
	delay := server.TextAckDelay
	if r.HasRoute(m.Client.PubKey) && *r.Settings().MultiAcks > 0 {
		multi := append([]byte{1<<4 | meshcore.PayloadTypeAck}, ack...)
		if err := r.SendToClient(m.Packet, m.Client.PubKey, meshcore.PayloadTypeMultiPart, multi, delay); err != nil {
			r.log.Error("multi-ack failed", "error", err)
		}
		delay += multiAckSpacing
	}
	if err := r.SendToClient(m.Packet, m.Client.PubKey, meshcore.PayloadTypeAck, ack, delay); err != nil {
		r.log.Error("post ack failed", "error", err)
	}
}

// onPath feeds the tracker an ACK that came inside a PATH.
func (r *Room) onPath(c server.Client, extraType byte, extra []byte) {
	r.heard(c.PubKey, func(*member) {})
	if extraType == meshcore.PayloadTypeAck && len(extra) >= 4 {
		r.Node().NotifyACK(binary.LittleEndian.Uint32(extra))
	}
}

// onRequest answers the requests simple_room_server does; any other is silence, though it still counts as hearing from the member.
func (r *Room) onRequest(req server.Request) ([]byte, bool) {
	r.heard(req.Client.PubKey, func(m *member) { m.failures = 0 })
	switch req.Body[0] {
	case meshcore.ReqTypeKeepAlive:
		if req.Packet.IsRouteDirect() {
			r.keepAlive(req)
		}
	case meshcore.ReqTypeGetStatus:
		return meshcore.BuildRoomStats(meshcore.RoomStats{
			CommonStats: r.CommonStats(), Posted: uint16(r.posted.Load()), PostPushes: uint16(r.pushed.Load()),
		}), true
	case meshcore.ReqTypeGetTelemetryData:
		return r.TelemetryBody(req), true
	case meshcore.ReqTypeGetAccessList:
		if body, ok := r.AccessListBody(req, func(c server.Client) bool { return c.Role() == server.PermAdmin }); ok {
			return body, true
		}
	}
	return nil, true
}

// keepAlive answers with an ACK that also says how many posts are waiting, and only over a known route; a non-zero sync_since replaces ours.
func (r *Room) keepAlive(req server.Request) {
	var since uint32
	if len(req.Body) >= 5 {
		since = binary.LittleEndian.Uint32(req.Body[1:5])
	}
	pub := req.Client.PubKey
	r.heard(pub, func(m *member) {
		m.waiting = false
		if since > 0 {
			m.setSince(since)
		}
	})
	if since > 0 {
		r.saveSince(pub)
	}
	if !r.HasRoute(pub) {
		return
	}
	crc := meshcore.KeepAliveAckHash(req.Tag, since, pub[:])
	body := append(binary.LittleEndian.AppendUint32(nil, crc), byte(r.unsyncedCount(pub)))
	if err := r.SendToClient(req.Packet, pub, meshcore.PayloadTypeAck, body, server.ReplyDelay); err != nil {
		r.log.Error("keep-alive ack failed", "error", err)
	}
}

func (r *Room) cli(cmd string) (string, bool) {
	switch {
	case strings.HasPrefix(cmd, "room.post"):
		text := strings.TrimLeft(cmd[len("room.post"):], " ")
		if text == "" {
			return "ERR empty message", true
		}
		r.addPost(r.Node().Identity().PublicKey(), text)
		return "OK", true
	case strings.HasPrefix(cmd, "set repeat on"):
		return "ERR - repeat now deprecated", true
	case strings.HasPrefix(cmd, "set repeat "):
		return "OK - repeat is now OFF", true
	case cmd == "get repeat":
		return "> off", true
	case cmd == "get allow.read.only":
		if r.config().AllowReadOnly {
			return "> on", true
		}
		return "> off", true
	case strings.HasPrefix(cmd, "set allow.read.only "):
		return r.setAllowReadOnly(strings.HasPrefix(cmd[len("set allow.read.only "):], "on")), true
	case cmd == "get ro.password", cmd == "set ro.password", strings.HasPrefix(cmd, "set ro.password "):
		return server.NotSupported, true // the firmware keeps one and never asks for it: allow.read.only is the room's
	}
	return "", false
}
