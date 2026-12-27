package server

import (
	"hash/fnv"
	"sync"
)

// replyEchoGuard is the firmware's ReplyEchoGuard: it knows the last replies sent, as swapping a reply's hash bytes makes it a command the same shared secret authenticates.
type replyEchoGuard struct {
	sync.Mutex
	hashes [16]uint32 // 0 is empty
	next   int
}

func echoHash(plaintext []byte) uint32 {
	h := fnv.New32a()
	h.Write(plaintext)
	return max(h.Sum32(), 1)
}

func (g *replyEchoGuard) note(plaintext []byte) {
	g.Lock()
	defer g.Unlock()
	g.hashes[g.next] = echoHash(plaintext)
	g.next = (g.next + 1) % len(g.hashes)
}

func (g *replyEchoGuard) matches(plaintext []byte) bool {
	want := echoHash(plaintext)
	g.Lock()
	defer g.Unlock()
	for _, h := range g.hashes {
		if h == want {
			return true
		}
	}
	return false
}
