// Package meshtext stands in for the text check meshcore-go's ParseTextPlaintext and text sends will do; drop it when they return their own ErrInvalidText.
package meshtext

import (
	"errors"

	meshcore "github.com/OwlShack/meshcore-go"
)

// ErrInvalidText is text MeshCore 1.19 nodes drop without an answer.
var ErrInvalidText = errors.New("text has a control character or broken UTF-8, which MeshCore 1.19 nodes drop unanswered")

// Parse is meshcore.ParseTextPlaintext, refusing what the firmware drops.
func Parse(plaintext []byte) (meshcore.TextPlaintext, error) {
	m, err := meshcore.ParseTextPlaintext(plaintext)
	if err != nil {
		return m, err
	}
	start := 5 + len(m.Author)
	if !validTextAndPadding(plaintext[start:]) {
		return meshcore.TextPlaintext{}, ErrInvalidText
	}
	return m, nil
}

// Check refuses text to send that the firmware would drop, or cut at a NUL.
func Check(text string) error {
	for _, b := range []byte(text) {
		if b == 0 {
			return ErrInvalidText
		}
	}
	if !validTextAndPadding([]byte(text)) {
		return ErrInvalidText
	}
	return nil
}

// validTextAndPadding mirrors the firmware's isValidUtf8TextAndPadding (UTF8Helpers.h), which is looser than utf8.Valid on overlong and surrogate sequences.
func validTextAndPadding(data []byte) bool {
	for i := 0; i < len(data); {
		b := data[i]
		n := 1
		switch {
		case b == 0:
			return validPadding(data[i+1:])
		case b < 0x20 && b != '\t' && b != '\n' && b != '\r':
			return false
		case b <= 0x7F:
		case b >= 0xC2 && b <= 0xDF:
			n = 2
		case b >= 0xE0 && b <= 0xEF:
			n = 3
		case b >= 0xF0 && b <= 0xF4:
			n = 4
		default:
			return false
		}
		if i+n > len(data) {
			return false
		}
		for _, c := range data[i+1 : i+n] {
			if c&0xC0 != 0x80 {
				return false
			}
		}
		i += n
	}
	return true
}

// validPadding takes zeros, the first of which may be an extended attempt number instead.
func validPadding(pad []byte) bool {
	for i, b := range pad {
		if b != 0 && (i != 0 || b < 4 || b == 0xFF) {
			return false
		}
	}
	return true
}
