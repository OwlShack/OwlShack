package config

import (
	"fmt"
	"testing"
)

func TestValidateEmbedSites(t *testing.T) {
	ok := []string{"http://homeassistant.local:8123", "https://ha.example.com", "http://192.168.1.5:8123", "http://ha"}
	if err := (&Config{EmbedSites: ok}).Validate(); err != nil {
		t.Errorf("%v: %v", ok, err)
	}
	many := make([]string, maxEmbedSites+1)
	for i := range many {
		many[i] = fmt.Sprintf("http://h%d.example", i)
	}
	for _, bad := range [][]string{
		{""}, {"*"}, {"https:"}, {"https://"}, {"ha.example"}, {"ftp://ha.example"}, {"http://*.example"}, {"http://*"}, {"HTTP://ha.example"}, {"http://Ha.example"},
		{"http://ha.example/"}, {"http://ha.example/x"}, {"http://ha.example:"}, {"http://ha.example:0"}, {"http://ha.example:65536"}, {"http://ha.example:*"}, {"http://ha.example:80:80"},
		{"http://ha.example *"}, {"http://ha.example; script-src *"}, {"http://ha.example\nhttp://b.example"}, {"http://u@ha.example"}, {"http://ha.example", "http://ha.example"}, many,
	} {
		if err := (&Config{EmbedSites: bad}).Validate(); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
