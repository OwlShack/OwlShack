package room

import (
	"context"
	mrand "math/rand/v2"
	"sync"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/node/server"
	"github.com/OwlShack/OwlShack/internal/store"
)

// The firmware's push timings (simple_room_server MyMesh.cpp).
const (
	pushNotifyDelay  = 2 * time.Second         // PUSH_NOTIFY_DELAY_MILLIS: after a login or a new post
	postSyncDelay    = 6 * time.Second         // POST_SYNC_DELAY_SECS: a post's age before its first push
	syncPushInterval = 1200 * time.Millisecond // SYNC_PUSH_INTERVAL
	ackTimeoutFlood  = 12 * time.Second        // PUSH_ACK_TIMEOUT_FLOOD
	ackTimeoutBase   = 4 * time.Second         // PUSH_TIMEOUT_BASE
	ackTimeoutHop    = 2 * time.Second         // PUSH_ACK_TIMEOUT_FACTOR
	maxPushFailures  = 3
)

// member is the push side of one client, the firmware's extra.room.
type member struct {
	since    uint32 // post_timestamp of the newest post it has
	heard    bool   // since we started: nothing is pushed to a client that may be long gone
	failures int

	waiting  bool // for the ACK of the push below
	ack      uint32
	pushed   uint32
	deadline time.Time

	syncedGen uint64 // the pushState.gen at which it had everything, 0 for not
}

func (m *member) setSince(since uint32) { m.since, m.syncedGen = since, 0 }

func (m *member) pushable() bool { return m.heard && !m.waiting && m.failures < maxPushFailures }

// pushState is never held while calling the server or the database, as the ACL calls into it.
type pushState struct {
	sync.Mutex
	members map[[32]byte]*member
	gen     uint64 // rises with every stored post
	next    time.Time
	turn    int
}

// heard notes a sign of life from a client in the ACL and applies change to its push state.
func (r *Room) heard(pub [32]byte, change func(*member)) {
	r.push.Lock()
	m := r.push.members[pub]
	if m == nil {
		m = &member{}
		r.push.members[pub] = m
	}
	m.heard = true
	change(m)
	r.push.Unlock()
	r.wakePush()
}

func (r *Room) onForget(pub [32]byte) {
	r.push.Lock()
	delete(r.push.members, pub)
	r.push.Unlock()
	r.membersChanged()
}

// holdPushes gives the reply or the poster's ACK time to get out first.
func (r *Room) holdPushes() {
	r.push.Lock()
	r.push.next = r.now().Add(pushNotifyDelay)
	r.push.Unlock()
	r.wakePush()
}

func (r *Room) wakePush() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Room) pushLoop(ctx context.Context) {
	for {
		var timer <-chan time.Time // nil, so blocking, while there is nothing to wait for
		if wait, busy := r.step(ctx); busy {
			timer = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		case <-timer:
		}
	}
}

// step is one pass of the firmware's loop(): time out ACKs, then offer one client its next post. It returns how long until the next, or false when only an event can bring more work.
func (r *Room) step(ctx context.Context) (wait time.Duration, busy bool) {
	now := r.now()
	clients := r.Clients()
	r.push.Lock()
	if d := r.push.next.Sub(now); d > 0 {
		r.push.Unlock()
		return d, len(clients) > 0
	}
	var nextDeadline time.Time
	var expired []uint32
	stopped, work := false, false
	for _, c := range clients {
		m := r.push.members[c.PubKey]
		if m == nil {
			continue
		}
		if m.waiting && !now.Before(m.deadline) {
			m.waiting = false
			m.failures++
			stopped = stopped || m.failures == maxPushFailures
			expired = append(expired, m.ack)
		}
		if m.waiting && (nextDeadline.IsZero() || m.deadline.Before(nextDeadline)) {
			nextDeadline = m.deadline
		}
		work = work || m.pushable() && m.syncedGen != r.push.gen
	}
	var turn server.Client
	var since uint32
	offer := false
	gen := r.push.gen
	if work {
		r.push.turn %= len(clients)
		turn = clients[r.push.turn]
		r.push.turn++
		if m := r.push.members[turn.PubKey]; m != nil && m.pushable() && m.syncedGen != gen {
			offer, since = true, m.since
		}
		r.push.next = now.Add(syncPushInterval / 8)
	}
	r.push.Unlock()

	for _, crc := range expired {
		r.Node().CancelACK(crc)
	}
	if stopped {
		r.membersChanged()
	}
	switch {
	case offer && r.offer(ctx, turn.PubKey, since, gen, now):
		r.push.Lock()
		// A login meanwhile asked for a longer hold.
		if next := now.Add(syncPushInterval); next.After(r.push.next) {
			r.push.next = next
		}
		r.push.Unlock()
		return syncPushInterval, true
	case work:
		return syncPushInterval / 8, true
	case !nextDeadline.IsZero():
		return nextDeadline.Sub(now), true
	}
	return 0, false
}

