package main

import "testing"

func TestParseGroupNumber(t *testing.T) {
	for _, text := range []string{"0", "4294967295"} {
		if _, ok := parseGroupNumber([]byte(text)); !ok {
			t.Fatal(text)
		}
	}
	for _, text := range []string{"", "-1", "+1", "4294967296", " 1"} {
		if _, ok := parseGroupNumber([]byte(text)); ok {
			t.Fatal(text)
		}
	}
}
