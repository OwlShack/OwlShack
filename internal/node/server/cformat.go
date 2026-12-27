package server

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// isValidNodeName mirrors the firmware isValidName, but also refuses an empty name, which this node cannot run under.
func isValidNodeName(s string) bool {
	return s != "" && !strings.ContainsAny(s, "[]\\:,?*")
}

// formatClock renders the firmware DateTime shape "HH:MM - D/M/YYYY UTC"; only the time is zero-padded.
func formatClock(t time.Time) string {
	t = t.UTC()
	return fmt.Sprintf("%02d:%02d - %d/%d/%d UTC", t.Hour(), t.Minute(), t.Day(), int(t.Month()), t.Year())
}

// FormatFloat renders like StrHelper::ftoa, always with a decimal point, so 915 reads "915.0" and nil reads "0.0".
func FormatFloat(f *float64) string {
	v := 0.0
	if f != nil {
		v = *f
	}
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.ContainsRune(s, '.') {
		s += ".0"
	}
	return s
}

func intPtrOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

// truncate is StrHelper::strncpy into a buffer of n+1 bytes: at most n bytes.
func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// CutText is truncate for text a 1.19 receiver must find valid: it drops a character the cut, or an earlier one, left unfinished.
func CutText(s string, n int) string {
	s = truncate(s, n)
	for i := 1; i <= min(utf8.UTFMax-1, len(s)); i++ {
		if b := s[len(s)-i]; utf8.RuneStart(b) {
			if b >= utf8.RuneSelf && !utf8.FullRuneInString(s[len(s)-i:]) {
				return s[:len(s)-i]
			}
			break
		}
	}
	return s
}

// Atoi is C atoi: leading whitespace, optional sign, then digits; 0 otherwise.
func Atoi(s string) int {
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	n := int(Digits(s))
	if neg {
		return -n
	}
	return n
}

// Digits is the firmware's _atoi: unsigned decimal digits from the start, no sign or whitespace, else 0.
func Digits(s string) uint32 {
	var n uint32
	for i := 0; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
		n = n*10 + uint32(s[i]-'0')
	}
	return n
}

// Atof is C atof: the longest leading decimal prefix, 0 when there is none.
func Atof(s string) float64 {
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	for i := len(s); i > 0; i-- {
		if f, err := strconv.ParseFloat(s[:i], 64); err == nil {
			return f
		}
	}
	return 0
}
