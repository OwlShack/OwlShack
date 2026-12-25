package server

import (
	"encoding/binary"
	"encoding/hex"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
)

const (
	cliReplyDelay = 600 * time.Millisecond
	// TextAckDelay is the firmware's TXT_ACK_DELAY.
	TextAckDelay = 200 * time.Millisecond
)

// Text is a decrypted TXT_MSG from a logged-in client.
type Text struct {
	Packet    *meshcore.Packet
	Client    Client
	Timestamp uint32
	Type      byte // meshcore.TxtType*
	Text      string
	Retry     bool   // the same timestamp again: acknowledge it, but don't act on it twice
	plaintext []byte // [timestamp][flags][text], what an ACK proves
	secret    []byte
}

// HandleText mirrors the firmware onPeerDataRecv TXT_MSG path.
func (s *Server) HandleText(pkt *meshcore.Packet) {
	txt, err := meshcore.TextMessageFromBytes(pkt.Payload)
	if err != nil || txt.Destination != s.node.Identity().PublicKey()[0] {
		return
	}
	client, secret, ok := s.findClient(txt.Source, txt.VerifyMAC)
	if !ok {
		return
	}
	plain := txt.Decrypt(secret)
	if len(plain) <= 5 {
		return
	}
	pkt.MarkDoNotRetransmit()
	if s.opts.OnText == nil && client.Role() != PermAdmin {
		return // CLI is admin-only
	}
	txtType := plain[4] >> 2
	if txtType != meshcore.TxtTypeCLIData && txtType != meshcore.TxtTypePlain && txtType != meshcore.TxtTypeCLICommand {
		return
	}
	if !meshcore.ValidTextPlaintext(plain) {
		s.errFlags.Or(errBadText)
		return
	}
	text := cString(plain[5:])
	if s.replyEcho.matches(plain[:5+len(text)]) {
		s.log.Warn("ignored one of our own replies sent back as a command", "client", hex.EncodeToString(client.PubKey[:6]))
		return
	}
	ts := binary.LittleEndian.Uint32(plain[:4])
	if ts < client.LastTimestamp {
		return // stale / replay
	}

	s.touchClient(client.PubKey, func(c *Client) { c.LastTimestamp = ts })
	if pkt.IsRouteFlood() {
		s.learnFloodRoute(client.PubKey, pkt)
	}

	m := Text{
		Packet: pkt, Client: client, Timestamp: ts, Type: txtType, Text: text,
		Retry:     ts == client.LastTimestamp,
		plaintext: plain[:5+len(text)], secret: secret,
	}
	if s.opts.OnText != nil && s.opts.OnText(m) || client.Role() != PermAdmin {
		return
	}
	s.handleCLI(m)
}

// AckHash is the CRC that proves to the sender we got the text.
func (m Text) AckHash() uint32 { return meshcore.CalcAckHash(m.plaintext, m.Client.PubKey[:]) }

func (s *Server) handleCLI(m Text) {
	if m.Type == meshcore.TxtTypePlain { // legacy CLI gets an ack (firmware TXT_TYPE_PLAIN branch), even on retries
		if err := s.SendToClient(m.Packet, m.Client.PubKey, meshcore.PayloadTypeAck, binary.LittleEndian.AppendUint32(nil, m.AckHash()), TextAckDelay); err != nil {
			s.log.Error("legacy cli ack failed", "error", err)
		}
	}
	if m.Retry {
		return // duplicate delivery: don't re-run side effects
	}
	reply := s.RunCLI(m.Text)
	if reply == "" {
		return
	}
	if err := s.sendText(m, reply); err != nil {
		s.log.Error("cli reply failed", "error", err)
	}
}

// sendText replies as a TXT_MSG datagram, never a PATH return, with a timestamp never equal to the command's (firmware CLI-view workaround).
func (s *Server) sendText(m Text, text string) error {
	ts := s.node.UniqueTimestamp()
	if ts == m.Timestamp {
		ts = s.node.UniqueTimestamp()
	}
	me := s.node.Identity().PublicKey()
	plaintext := meshcore.BuildTextPlaintext(time.Unix(int64(ts), 0), meshcore.TxtTypeCLIData<<2, []byte(text))
	s.replyEcho.note(plaintext)
	payload, err := EncryptPayload(m.secret, func(mac [2]byte, enc []byte) ([]byte, error) {
		return (&meshcore.TextMessage{Destination: m.Client.PubKey[0], Source: me[0], MAC: mac, EncryptedPayload: enc}).ToBytes()
	}, plaintext)
	if err != nil {
		return err
	}
	return s.SendToClient(m.Packet, m.Client.PubKey, meshcore.PayloadTypeTxtMsg, payload, cliReplyDelay)
}

// cString reads a NUL-terminated string from a (block-padded) plaintext buffer.
func cString(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}
