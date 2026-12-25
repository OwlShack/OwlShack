package meshtext

import "testing"

func TestCheck(t *testing.T) {
	t.Parallel()
	for text, ok := range map[string]bool{"": true, "kia ora 🦉\n": true, "a\x07": false, "a\x00": false, "a\x00\x04": false, "\xff": false} {
		if err := Check(text); (err == nil) != ok {
			t.Errorf("Check(%q) = %v, want ok %v", text, err, ok)
		}
	}
}
