package ext4

import "testing"

func TestSetAttributes(t *testing.T) {
	fs, device := scratch(t, "canonical")
	file := ok(fs.Create(root(t, fs), []byte("mode"), ModeRegular|0o6755, 1, 2))
	stamp := Timestamp{Seconds: 1700000000, Nanos: 5}
	access := Timestamp{Seconds: 0, Nanos: 7}
	birth, hasBirth := file.Create, file.HasCreate
	originalType := file.Mode & modeTypeMask
	if err := fs.SetAttributes(file, AttributeChange{SetMode: true, Mode: 0o6754, SetUID: true, UID: ^uint32(0), SetGID: true, GID: 0x80000000,
		SetAccess: true, Access: access, SetModify: true, Modify: stamp}); err != nil {
		t.Fatal(err)
	}
	changed := lookupInode(t, fs, root(t, fs), "mode")
	if changed.Mode != ModeRegular|0o754 || changed.UID != ^uint32(0) || changed.GID != 0x80000000 || changed.Access != access || changed.Modify != stamp {
		t.Fatalf("metadata %+v", changed)
	}
	if changed.Change == file.Change {
		t.Fatal("change time kept")
	}
	if changed.Create != birth || changed.HasCreate != hasBirth || changed.Mode&modeTypeMask != originalType {
		t.Fatalf("type or birth changed: mode %o birth %+v", changed.Mode, changed.Create)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	reread := ok(mountScratch(ok(settled(device)), testClock()))
	again := lookupInode(t, reread, root(t, reread), "mode")
	if again.Mode != ModeRegular|0o754 || again.UID != ^uint32(0) || again.GID != 0x80000000 || again.Access != access || again.Modify != stamp {
		t.Fatalf("metadata after remount %+v", again)
	}
	if again.Create != birth || again.HasCreate != hasBirth {
		t.Fatalf("birth after remount %+v", again.Create)
	}
}

func TestSetAttributesNoOpAndWholeRequestValidation(t *testing.T) {
	fs, _ := scratch(t, "canonical")
	file := ok(fs.Create(root(t, fs), []byte("no-op"), ModeRegular|0o644, 10, 20))
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.SetAttributes(file, AttributeChange{}); err != nil {
		t.Fatal(err)
	}
	if fs.Pending() {
		t.Fatal("no-op dirtied filesystem")
	}
	current := lookupInode(t, fs, root(t, fs), "no-op")
	change := current.Change
	if err := fs.SetAttributes(current, AttributeChange{SetMode: true, Mode: uint16(current.Mode) & 0o7777,
		SetAccess: true, Access: current.Access, SetModify: true, Modify: current.Modify}); err != nil {
		t.Fatalf("same-value change: %v", err)
	}
	if fs.Pending() {
		t.Fatal("same-value change dirtied filesystem")
	}
	if after := lookupInode(t, fs, root(t, fs), "no-op"); after.Change != change {
		t.Fatalf("same-value change touched ctime: %+v -> %+v", change, after.Change)
	}
	before := *file
	bad := AttributeChange{SetUID: true, UID: 99, SetModify: true, Modify: Timestamp{Seconds: 1 << 40}}
	if err := fs.SetAttributes(file, bad); KindOf(err) != KindInvalid {
		t.Fatalf("unrepresentable timestamp: %v", err)
	}
	after := lookupInode(t, fs, root(t, fs), "no-op")
	if after.UID != before.UID || after.Change != before.Change || fs.Pending() {
		t.Fatalf("partial change: before %+v after %+v pending %v", before, after, fs.Pending())
	}
}

func TestSetAttributesTimestampBounds(t *testing.T) {
	fs, device := scratch(t, "canonical")
	file := ok(fs.Create(root(t, fs), []byte("times"), ModeRegular|0o640, 4, 5))
	low := Timestamp{Seconds: -1 << 31, Nanos: 999_999_999}
	high := Timestamp{Seconds: (3 << 32) + (1 << 31) - 1, Nanos: 999_999_999}
	if err := fs.SetAttributes(file, AttributeChange{SetAccess: true, Access: low, SetModify: true, Modify: high}); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	reread := ok(mountScratch(ok(settled(device)), testClock()))
	got := lookupInode(t, reread, root(t, reread), "times")
	if got.Access != low || got.Modify != high {
		t.Fatalf("bounds %+v %+v", got.Access, got.Modify)
	}
	epoch := Timestamp{Seconds: 0, Nanos: 0}
	if err := reread.SetAttributes(got, AttributeChange{SetAccess: true, Access: epoch, SetModify: true, Modify: epoch}); err != nil {
		t.Fatal(err)
	}
	if got := lookupInode(t, reread, root(t, reread), "times"); got.Access != epoch || got.Modify != epoch {
		t.Fatalf("epoch zero %+v %+v", got.Access, got.Modify)
	}
	if err := reread.Sync(); err != nil {
		t.Fatal(err)
	}
	for _, stamp := range []Timestamp{{Seconds: high.Seconds + 1}, {Seconds: low.Seconds - 1}, {Seconds: 1, Nanos: 1_000_000_000}} {
		before := gotStable(t, reread)
		beforeUID, beforeMode, beforeChange, beforeModify := before.UID, before.Mode, before.Change, before.Modify
		err := reread.SetAttributes(before, AttributeChange{SetUID: true, UID: 9, SetModify: true, Modify: stamp})
		if KindOf(err) != KindInvalid {
			t.Fatalf("%+v accepted: %v", stamp, err)
		}
		after := gotStable(t, reread)
		if after.UID != beforeUID || after.Mode != beforeMode || after.Change != beforeChange || after.Modify != beforeModify || reread.Pending() {
			t.Fatalf("%+v changed inode after rejection", stamp)
		}
	}
}

func gotStable(t *testing.T, fs *FS) *Inode {
	t.Helper()
	return lookupInode(t, fs, root(t, fs), "times")
}

func TestContentChangeClearsSetID(t *testing.T) {
	fs, _ := scratch(t, "canonical")
	file := ok(fs.Create(root(t, fs), []byte("content"), ModeRegular|0o6755, 1, 2))
	if _, err := fs.WriteFile(file, 0, []byte("x")); err != nil {
		t.Fatal(err)
	}
	changed := lookupInode(t, fs, root(t, fs), "content")
	if changed.Mode&0o6000 != 0 {
		t.Fatalf("write retained set-id: %o", changed.Mode)
	}
	if err := fs.SetAttributes(changed, AttributeChange{SetMode: true, Mode: 0o6755}); err != nil {
		t.Fatal(err)
	}
	changed = lookupInode(t, fs, root(t, fs), "content")
	if err := fs.Truncate(changed, 0); err != nil {
		t.Fatal(err)
	}
	changed = lookupInode(t, fs, root(t, fs), "content")
	if changed.Mode&0o6000 != 0 {
		t.Fatalf("truncate retained set-id: %o", changed.Mode)
	}
}
