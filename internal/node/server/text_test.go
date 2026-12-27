package server

import (
	"encoding/binary"
	"strings"
	"testing"

	"github.com/OwlShack/meshcore-go"
)

// The firmware runs a CLI line sent as plain, CLI data or CLI command (simple_repeater onPeerDataRecv), and nothing else.
func TestHandleCLI_AnswersTheFirmwaresTextTypes(t *testing.T) {
	self := meshcore.NewLocalIdentityFromSeed([32]byte{1})
	admin := meshcore.NewLocalIdentityFromSeed([32]byte{2})
	r := newTestServer(t, Settings{})
	radio := r.onAir(t, self)
	r.putClient(Client{PubKey: admin.PublicKey(), Permissions: PermAdmin})
	secret, err := admin.SharedSecret(self.Identity)
	if err != nil {
		t.Fatal(err)
	}

	answered := func(txtType byte, ts uint32) bool {
		t.Helper()
		plain := binary.LittleEndian.AppendUint32(nil, ts)
		plain = append(append(plain, meshcore.TextFlags(txtType)), "ver"...)
		payload, err := EncryptPayload(secret, func(mac [2]byte, enc []byte) ([]byte, error) {
			return (&meshcore.TextMessage{Destination: self.PublicKey()[0], Source: admin.PublicKey()[0], MAC: mac, EncryptedPayload: enc}).ToBytes()
		}, plain)
		if err != nil {
			t.Fatal(err)
		}
		radio.take()
		r.HandleText(&meshcore.Packet{Header: meshcore.MakeHeader(meshcore.RouteTypeDirect, meshcore.PayloadTypeTxtMsg, 0), Payload: payload})
		for _, raw := range radio.take() {
			if pkt, err := meshcore.PacketFromBytes(raw); err == nil && pkt.PayloadType() == meshcore.PayloadTypeTxtMsg {
				return true
			}
		}
		return false
	}

	for i, tc := range []struct {
		txtType byte
		want    bool
	}{
		{meshcore.TxtTypePlain, true},
		{meshcore.TxtTypeCLIData, true},
		{meshcore.TxtTypeCLICommand, true},
		{meshcore.TxtTypeSignedPlain, false},
	} {
		if got := answered(tc.txtType, uint32(1000+i)); got != tc.want {
			t.Errorf("text type %d answered = %v, want %v", tc.txtType, got, tc.want)
		}
	}
}