// offer pushes a client its oldest unsynced post, if that has waited its time; false when nothing went out.
func (r *Room) offer(ctx context.Context, pub [32]byte, since uint32, gen uint64, now time.Time) bool {
	posts, err := r.store.RoomPosts.Unsynced(ctx, r.id, pub[:], int64(since))
	if err != nil {
		if ctx.Err() == nil {
			r.log.Error("reading a member's posts failed", "error", err)
		}
		return false
	}
	if len(posts) == 0 {
		r.push.Lock()
		if m := r.push.members[pub]; m != nil && m.since == since {
			m.syncedGen = gen
		}
		r.push.Unlock()
		return false
	}
	// Aged by receipt rather than its timestamp, which can run ahead of the clock; one from the future is a clock that was put back.
	if age := now.Sub(posts[0].ReceivedAt); age >= 0 && age < postSyncDelay {
		return false
	}
	return r.pushPost(pub, posts[0], since, now)
}

// pushPost is the firmware's pushPostToClient: one signed-plain text, whose ACK is keyed by the client's own key.
func (r *Room) pushPost(pub [32]byte, post store.RoomPost, since uint32, now time.Time) bool {
	secret, err := r.Node().SharedSecret(meshcore.NewIdentity(pub))
	if err != nil {
		r.log.Error("push failed", "error", err)
		return false
	}
	plain := meshcore.BuildSignedTextPlaintext(time.Unix(post.PostTimestamp, 0), [4]byte(post.Author[:4]), []byte(post.Text), mrand.IntN(4))
	me := r.Node().Identity().PublicKey()
	payload, err := server.EncryptPayload(secret, func(mac [2]byte, enc []byte) ([]byte, error) {
		return (&meshcore.TextMessage{Destination: pub[0], Source: me[0], MAC: mac, EncryptedPayload: enc}).ToBytes()
	}, plain)
	if err != nil {
		r.log.Error("push failed", "error", err)
		return false
	}
	timeout := ackTimeoutFlood
	if hops, direct := r.RouteHops(pub); direct {
		timeout = ackTimeoutBase + ackTimeoutHop*time.Duration(hops+1)
	}
	crc := meshcore.SignedTextAckHash(plain, pub[:])

	r.push.Lock()
	m := r.push.members[pub]
	if m == nil || !m.pushable() || m.since != since { // it logged in again, was heard with an older sync_since or left
		r.push.Unlock()
		return false
	}
	m.waiting, m.ack, m.pushed, m.deadline = true, crc, uint32(post.PostTimestamp), now.Add(timeout)
	r.push.Unlock()

	// step decides when it has timed out; the tracker's own limit only keeps it from holding on for ever.
	r.Node().ExpectACK(crc, 2*timeout, func(time.Duration) { r.acked(pub, crc) }, nil)
	if err := r.PushToClient(pub, meshcore.PayloadTypeTxtMsg, payload, r.Settings().FloodScope.MeshRegion(), 0); err != nil {
		r.log.Warn("push not sent, trying again later", "error", err)
		r.Node().CancelACK(crc)
		r.push.Lock()
		if m := r.push.members[pub]; m != nil && m.ack == crc {
			m.waiting = false
		}
		r.push.Unlock()
		return true // it still takes the pause, or a full queue would be hammered
	}
	r.pushed.Add(1)
	return true
}

// acked moves a member on to its next post; an ACK for a push already given up on or overtaken by a login is ignored.
func (r *Room) acked(pub [32]byte, crc uint32) {
	r.push.Lock()
	m := r.push.members[pub]
	ok := m != nil && m.waiting && m.ack == crc
	if ok {
		m.waiting, m.failures = false, 0
		m.setSince(m.pushed)
	}
	r.push.Unlock()
	if !ok {
		return
	}
	r.saveSince(pub)
	r.wakePush()
	r.membersChanged()
}

func (r *Room) memberState(pub [32]byte) member {
	r.push.Lock()
	defer r.push.Unlock()
	if m := r.push.members[pub]; m != nil {
		return *m
	}
	return member{}
}

func (r *Room) unsyncedCount(pub [32]byte) int {
	n, err := r.store.RoomPosts.UnsyncedCount(context.Background(), r.id, pub[:], int64(r.memberState(pub).since))
	if err != nil {
		r.log.Error("counting a member's posts failed", "error", err)
	}
	return n
}
