package companion

import (
	"encoding/hex"
	"errors"
	"testing"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/client/repeater"
	"github.com/OwlShack/OwlShack/internal/meshtext"
)

// Text the 1.19 firmware won't take is neither stored nor ACKed (BaseChatMesh::onPeerDataRecv), a DM and a room post alike.
func TestReceive_InvalidTextIsNeitherStoredNorACKed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		plain func(text []byte) []byte
	}{
		{"DM", func(text []byte) []byte { return meshcore.BuildTextPlaintext(time.Unix(1700000000, 0), 0, text) }},
		{"room post", func(text []byte) []byte {
			return meshcore.BuildSignedTextPlaintext(time.Unix(1700000000, 0), [4]byte{1, 2, 3, 4}, text, 0)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, radio, self, friend := timedCompanion(t)
			c.repeaters = repeater.NewClient(c.node, c.store, c.cfg.ID, c.log, nil, c.pathHashSize, func([]byte) *meshcore.Region { return nil })
			c.floodScopeOf = func(*meshcore.Packet) string { return "region:nz" }
			c.registerPacketHandlers()
			secret, err := friend.SharedSecret(self.Identity)
			if err != nil {
				t.Fatal(err)
			}
			hear := func(text string) (acks, stored int) {
				t.Helper()
				msg, err := meshcore.NewTextMessage(friend, self.Identity, tc.plain([]byte(text)), secret)
				if err != nil {
					t.Fatal(err)
				}
				payload, err := msg.ToBytes()
				if err != nil {
					t.Fatal(err)
				}
				radio.rx(&meshcore.Packet{Header: meshcore.MakeHeader(meshcore.RouteTypeDirect, meshcore.PayloadTypeTxtMsg, 0), Payload: payload})
				c.store.WriteSync(func() {})
				msgs, err := c.store.Messages.List(t.Context(), c.cfg.ID, "dm:"+hex.EncodeToString(friend.PublicKeyBytes()), 10, 0)
				if err != nil {
					t.Fatal(err)
				}
				return len(radio.take()), len(msgs)
			}
			for _, bad := range []string{"bell\x07", "cut\xe2\x82"} {
				if acks, stored := hear(bad); acks != 0 || stored != 0 {
					t.Errorf("%q: %d packets sent and %d messages stored, want neither", bad, acks, stored)
				}
			}
			if acks, stored := hear("kia ora 🦉"); acks != 1 || stored != 1 {
				t.Errorf("good text: %d packets sent and %d messages stored, want one of each", acks, stored)
			}
		})
	}
}

// A DM the other end would drop is refused before it is shown or sent.
func TestSendContactMessage_InvalidTextIsRefused(t *testing.T) {
	t.Parallel()
	c, radio, _, friend := timedCompanion(t)
	pub := hex.EncodeToString(friend.PublicKeyBytes())
	if err := c.SendContactMessage(pub, "bell\x07"); !errors.Is(err, meshtext.ErrInvalidText) {
		t.Errorf("err = %v, want invalid text", err)
	}
	msgs, err := c.store.Messages.List(t.Context(), c.cfg.ID, "dm:"+pub, 10, 0)
	if err != nil || len(msgs) != 0 || len(radio.take()) != 0 {
		t.Errorf("stored %d messages (%v) or sent a packet, want neither", len(msgs), err)
	}
}
