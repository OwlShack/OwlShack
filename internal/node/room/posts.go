package room

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/OwlShack/OwlShack/internal/api"
	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/meshtext"
	"github.com/OwlShack/OwlShack/internal/node/server"
	"github.com/OwlShack/OwlShack/internal/store"
)

// MaxPostText is what the firmware's strncpy into a 151-byte limit keeps, so every post fits one push.
const MaxPostText = 150

// ErrBadPost is a post refused for what it says, not for a failure to store it.
var ErrBadPost = errors.New("post refused")

// newPost stamps a post; the stamp only ever rises, as one at or below a member's sync_since would never reach it.
func (r *Room) newPost(author [32]byte, text string) *store.RoomPost {
	r.postMu.Lock()
	defer r.postMu.Unlock()
	r.lastPost = max(r.Node().UniqueTimestamp(), r.lastPost+1)
	return &store.RoomPost{RoomID: r.id, Author: author[:], Text: text, PostTimestamp: int64(r.lastPost), ReceivedAt: r.now()}
}

// addPost stores a post off the packet path, cut as the firmware cuts it but never through a character.
func (r *Room) addPost(author [32]byte, text string) {
	if text = server.CutText(text, MaxPostText); text == "" {
		return
	}
	p := r.newPost(author, text)
	if !r.store.WriteAsync(func() { _ = r.insert(p) }) {
		r.log.Error("post lost: the database is too far behind", "author", hex.EncodeToString(author[:6]))
	}
}

// Post writes a post as the room itself and returns it once it is stored.
func (r *Room) Post(text string) (store.RoomPost, error) {
	if strings.TrimSpace(text) == "" {
		return store.RoomPost{}, fmt.Errorf("%w: text is required", ErrBadPost)
	}
	if len(text) > MaxPostText {
		return store.RoomPost{}, fmt.Errorf("%w: the text is %d bytes, and a post holds at most %d", ErrBadPost, len(text), MaxPostText)
	}
	if err := meshtext.Check(text); err != nil {
		return store.RoomPost{}, fmt.Errorf("%w: %w", ErrBadPost, err)
	}
	p := r.newPost(r.Node().Identity().PublicKey(), text)
	var err error
	r.store.WriteSync(func() { err = r.insert(p) })
	return *p, err
}

// insert runs on the writer. The push loop is only told of a post it can read back.
func (r *Room) insert(p *store.RoomPost) error {
	if err := r.store.RoomPosts.Insert(context.Background(), p); err != nil {
		r.log.Error("post not stored", "author", hex.EncodeToString(p.Author[:6]), "error", err)
		return err
	}
	r.posted.Add(1)
	r.push.Lock()
	r.push.gen++
	r.push.Unlock()
	r.holdPushes()
	r.broadcast(api.RoomPostEvent{Action: "post", RoomPost: PostInfo(r.store, *p, r.Name(), r.Node().Identity().PublicKey())})
	return nil
}

// PostInfo is a stored post in the API's shape, for a room that need not be running.
func PostInfo(st *store.Store, p store.RoomPost, roomName string, roomKey [32]byte) api.RoomPost {
	author := [32]byte(p.Author)
	out := api.RoomPost{
		ID: p.ID, RoomID: p.RoomID, Author: hex.EncodeToString(p.Author), AuthorName: roomName, Own: author == roomKey,
		Text: p.Text, PostTimestamp: p.PostTimestamp, ReceivedAt: p.ReceivedAt.UTC().Format(time.RFC3339),
	}
	if !out.Own {
		out.AuthorName = server.PeerName(st, author)
	}
	return out
}

func (r *Room) setAllowReadOnly(on bool) string {
	if r.reconfigure == nil {
		return server.NoConfigChanges
	}
	return r.AfterReply(func() error {
		return r.reconfigure(func(c *config.RoomConfig) { c.AllowReadOnly = on })
	}, "OK")
}
