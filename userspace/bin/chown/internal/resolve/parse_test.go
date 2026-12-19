package resolve

import "testing"

func TestNumericAndOwnerSpec(t *testing.T) {
	for _, text := range []string{"0", "4294967295"} {
		if _, ok := Numeric([]byte(text)); !ok {
			t.Fatal(text)
		}
	}
	for _, text := range []string{"", "-1", "+1", "4294967296", " 1"} {
		if _, ok := Numeric([]byte(text)); ok {
			t.Fatal(text)
		}
	}
	owner, group, ok := OwnerSpec([]byte("alice:staff"))
	if !ok || string(owner) != "alice" || string(group) != "staff" {
		t.Fatal(string(owner), string(group), ok)
	}
	for _, text := range []string{"", ":staff", "alice:", "a:b:c"} {
		if _, _, ok := OwnerSpec([]byte(text)); ok {
			t.Fatal(text)
		}
	}
}
