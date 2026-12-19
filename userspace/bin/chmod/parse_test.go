package main

import "testing"

func TestParseMode(t *testing.T) {
	for _, test := range []struct {
		text string
		mode uint16
		ok   bool
	}{{"000", 0, true}, {"644", 0o644, true}, {"4755", 0o4755, true}, {"7777", 0o7777, true}, {"", 0, false}, {"77", 0, false}, {"10000", 0, false}, {"888", 0, false}, {"+x", 0, false}} {
		mode, ok := parseMode([]byte(test.text))
		if mode != test.mode || ok != test.ok {
			t.Fatalf("%q: mode=%#o ok=%v", test.text, mode, ok)
		}
	}
}
