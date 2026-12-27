package server

import (
	"encoding/binary"
	"encoding/hex"
	"slices"
	"testing"

	meshcore "github.com/OwlShack/meshcore-go"
)

// A personality shaped like simple_room_server: sync_since in the login, members saved, equal REQ timestamps, texts from every role.
func TestRoomPersonality(t *testing.T) {
	self, member, guest := testIdentity(1), testIdentity(2), testIdentity(3)
	saved := memACL{}
	var logins []uint32
	var texts []Text
	var paths []byte
	var requests int
	r := newTestServer(t, Settings{Name: "room"}, func(o *Options) {
		o.ACL, o.RoomLogin, o.EqualReqTimestamp = saved, true, true
		o.Authorise = func(password string) (Grant, bool) {
			if password == "join" {
				return Grant{Permissions: PermReadWrite}, true
			}
			return Grant{Permissions: PermGuest}, true
		}
		o.LoginReply = func(l *meshcore.LoginReply) {
			if l.Permissions == byte(PermGuest) {
				l.Admin = 2
			}
		}
		o.OnLogin = func(_ Client, l meshcore.LoginRequest, _ bool) { logins = append(logins, l.SyncSince) }
		o.OnText = func(m Text) bool { texts = append(texts, m); return true }
		o.OnPath = func(_ Client, typ byte, _ []byte) { paths = append(paths, typ) }
		o.OnRequest = func(Request) ([]byte, bool) { requests++; return nil, true }
	})
	radio := r.onAir(t, self)

	login := func(who meshcore.LocalIdentity, ts, since uint32, password string) []byte {
		t.Helper()
		secret, err := who.SharedSecret(self.Identity)
		if err != nil {
			t.Fatal(err)
		}
		plain := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, ts), since)
		payload, err := EncryptPayload(secret, func(mac [2]byte, enc []byte) ([]byte, error) {
			return (&meshcore.AnonReq{Destination: self.PublicKey()[0], EphemeralPubKey: who.PublicKey(), MAC: mac, EncryptedPayload: enc}).ToBytes()
		}, append(plain, password...))
		if err != nil {
			t.Fatal(err)
		}
		radio.take()
		r.HandleAnonReq(&meshcore.Packet{Header: meshcore.MakeHeader(meshcore.RouteTypeDirect, meshcore.PayloadTypeAnonReq, 0), Payload: payload})
		sent := radio.take()
		if len(sent) != 1 {
			t.Fatalf("%d login replies, want 1", len(sent))
		}
		pkt, err := meshcore.PacketFromBytes(sent[0])
		if err != nil {
			t.Fatal(err)
		}
		resp, err := meshcore.ResponseFromBytes(pkt.Payload)
		if err != nil {
			t.Fatal(err)
		}
		return resp.Decrypt(secret)
	}

	login(member, 10, 77, "join")
	if got := login(guest, 10, 88, ""); got[6] != 2 {
		t.Errorf("guest login reply %x, want the admin byte 2", got)
	}
	if !slices.Equal(logins, []uint32{77, 88}) {
		t.Errorf("sync_since %v, want 77 and 88", logins)
	}
	if _, ok := saved[member.PublicKey()]; !ok || len(saved) != 1 {
		t.Errorf("%d saved, want the member alone", len(saved))
	}

	post := append([]byte{meshcore.TxtTypePlain << 2}, "hello"...)
	r.HandleText(sealed(t, member, self, meshcore.PayloadTypeTxtMsg, 20, post))
	r.HandleText(sealed(t, member, self, meshcore.PayloadTypeTxtMsg, 20, post))
	r.HandleText(sealed(t, guest, self, meshcore.PayloadTypeTxtMsg, 20, post))
	r.HandleText(sealed(t, guest, self, meshcore.PayloadTypeTxtMsg, 21, []byte{meshcore.TxtTypePlain << 2, 0xFF}))
	if len(texts) != 3 || texts[0].Retry || !texts[1].Retry || texts[2].Client.Role() != PermGuest {
		t.Errorf("texts %+v, want a post, its retry and a guest's", texts)
	}
	if got := r.CommonStats().ErrEvents; got != errBadText {
		t.Errorf("err_events %#x, want a guest's bad text flagged where every role may post", got)
	}
	if len(texts) > 0 {
		key := member.PublicKey()
		want := meshcore.CalcAckHash(append(binary.LittleEndian.AppendUint32(nil, 20), post...), key[:])
		if texts[0].AckHash() != want {
			t.Errorf("ack %08x, want %08x", texts[0].AckHash(), want)
		}
	}

	req := func(ts uint32) { r.HandleReq(sealed(t, member, self, meshcore.PayloadTypeReq, ts, []byte{2})) }
	req(30)
	req(30)
	req(29)
	if requests != 2 {
		t.Errorf("%d requests, want an equal timestamp accepted and an older one not", requests)
	}

	ack, err := (&meshcore.PathPayload{PathLength: meshcore.MakePathLen(1, 1), Path: []byte{9}, ExtraType: meshcore.PayloadTypeAck, Extra: []byte{1, 2, 3, 4}}).ToBytes()
	if err != nil {
		t.Fatal(err)
	}
	r.HandlePath(sealedRaw(t, member, self, meshcore.PayloadTypePath, ack))
	if hex.EncodeToString(paths) != "03" || !r.HasRoute(member.PublicKey()) {
		t.Errorf("path extras %x, route %v; want the ack and a route", paths, r.HasRoute(member.PublicKey()))
	}
}
