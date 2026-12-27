package repeater

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/node"

	"github.com/OwlShack/OwlShack/internal/store"
)

// A companion's CLI needs no login: TXT_TYPE_CLI_COMMAND out, the CLI_DATA reply echoing our tag back (BaseChatMesh.cpp:262).
func TestSendCompanionCLI(t *testing.T) {
	t.Parallel()
	self := meshcore.NewLocalIdentityFromSeed([32]byte{1})
	peer := meshcore.NewLocalIdentityFromSeed([32]byte{0x42})
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	radio := captureRadio{sent: make(chan []byte, 4)}
	n := node.New(self, radio)
	t.Cleanup(n.Stop)
	n.Peers().Insert(&node.Peer{Identity: peer.Identity, Name: "Pal"})
	rm := NewClient(n, st, 0, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, func() uint8 { return 1 }, func([]byte) *meshcore.Region { return nil })
	pk := hex.EncodeToString(peer.PublicKeyBytes())
	secret, err := peer.SharedSecret(self.Identity)
	if err != nil {
		t.Fatal(err)
	}

	go func() {
		pkt, err := meshcore.PacketFromBytes(<-radio.sent)
		if err != nil {
			return
		}
		plain, err := meshcore.MACThenDecrypt(secret, pkt.Payload[2:])
		if err != nil || plain[4]>>2 != meshcore.TxtTypeCLICommand {
			return // the test times out on a wrong text type
		}
		text := strings.TrimRight(string(plain[5:]), "\x00")
		rm.HandleCLIResponse(peer.PublicKey(), text[:3]+"> v1.18.0 got "+text[3:])
	}()
	if got, err := rm.SendCompanionCLI(pk, "ver", 2*time.Second); err != nil || got != "> v1.18.0 got ver" {
		t.Fatalf("reply = %q, %v; want the tagged reply to ver", got, err)
	}

	if _, err := rm.SendCompanionCLI(pk, "ver", time.Millisecond); !errors.Is(err, ErrCompanionCLINoReply) || !errors.Is(err, ErrNoReply) {
		t.Errorf("silence = %v, want ErrCompanionCLINoReply wrapping ErrNoReply", err)
	}
}

// Only the node a command went to may answer it.
func TestHandleCLIResponse_OnlyFromTheNodeAsked(t *testing.T) {
	asked, other := [32]byte{1}, [32]byte{2}
	reply := make(chan string, 1)
	rm := &Client{cliPending: map[string]pendingCLI{"4C": {from: asked, reply: reply}}}
	if rm.HandleCLIResponse(other, "4C|forged") || len(reply) != 0 {
		t.Error("another node's reply was taken")
	}
	if !rm.HandleCLIResponse(asked, "4C|real") || <-reply != "real" {
		t.Error("the asked node's reply was not delivered")
	}
}

func TestLoggedCommand(t *testing.T) {
	for in, want := range map[string]string{
		"password hunter2":       "password ***",
		"set guest.password a b": "set guest.password ***",
		"set ro.password x":      "set ro.password ***",
		"set prv.key abcd":       "set prv.key ***",
		"set bridge.secret s":    "set bridge.secret ***",
		"set wifi.pwd hunter2":   "set wifi.pwd ***",
		"set pin 123456":         "set pin ***",
		"set name Hill":          "set name Hill",
		"get guest.password":     "get guest.password",
		"region put nz":          "region put nz",
		"":                       "",
	} {
		if got := loggedCommand(in); got != want {
			t.Errorf("loggedCommand(%q) = %q, want %q", in, got, want)
		}
	}
}

// A logged-in node's reply is matched to its command by the node's own key, however the login spelled it.
func TestHandleTextPacket_AnswersFromItsSession(t *testing.T) {
	self, peer := meshcore.NewLocalIdentityFromSeed([32]byte{1}), meshcore.NewLocalIdentityFromSeed([32]byte{0x42})
	secret, err := peer.SharedSecret(self.Identity)
	if err != nil {
		t.Fatal(err)
	}
	pk := hex.EncodeToString(peer.PublicKeyBytes())
	reply := make(chan string, 1)
	rm := &Client{
		sessions:   map[string]*Session{pk: {PubKeyHex: strings.ToUpper(pk), sharedSecret: secret, localPubKey: self.PublicKey()}},
		cliPending: map[string]pendingCLI{"4C": {from: peer.PublicKey(), reply: reply}},
	}
	msg, err := meshcore.NewTextMessage(peer, self.Identity, meshcore.BuildTextPlaintext(time.Now(), meshcore.TxtTypeCLIData<<2, []byte("4C|> home")), secret)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := msg.ToBytes()
	if err != nil {
		t.Fatal(err)
	}
	if !rm.HandleTextPacket(&meshcore.Packet{Payload: payload}) || len(reply) != 1 || <-reply != "> home" {
		t.Error("the reply to our command was not delivered")
	}
	if rm.Session(strings.ToUpper(pk)) == nil {
		t.Error("the session is not found by an upper-case key")
	}
}
