package meshtext

import (
	"errors"
	"testing"

	meshcore "github.com/OwlShack/meshcore-go"
)

func TestParse_MatchesFirmware(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		ok   bool
	}{
		{"empty", "", true},
		{"plain with block padding", "hi\x00\x00\x00", true},
		{"tab, newline and return", "a\tb\r\nc", true},
		{"DEL is allowed", "a\x7f", true},
		{"two, three and four byte characters", "é€🦉\x00", true},
		{"extended attempt byte", "hi\x00\x04\x00\x00", true},
		{"surrogates pass, as in the firmware", "\xed\xa0\x80", true},
		{"attempt byte under 4", "hi\x00\x03\x00", false},
		{"attempt byte 0xFF", "hi\x00\xff\x00", false},
		{"bytes past the attempt", "hi\x00\x04\x01", false},
		{"bell", "hi\x07", false},
		{"escape", "\x1b[31m", false},
		{"lone continuation", "a\x80", false},
		{"overlong lead", "\xc0\x80", false},
		{"lead past U+10FFFF", "\xf5\x80\x80\x80", false},
		{"cut character", "a\xe2\x82", false},
		{"cut by the terminator", "\xe2\x82\x00", false},
	} {
		for kind, head := range map[string][]byte{
			"plain":  {1, 2, 3, 4, meshcore.TxtTypePlain << 2},
			"signed": {1, 2, 3, 4, meshcore.TxtTypeSignedPlain << 2, 0x01, 0xFF, 0x00, 0x80},
		} {
			_, err := Parse(append(head, tc.body...))
			if tc.ok && err != nil || !tc.ok && !errors.Is(err, ErrInvalidText) {
				t.Errorf("%s, %s: err %v, want ok %v", kind, tc.name, err, tc.ok)
			}
		}
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	for text, ok := range map[string]bool{"": true, "kia ora 🦉\n": true, "a\x07": false, "a\x00": false, "a\x00\x04": false, "\xff": false} {
		if err := Check(text); (err == nil) != ok {
			t.Errorf("Check(%q) = %v, want ok %v", text, err, ok)
		}
	}
}
