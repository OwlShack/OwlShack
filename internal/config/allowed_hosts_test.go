package config

import (
	"fmt"
	"testing"
)

func TestValidateAllowedHosts(t *testing.T) {
	ok := []string{"owl.example.com", "xn--wls-hoa.example", "my_owl.example", "a.b"}
	if err := (&Config{AllowedHosts: ok}).Validate(); err != nil {
		t.Errorf("%v: %v", ok, err)
	}
	many := make([]string, maxAllowedHosts+1)
	for i := range many {
		many[i] = fmt.Sprintf("h%d.example", i)
	}
	for _, bad := range [][]string{{""}, {"https://owl.example"}, {"owl.example:8080"}, {"*.example"}, {"Owl.example"}, {"owl.example/"}, {".example"}, {"owl.example."}, {"a b"}, {"a.example\nb.example"}, {"a.example", "a.example"}, many} {
		if err := (&Config{AllowedHosts: bad}).Validate(); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
