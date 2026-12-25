// Package meshtext checks text before it is stored or sent.
package meshtext

import (
	"errors"
	"strings"

	meshcore "github.com/OwlShack/meshcore-go"
)

// MaxRoomPost is the bytes a room keeps of a post: the firmware's strncpy into a 151-byte limit takes one less.
const MaxRoomPost = 150

// ErrInvalidText is text MeshCore 1.19 nodes drop without an answer.
var ErrInvalidText = errors.New("text has a control character or broken UTF-8, which MeshCore 1.19 nodes drop unanswered")

// Check refuses text the receiver would drop, or cut at a NUL.
func Check(text string) error {
	if strings.IndexByte(text, 0) >= 0 || !meshcore.ValidTextPlaintext(append(make([]byte, 5), text...)) {
		return ErrInvalidText
	}
	return nil
}
