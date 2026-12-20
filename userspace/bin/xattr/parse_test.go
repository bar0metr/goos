package main

import (
	"bytes"
	"testing"
)

func args(values ...string) [][]byte {
	out := make([][]byte, len(values))
	for index, value := range values {
		out[index] = []byte(value)
	}
	return out
}

func TestParseArgs(t *testing.T) {
	got, ok := parseArgs(args("get", "-h", "-e", "user.a", "/f"))
	if !ok || got.command != commandGet || !got.noFollow || !got.hex || len(got.positional) != 2 || string(got.positional[0]) != "user.a" {
		t.Fatalf("get = %+v %v", got, ok)
	}
	got, ok = parseArgs(args("list", "-h", "/a", "/b"))
	if !ok || got.command != commandList || !got.noFollow || len(got.positional) != 2 {
		t.Fatalf("list = %+v %v", got, ok)
	}
	got, ok = parseArgs(args("set", "-c", "-e", "user.a", "-not-a-flag", "/f", "/g"))
	if !ok || got.command != commandSet || !got.create || got.replace || !got.hex || len(got.positional) != 4 || string(got.positional[1]) != "-not-a-flag" {
		t.Fatalf("set = %+v %v", got, ok)
	}
	got, ok = parseArgs(args("set", "-r", "user.a", "", "/f"))
	if !ok || !got.replace || len(got.positional[1]) != 0 {
		t.Fatalf("empty value = %+v %v", got, ok)
	}
	got, ok = parseArgs(args("remove", "user.a", "/f"))
	if !ok || got.command != commandRemove || len(got.positional) != 2 {
		t.Fatalf("remove = %+v %v", got, ok)
	}
}

func TestParseArgsRefusesMalformed(t *testing.T) {
	for _, bad := range [][][]byte{
		args("get", "user.a"),
		args("get", "-c", "user.a", "/f"),
		args("list", "-e", "/f"),
		args("set", "-c", "-r", "user.a", "v", "/f"),
		args("set", "user.a", "v"),
		args("remove", "user.a"),
		args("bogus", "user.a", "/f"),
		args("get", "-x", "user.a", "/f"),
	} {
		if _, ok := parseArgs(bad); ok {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestHexRoundTrip(t *testing.T) {
	source := []byte{0x00, 0x01, 0x7f, 0x80, 0xab, 0xcd, 0xef, 0xff}
	target := make([]byte, 2*len(source))
	size := encodeHex(source, target)
	if size != 16 || string(target) != "00017f80abcdefff" {
		t.Fatalf("encoded %q", target)
	}
	decoded := make([]byte, len(source))
	back, ok := decodeHex(target, decoded)
	if !ok || back != len(source) || !bytes.Equal(decoded, source) {
		t.Fatalf("decoded %x %v", decoded, ok)
	}
	upper := make([]byte, len(source))
	if n, ok := decodeHex([]byte("00017F80ABCDEFFF"), upper); !ok || n != len(source) || !bytes.Equal(upper, source) {
		t.Fatalf("uppercase hex rejected")
	}
	empty, ok := decodeHex(nil, decoded)
	if !ok || empty != 0 {
		t.Fatal("empty hex rejected")
	}
	for _, bad := range []string{"0", "zz", "0g", "000"} {
		if _, ok := decodeHex([]byte(bad), decoded); ok {
			t.Fatalf("accepted hex %q", bad)
		}
	}
	if _, ok := decodeHex([]byte("001122"), make([]byte, 2)); ok {
		t.Fatal("accepted hex too long for target")
	}
}