// UTF8Helpers.h's isValidUtf8TextAndPadding, case by case.
func TestValidTextPlaintext(t *testing.T) {
	for _, c := range []struct {
		name, text string
		want       bool
	}{
		{"plain", "ver", true},
		{"tab and newlines", "a\tb\r\nc", true},
		{"control character", "a\x01b", false},
		{"two, three and four bytes", "\u00e9 \u20ac \U0001F989", true},
		{"cut short", "caf\xc3", false},
		{"bad continuation", "\xc3(", false},
		{"stray continuation", "\x80", false},
		{"overlong lead", "\xc0\x80", false},
		{"past the last lead", "\xf5\x80\x80\x80", false},
		{"zero padding", "ver\x00\x00\x00", true},
		{"attempt byte after the NUL", "ver\x00\x04\x00", true},
		{"attempt below 4", "ver\x00\x03\x00", false},
		{"attempt 0xFF", "ver\x00\xff\x00", false},
		{"text after the NUL", "ver\x00\x00a", false},
		{"text after the attempt", "ver\x00\x04a", false},
	} {
		if got := meshcore.ValidTextPlaintext(append([]byte{1, 2, 3, 4, 0}, c.text...)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if meshcore.ValidTextPlaintext([]byte{1, 2, 3, 4}) {
		t.Error("a plaintext with no flags byte passed")
	}
}

// onPeerDataRecv: bad text is dropped and sets the DIAG1 bit, for an admin only, until `clear stats`.
func TestHandleText_BadTextIsFlagged(t *testing.T) {
	self, admin, guest := testIdentity(1), testIdentity(2), testIdentity(3)
	ran := 0
	r := newTestServer(t, Settings{}, func(o *Options) { o.CLI = func(string) (string, bool) { ran++; return "", true } })
	r.onAir(t, self)
	r.putClient(Client{PubKey: admin.PublicKey(), Permissions: PermAdmin})
	r.putClient(Client{PubKey: guest.PublicKey(), Permissions: PermGuest})
	bad := append([]byte{meshcore.TxtTypeCLIData << 2}, "ver\xff"...)

	r.HandleText(sealed(t, guest, self, meshcore.PayloadTypeTxtMsg, 5, bad))
	if got := r.CommonStats().ErrEvents; got != 0 {
		t.Errorf("a guest's bad text set err_events %#x", got)
	}
	r.HandleText(sealed(t, admin, self, meshcore.PayloadTypeTxtMsg, 5, bad))
	if got := r.CommonStats().ErrEvents; got != 0x100 || ran != 0 {
		t.Errorf("err_events %#x and %d commands run, want 0x100 and none", got, ran)
	}
	r.ClearStats()
	if got := r.CommonStats().ErrEvents; got != 0 {
		t.Errorf("clear stats left err_events %#x", got)
	}
	r.HandleText(sealed(t, admin, self, meshcore.PayloadTypeTxtMsg, 5, append([]byte{meshcore.TxtTypeCLIData << 2}, "ver"...)))
	if ran != 1 {
		t.Error("the bad text used up its timestamp")
	}
}

// ReplyEchoGuard: our reply with its two hash bytes swapped is a packet the admin's secret authenticates, so it must not run.
func TestHandleText_RefusesItsOwnReplySentBack(t *testing.T) {
	self, admin := testIdentity(1), testIdentity(2)
	var ran []string
	r := newTestServer(t, Settings{}, func(o *Options) {
		o.CLI = func(cmd string) (string, bool) { ran = append(ran, cmd); return "advert", true }
	})
	radio := r.onAir(t, self)
	r.putClient(Client{PubKey: admin.PublicKey(), Permissions: PermAdmin})
	r.HandleText(sealed(t, admin, self, meshcore.PayloadTypeTxtMsg, 5, append([]byte{meshcore.TxtTypeCLIData << 2}, "hello"...)))

	sent := radio.take()
	if len(sent) != 1 {
		t.Fatalf("%d replies, want 1", len(sent))
	}
	reply, err := meshcore.PacketFromBytes(sent[0])
	if err != nil {
		t.Fatal(err)
	}
	reply.Payload[0], reply.Payload[1] = reply.Payload[1], reply.Payload[0]
	r.HandleText(reply)
	if len(ran) != 1 {
		t.Errorf("ran %q, want only the admin's own command", ran)
	}
}

func TestReplyEchoGuard_RemembersTheLast16(t *testing.T) {
	var g replyEchoGuard
	for n := range byte(17) {
		g.note([]byte{n})
	}
	if g.matches([]byte{0}) || !g.matches([]byte{1}) || !g.matches([]byte{16}) || g.matches([]byte{17}) {
		t.Error("want replies 1 to 16 known, 0 pushed out and 17 never sent")
	}
}

// The firmware's reply buffer is 160 bytes of text after the reflected prefix, and a 1.19 receiver drops one cut inside a character.
func TestRunCLI_ReplyLimit(t *testing.T) {
	for _, c := range []struct{ reply, want string }{
		{strings.Repeat("x", 161), strings.Repeat("x", 160)},
		{strings.Repeat("x", 159) + "\u00e9", strings.Repeat("x", 159)},
		{strings.Repeat("x", 157) + "\U0001F989", strings.Repeat("x", 157)},
		{strings.Repeat("x", 158) + "\u00e9", strings.Repeat("x", 158) + "\u00e9"},
		{"cut before\xc3", "cut before"},
		{"", ""},
	} {
		r := newTestServer(t, Settings{}, func(o *Options) { o.CLI = func(string) (string, bool) { return c.reply, true } })
		if got := r.RunCLI("ab|get x"); got != "ab|"+c.want {
			t.Errorf("reply %d bytes %q, want %d", len(got), got, len(c.want)+3)
		}
	}
}
