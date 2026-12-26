package ext4

import (
	"bytes"
	"strings"
	"testing"
)

// ---- shared helpers -------------------------------------------------------

func xattrMustName(t testing.TB, full string) XattrName {
	t.Helper()
	name, err := ParseXattrName([]byte(full))
	if err != nil {
		t.Fatalf("ParseXattrName(%q): %v", full, err)
	}
	return name
}

func xattrNewFile(t testing.TB, fs *FS, name string) *Inode {
	t.Helper()
	inode, err := fs.Create(root(t, fs), []byte(name), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return inode
}

func xattrReload(t testing.TB, fs *FS, inode *Inode) *Inode {
	t.Helper()
	next, err := fs.Inode(inode.Number)
	if err != nil {
		t.Fatalf("reload inode %d: %v", inode.Number, err)
	}
	if next.Generation != inode.Generation {
		t.Fatalf("inode %d generation changed: %d -> %d", inode.Number, inode.Generation, next.Generation)
	}
	return next
}

func xattrReadBlock(t testing.TB, device Device, block uint64, blockSize int) []byte {
	t.Helper()
	data := make([]byte, blockSize)
	if !device.ReadAt(block*uint64(blockSize), data) {
		t.Fatalf("read attribute block %d", block)
	}
	return data
}

func xattrReadRaw(t testing.TB, device Device, offset uint64, size int) []byte {
	t.Helper()
	data := make([]byte, size)
	if !device.ReadAt(offset, data) {
		t.Fatalf("read raw bytes at %d", offset)
	}
	return data
}

func xattrInodeOffset(t testing.TB, fs *FS, inode *Inode) int {
	t.Helper()
	group, index, err := fs.inodeLocation(inode.Number)
	if err != nil {
		t.Fatal(err)
	}
	desc, err := fs.group(group)
	if err != nil {
		t.Fatal(err)
	}
	return int(desc.InodeTable)*int(fs.blockSize) + int(index)*int(fs.sb.InodeSize)
}

func xattrBlockUnchangedExceptRefs(t testing.TB, before, after []byte, checksum bool) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("attribute block length %d -> %d", len(before), len(after))
	}
	for index := range before {
		if index >= 4 && index < 8 {
			continue
		}
		if checksum && index >= 0x10 && index < 0x14 {
			continue
		}
		if before[index] != after[index] {
			t.Fatalf("shared attribute block byte %d changed: %02x -> %02x", index, before[index], after[index])
		}
	}
}

func xattrShareBlock(t testing.TB, fs *FS, owners ...*Inode) uint64 {
	t.Helper()
	if len(owners) < 2 {
		t.Fatal("need at least two owners to share an attribute block")
	}
	var block uint64
	err := fs.mutate(func() error {
		first, err := fs.liveMatch(owners[0])
		if err != nil {
			return err
		}
		if first.FileACL == 0 {
			return fail(KindInvalid, "first owner has no attribute block")
		}
		block = first.FileACL
		if _, err := fs.reserve(4, 0); err != nil {
			return err
		}
		data, err := fs.stage(block)
		if err != nil {
			return err
		}
		refs := le32(data, 4)
		nextRefs := uint64(refs) + uint64(len(owners)-1)
		if refs == 0 || nextRefs > 0xffffffff {
			return corrupt("attribute block refcount invalid")
		}
		putLE32(data[4:], uint32(nextRefs))
		if fs.sb.HasMetadataCsum() {
			putLE32(data[0x10:], fs.xattrBlockChecksum(block, data))
		}
		perBlock := uint64(fs.blockSize / 512)
		for _, given := range owners[1:] {
			inode, err := fs.liveMatch(given)
			if err != nil {
				return err
			}
			if inode.FileACL != 0 || inode.Blocks512 != 0 {
				return fail(KindInvalid, "second owner is not empty")
			}
			inode.FileACL = block
			inode.Blocks512 += perBlock
			fs.touch(inode, "c")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("share attribute block: %v", err)
	}
	return block
}

// xattrRawEntry is one entry parsed directly from the volume bytes, without
// the production decoder, so layout, padding and hashes are checked
// independently.
type xattrRawEntry struct {
	index  uint8
	suffix []byte
	value  []byte
	offs   int
	size   int
	hash   uint32
}

func xattrParseRawArea(t testing.TB, entries []byte, base []byte, entryStart int) []xattrRawEntry {
	t.Helper()
	type parsedEntry struct {
		entry xattrRawEntry
		inum  uint32
	}
	var parsed []parsedEntry
	offset := 0
	for {
		if offset+4 > len(entries) {
			t.Fatalf("raw attribute list not terminated")
		}
		if le32(entries, offset) == 0 {
			break
		}
		if offset+xattrEntryHeader > len(entries) {
			t.Fatalf("raw attribute entry truncated at %d", offset)
		}
		nameLen := int(entries[offset])
		cost := xattrEntryHeader + round4(nameLen)
		if offset+cost > len(entries) {
			t.Fatalf("raw attribute name truncated at %d", offset)
		}
		for at := offset + xattrEntryHeader + nameLen; at < offset+cost; at++ {
			if entries[at] != 0 {
				t.Fatalf("raw attribute name padding nonzero at %d", at)
			}
		}
		entry := xattrRawEntry{
			index:  entries[offset+1],
			suffix: append([]byte(nil), entries[offset+xattrEntryHeader:offset+xattrEntryHeader+nameLen]...),
			offs:   int(le16(entries, offset+2)),
			size:   int(le32(entries, offset+8)),
			hash:   le32(entries, offset+12),
		}
		parsed = append(parsed, parsedEntry{entry: entry, inum: le32(entries, offset+4)})
		offset += cost
	}
	entriesEnd := entryStart + offset + 4
	covered := make([]bool, len(base))
	out := make([]xattrRawEntry, 0, len(parsed))
	for _, item := range parsed {
		entry := item.entry
		if item.inum == 0 && entry.size > 0 {
			padded := round4(entry.size)
			if entry.offs%4 != 0 {
				t.Fatalf("raw attribute value offset %d is not 4-aligned", entry.offs)
			}
			if entry.offs < entriesEnd || entry.offs > len(base) || padded > len(base)-entry.offs {
				t.Fatalf("raw attribute value [%d,%d) outside area end %d", entry.offs, entry.offs+padded, len(base))
			}
			entry.value = append([]byte(nil), base[entry.offs:entry.offs+entry.size]...)
			for at := entry.offs + entry.size; at < entry.offs+padded; at++ {
				if base[at] != 0 {
					t.Fatalf("raw attribute value padding nonzero at %d", at)
				}
			}
			for at := entry.offs; at < entry.offs+padded; at++ {
				if covered[at] {
					t.Fatalf("raw attribute values overlap at byte %d", at)
				}
				covered[at] = true
			}
		}
		out = append(out, entry)
	}
	for at := entriesEnd; at < len(base); at++ {
		if !covered[at] && base[at] != 0 {
			t.Fatalf("raw attribute unused byte %d is %02x, want zero padding", at, base[at])
		}
	}
	return out
}

// ---- name parsing and API semantics --------------------------------------

func TestParseXattrName(t *testing.T) {
	for _, tc := range []struct {
		full   string
		index  uint8
		suffix string
	}{
		{"user.small", 1, "small"},
		{"trusted.secret", 4, "secret"},
		{"security.selinux", 6, "selinux"},
		{"system.thing", 7, "thing"},
		{"system.posix_acl_access", 2, ""},
		{"system.posix_acl_default", 3, ""},
		{"system.richacl", 8, ""},
		{"system.posix_acl_access.extra", 7, "posix_acl_access.extra"},
		{"user.a\xffb", 1, "a\xffb"},
	} {
		got, err := ParseXattrName([]byte(tc.full))
		if err != nil {
			t.Fatalf("ParseXattrName(%q): %v", tc.full, err)
		}
		if got.Index != tc.index || string(got.Suffix) != tc.suffix {
			t.Fatalf("ParseXattrName(%q) = {%d,%q}, want {%d,%q}", tc.full, got.Index, got.Suffix, tc.index, tc.suffix)
		}
	}
	full := []byte("user.copy")
	got, err := ParseXattrName(full)
	if err != nil {
		t.Fatal(err)
	}
	full[5] = 'X'
	if string(got.Suffix) != "copy" {
		t.Fatalf("suffix aliases the input: %q", got.Suffix)
	}
	longest := append([]byte("user."), bytes.Repeat([]byte{'a'}, MaxXattrName-5)...)
	if _, err := ParseXattrName(longest); err != nil {
		t.Fatalf("255-byte name refused: %v", err)
	}
	if _, err := ParseXattrName(append(longest, 'a')); KindOf(err) != KindNameTooLong {
		t.Fatalf("256-byte name: %v", err)
	}
	for _, tc := range []struct {
		full string
		kind Kind
	}{
		{"user.", KindInvalid},
		{"trusted.", KindInvalid},
		{"security.", KindInvalid},
		{"system.", KindInvalid},
		{"user.a\x00b", KindInvalid},
		{"\x00user.a", KindInvalid},
		{"other.a", KindUnsupported},
		{"", KindUnsupported},
		{"User.a", KindUnsupported},
		{strings.Repeat("a", 256), KindNameTooLong},
	} {
		if _, err := ParseXattrName([]byte(tc.full)); KindOf(err) != tc.kind {
			t.Fatalf("ParseXattrName(%q): got %v, want %v", tc.full, err, tc.kind)
		}
	}
}

func TestXattrSetGetListRemove(t *testing.T) {
	fs, device := scratch(t, "canonical")
	inode := xattrNewFile(t, fs, "attrs")
	userAlpha := xattrMustName(t, "user.alpha")
	userBeta := xattrMustName(t, "user.beta")
	if names, err := fs.XattrList(inode); err != nil || len(names) != 0 {
		t.Fatalf("new inode attributes: %v %v", names, err)
	}
	if _, err := fs.XattrGet(inode, userAlpha); KindOf(err) != KindNoAttr {
		t.Fatalf("missing get: %v", err)
	}
	if err := fs.XattrRemove(inode, userAlpha); KindOf(err) != KindNoAttr {
		t.Fatalf("missing remove: %v", err)
	}
	creation := xattrReload(t, fs, inode)
	if err := fs.XattrSet(inode, userAlpha, []byte("one"), 0); err != nil {
		t.Fatal(err)
	}
	if !fs.Pending() {
		t.Fatal("set left no pending transaction")
	}
	current := xattrReload(t, fs, inode)
	if current.FileACL != 0 {
		t.Fatalf("small attribute used an external block %d", current.FileACL)
	}
	if current.Change == creation.Change {
		t.Fatal("set did not change ctime")
	}
	if value, err := fs.XattrGet(current, userAlpha); err != nil || string(value) != "one" {
		t.Fatalf("get: %q %v", value, err)
	}
	wantKind(t, fs.XattrSet(current, userAlpha, []byte("other"), XattrCreate), KindExists)
	wantKind(t, fs.XattrSet(current, userAlpha, []byte("other"), XattrCreate|XattrReplace), KindExists)
	wantKind(t, fs.XattrSet(current, userBeta, []byte("other"), XattrReplace), KindNoAttr)
	wantKind(t, fs.XattrSet(current, userBeta, []byte("other"), XattrCreate|XattrReplace), KindNoAttr)
	if err := fs.XattrSet(current, userAlpha, []byte("two"), XattrReplace); err != nil {
		t.Fatal(err)
	}
	current = xattrReload(t, fs, inode)
	if value, err := fs.XattrGet(current, userAlpha); err != nil || string(value) != "two" {
		t.Fatalf("replaced get: %q %v", value, err)
	}
	if err := fs.XattrSet(current, userBeta, []byte{}, XattrCreate); err != nil {
		t.Fatalf("empty value set: %v", err)
	}
	current = xattrReload(t, fs, inode)
	if value, err := fs.XattrGet(current, userBeta); err != nil || len(value) != 0 {
		t.Fatalf("empty value get: %x %v", value, err)
	}
	acl := xattrMustName(t, "system.posix_acl_access")
	aclValue := []byte{1, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}
	if err := fs.XattrSet(current, acl, aclValue, 0); err != nil {
		t.Fatalf("ACL round-trip set: %v", err)
	}
	current = xattrReload(t, fs, inode)
	if value, err := fs.XattrGet(current, acl); err != nil || !bytes.Equal(value, aclValue) {
		t.Fatalf("ACL get: %x %v", value, err)
	}
	trusted := xattrMustName(t, "trusted.label")
	if err := fs.XattrSet(current, trusted, []byte("opaque"), 0); err != nil {
		t.Fatal(err)
	}
	current = xattrReload(t, fs, inode)
	names, err := fs.XattrList(current)
	if err != nil {
		t.Fatal(err)
	}
	wantNames := []XattrName{userBeta, userAlpha, acl, trusted}
	if len(names) != len(wantNames) {
		t.Fatalf("list %v, want %v", names, wantNames)
	}
	for index := range names {
		if names[index].Index != wantNames[index].Index || !bytes.Equal(names[index].Suffix, wantNames[index].Suffix) {
			t.Fatalf("list[%d] = %+v, want %+v", index, names[index], wantNames[index])
		}
	}
	legacy, err := fs.Xattrs(current)
	if err != nil || len(legacy) != 4 {
		t.Fatalf("old Xattrs compatibility: %v %v", legacy, err)
	}
	if err := fs.XattrRemove(current, userBeta); err != nil {
		t.Fatal(err)
	}
	current = xattrReload(t, fs, inode)
	if _, err := fs.XattrGet(current, userBeta); KindOf(err) != KindNoAttr {
		t.Fatalf("removed get: %v", err)
	}
	for _, name := range []XattrName{userAlpha, acl, trusted} {
		if err := fs.XattrRemove(current, name); err != nil {
			t.Fatalf("remove %v: %v", name, err)
		}
		current = xattrReload(t, fs, inode)
	}
	if names, err := fs.XattrList(current); err != nil || len(names) != 0 {
		t.Fatalf("list after removing all: %v %v", names, err)
	}
	cleared := xattrReload(t, fs, inode)
	start := goodOldIsize + int(cleared.ExtraIsize)
	if le32(cleared.raw, start) == xattrMagic {
		t.Fatal("empty attribute area kept the magic")
	}
	syncCheck(t, fs, device)

	big := make([]byte, MaxXattrValue+1)
	wantKind(t, fs.XattrSet(cleared, userAlpha, big, 0), KindInvalid)
	for _, flags := range []XattrFlags{4, 0x80} {
		wantKind(t, fs.XattrSet(cleared, userAlpha, []byte("x"), flags), KindInvalid)
	}
	// Both flags apply the existing-attribute rule: Create wins on an
	// existing name, Replace reports NoAttr for a missing one.
	wantKind(t, fs.XattrSet(cleared, userAlpha, []byte("x"), XattrCreate|XattrReplace), KindNoAttr)
	for _, bad := range []struct {
		name XattrName
		kind Kind
	}{
		{XattrName{Index: 1}, KindInvalid},
		{XattrName{Index: 1, Suffix: []byte("a\x00b")}, KindInvalid},
		{XattrName{Index: 1, Suffix: bytes.Repeat([]byte{'a'}, 256)}, KindNameTooLong},
		{XattrName{Index: 5, Suffix: []byte("x")}, KindUnsupported},
		{XattrName{Index: 0, Suffix: []byte("x")}, KindUnsupported},
		{XattrName{Index: 2, Suffix: []byte("x")}, KindInvalid},
	} {
		wantKind(t, fs.XattrSet(cleared, bad.name, []byte("x"), 0), bad.kind)
		_, err := fs.XattrGet(cleared, bad.name)
		wantKind(t, err, bad.kind)
		wantKind(t, fs.XattrRemove(cleared, bad.name), bad.kind)
	}
	if fs.Pending() {
		t.Fatal("rejected calls dirtied the filesystem")
	}
	if names, err := fs.XattrList(cleared); err != nil || len(names) != 0 {
		t.Fatalf("attributes appeared after rejected calls: %v %v", names, err)
	}
}

func TestXattrNoOps(t *testing.T) {
	fs, device := scratch(t, "canonical")
	inode := xattrNewFile(t, fs, "noop")
	name := xattrMustName(t, "user.same")
	if err := fs.XattrSet(inode, name, []byte("value"), 0); err != nil {
		t.Fatal(err)
	}
	syncCheck(t, fs, device)
	if fs.Pending() {
		t.Fatal("sync left a pending transaction")
	}
	current := xattrReload(t, fs, inode)
	saved := append([]byte(nil), device.data...)
	if err := fs.XattrSet(current, name, []byte("value"), 0); err != nil {
		t.Fatalf("same-value set: %v", err)
	}
	if fs.Pending() {
		t.Fatal("same-value set dirtied the filesystem")
	}
	after := xattrReload(t, fs, inode)
	if after.Change != current.Change || after.FileACL != current.FileACL || after.Blocks512 != current.Blocks512 {
		t.Fatalf("same-value set changed inode: %+v -> %+v", current, after)
	}
	if !bytes.Equal(device.data, saved) {
		t.Fatal("same-value set wrote the device")
	}
	if err := fs.XattrSet(current, name, []byte("value"), XattrReplace); err != nil {
		t.Fatalf("replace same value: %v", err)
	}
	if fs.Pending() {
		t.Fatal("replace same value dirtied the filesystem")
	}
	wantKind(t, fs.XattrSet(current, name, []byte("value"), XattrCreate|XattrReplace), KindExists)
	if fs.Pending() {
		t.Fatal("both flags on an existing attribute dirtied the filesystem")
	}
	wantKind(t, fs.XattrSet(current, name, []byte("different"), XattrCreate), KindExists)
	if fs.Pending() {
		t.Fatal("CREATE on an existing attribute dirtied the filesystem")
	}
	missing := xattrMustName(t, "user.missing")
	wantKind(t, fs.XattrRemove(current, missing), KindNoAttr)
	if fs.Pending() {
		t.Fatal("removing a missing attribute dirtied the filesystem")
	}
	wantKind(t, fs.XattrSet(current, missing, []byte("value"), XattrReplace), KindNoAttr)
	if fs.Pending() {
		t.Fatal("REPLACE on a missing attribute dirtied the filesystem")
	}
	wantKind(t, fs.XattrSet(current, missing, []byte("value"), XattrCreate|XattrReplace), KindNoAttr)
	if fs.Pending() {
		t.Fatal("both flags on a missing attribute dirtied the filesystem")
	}
	if !bytes.Equal(device.data, saved) {
		t.Fatal("rejected operations wrote the device")
	}
	checkVolume(t, device)
}

func TestXattrReadOnlyAndStale(t *testing.T) {
	ro := mount(t, fixture(t, "canonical"))
	hello := resolve(t, ro, "/hello.txt")
	names, err := ro.XattrList(hello)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0].Index != 1 || string(names[0].Suffix) != "large" ||
		names[1].Index != 1 || string(names[1].Suffix) != "small" {
		t.Fatalf("fixture attributes %+v", names)
	}
	if value, err := ro.XattrGet(hello, names[0]); err != nil || !bytes.Equal(value, bytes.Repeat([]byte{'x'}, 600)) {
		t.Fatalf("large get: %d bytes, %v", len(value), err)
	}
	if value, err := ro.XattrGet(hello, names[1]); err != nil || string(value) != "inline-value" {
		t.Fatalf("small get: %q %v", value, err)
	}
	if _, err := ro.XattrGet(hello, xattrMustName(t, "user.missing")); KindOf(err) != KindNoAttr {
		t.Fatalf("missing read-only get: %v", err)
	}
	wantKind(t, ro.XattrSet(hello, xattrMustName(t, "user.x"), []byte("v"), 0), KindReadOnly)
	wantKind(t, ro.XattrRemove(hello, names[1]), KindReadOnly)
	if ro.Pending() {
		t.Fatal("read-only attribute call left pending state")
	}

	fs, _ := scratch(t, "canonical")
	first := xattrNewFile(t, fs, "stale")
	if err := fs.Unlink(root(t, fs), []byte("stale")); err != nil {
		t.Fatal(err)
	}
	second := xattrNewFile(t, fs, "other")
	if second.Number != first.Number || second.Generation == first.Generation {
		t.Fatalf("inode reuse: %d/%d generations %d/%d", second.Number, first.Number, second.Generation, first.Generation)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	wantKind(t, fs.XattrSet(first, xattrMustName(t, "user.x"), []byte("v"), 0), KindStale)
	wantKind(t, fs.XattrRemove(first, xattrMustName(t, "user.x")), KindStale)
	if fs.Pending() {
		t.Fatal("stale attribute call left pending state")
	}
}

// ---- placement, repack, hashes, geometry --------------------------------

func TestXattrPlacementBoundary(t *testing.T) {
	fs, device := scratch(t, "canonical")
	inode := xattrNewFile(t, fs, "boundary")
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	current := xattrReload(t, fs, inode)
	bodyCap := int(fs.sb.InodeSize) - (goodOldIsize + int(current.ExtraIsize) + 4)
	name := xattrMustName(t, "user.a")
	entryCost := xattrEntryHeader + round4(len(name.Suffix))
	bodyMax := bodyCap - entryCost - 4
	if bodyCap != 92 || bodyMax != 68 {
		t.Fatalf("fixture body geometry: cap %d, max value %d", bodyCap, bodyMax)
	}
	bodyValue := bytes.Repeat([]byte{'a'}, bodyMax)
	if err := fs.XattrSet(current, name, bodyValue, 0); err != nil {
		t.Fatalf("boundary inline set: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	current = xattrReload(t, fs, inode)
	if current.FileACL != 0 || current.Blocks512 != 0 {
		t.Fatalf("inline boundary used external storage: block %d sectors %d", current.FileACL, current.Blocks512)
	}
	start := goodOldIsize + int(current.ExtraIsize)
	if le32(current.raw, start) != xattrMagic {
		t.Fatal("inline attributes have no body magic")
	}
	bodyRaw := xattrParseRawArea(t, current.raw[start+4:], current.raw[start+4:], 0)
	if len(bodyRaw) != 1 || string(bodyRaw[0].suffix) != "a" || !bytes.Equal(bodyRaw[0].value, bodyValue) || bodyRaw[0].hash != 0 {
		t.Fatalf("inline raw layout: %+v", bodyRaw)
	}
	freeBase, _ := fs.freeCounts()
	blockSize := int(fs.blockSize)

	// One byte over the inline boundary migrates to a fresh external block.
	externalValue := bytes.Repeat([]byte{'b'}, bodyMax+1)
	if err := fs.XattrSet(current, name, externalValue, 0); err != nil {
		t.Fatalf("inline to external set: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	current = xattrReload(t, fs, inode)
	if current.FileACL == 0 || current.Blocks512 != uint64(fs.blockSize/512) {
		t.Fatalf("external boundary: block %d sectors %d", current.FileACL, current.Blocks512)
	}
	if le32(current.raw, start) == xattrMagic {
		t.Fatal("body magic survived migration to the external block")
	}
	if freeNow, _ := fs.freeCounts(); freeNow != freeBase-1 {
		t.Fatalf("external allocation free blocks %d, want %d", freeNow, freeBase-1)
	}
	block := current.FileACL
	blockData := xattrReadBlock(t, device, block, blockSize)
	if le32(blockData, 0) != xattrMagic || le32(blockData, 4) != 1 || le32(blockData, 8) != 1 {
		t.Fatal("external block header wrong")
	}
	if fs.sb.HasMetadataCsum() && fs.xattrBlockChecksum(block, blockData) != le32(blockData, 0x10) {
		t.Fatal("external block checksum wrong")
	}
	blockRaw := xattrParseRawArea(t, blockData[xattrBlockHeader:], blockData, xattrBlockHeader)
	if len(blockRaw) != 1 || string(blockRaw[0].suffix) != "a" || !bytes.Equal(blockRaw[0].value, externalValue) {
		t.Fatalf("external raw layout: %+v", blockRaw)
	}
	entryHash := xattrEntryHash([]byte("a"), externalValue)
	if blockRaw[0].hash != entryHash || le32(blockData, 0x0c) != xattrBlockHash([]uint32{entryHash}) {
		t.Fatalf("external hashes: e_hash %08x, want %08x; h_hash %08x", blockRaw[0].hash, entryHash, le32(blockData, 0x0c))
	}

	// Back below the boundary frees the block and restores the counts.
	if err := fs.XattrSet(current, name, bodyValue, 0); err != nil {
		t.Fatalf("external to inline set: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	current = xattrReload(t, fs, inode)
	if current.FileACL != 0 || current.Blocks512 != 0 {
		t.Fatalf("back inline: block %d sectors %d", current.FileACL, current.Blocks512)
	}
	if freeNow, _ := fs.freeCounts(); freeNow != freeBase {
		t.Fatalf("freed attribute block: free %d, want %d", freeNow, freeBase)
	}
	if le32(current.raw, start) != xattrMagic {
		t.Fatal("back inline attributes have no body magic")
	}

	// Remove the only attribute; the body magic goes and nothing leaks.
	if err := fs.XattrRemove(current, name); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	current = xattrReload(t, fs, inode)
	if current.FileACL != 0 || current.Blocks512 != 0 || le32(current.raw, start) == xattrMagic {
		t.Fatal("removing all attributes left state behind")
	}

	// Largest single external value: padded value plus header, entry and
	// terminator must fit the block; one byte more is refused before any
	// reservation or write.
	maxFile := xattrNewFile(t, fs, "maxext")
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	maxInode := xattrReload(t, fs, maxFile)
	blockMax := blockSize - xattrBlockHeader - entryCost - 4
	if blockMax != 4040 {
		t.Fatalf("block max value %d, want 4040", blockMax)
	}
	maxValue := bytes.Repeat([]byte{'m'}, blockMax)
	if err := fs.XattrSet(maxInode, name, maxValue, 0); err != nil {
		t.Fatalf("max external set: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	maxInode = xattrReload(t, fs, maxFile)
	if maxInode.FileACL == 0 {
		t.Fatal("max external attribute stayed inline")
	}
	if value, err := fs.XattrGet(maxInode, name); err != nil || !bytes.Equal(value, maxValue) {
		t.Fatalf("max external get: %d bytes, %v", len(value), err)
	}
	saved := append([]byte(nil), device.data...)
	before := maxInode
	wantKind(t, fs.XattrSet(maxInode, name, append(maxValue, 'm'), 0), KindNoSpace)
	if fs.Pending() {
		t.Fatal("oversized external value left pending state")
	}
	if !bytes.Equal(device.data, saved) {
		t.Fatal("oversized external value wrote the device")
	}
	after := xattrReload(t, fs, maxFile)
	if after.Change != before.Change || after.FileACL != before.FileACL || after.Blocks512 != before.Blocks512 {
		t.Fatal("oversized external value changed the inode")
	}
	checkVolume(t, device)

	empty := xattrNewFile(t, fs, "overflow")
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	saved = append([]byte(nil), device.data...)
	wantKind(t, fs.XattrSet(empty, name, make([]byte, blockMax+1), 0), KindNoSpace)
	if fs.Pending() || !bytes.Equal(device.data, saved) {
		t.Fatal("overflowing new attribute changed state")
	}
	checkVolume(t, device)
}

func TestXattrCanonicalRepack(t *testing.T) {
	fs, device := scratch(t, "canonical")
	inode := xattrNewFile(t, fs, "repack")
	b := xattrMustName(t, "user.b")
	aa := xattrMustName(t, "user.aa")
	ccc := xattrMustName(t, "user.ccc")
	if err := fs.XattrSet(inode, b, bytes.Repeat([]byte{'b'}, 300), 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.XattrSet(inode, aa, bytes.Repeat([]byte{'a'}, 300), 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.XattrSet(inode, ccc, []byte("small"), 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	current := xattrReload(t, fs, inode)
	if current.FileACL == 0 {
		t.Fatal("expected an external attribute block")
	}
	// Linux canonical order for same index is name length first, then
	// bytes: "b" (1) before "aa" (2) before "ccc" (3).
	names, err := fs.XattrList(current)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 3 || string(names[0].Suffix) != "b" || string(names[1].Suffix) != "aa" || string(names[2].Suffix) != "ccc" {
		t.Fatalf("canonical list order %+v", names)
	}
	start := goodOldIsize + int(current.ExtraIsize)
	bodyRaw := xattrParseRawArea(t, current.raw[start+4:], current.raw[start+4:], 0)
	if len(bodyRaw) != 1 || string(bodyRaw[0].suffix) != "ccc" || string(bodyRaw[0].value) != "small" || bodyRaw[0].hash != 0 {
		t.Fatalf("repack body: %+v", bodyRaw)
	}
	blockData := xattrReadBlock(t, device, current.FileACL, int(fs.blockSize))
	blockRaw := xattrParseRawArea(t, blockData[xattrBlockHeader:], blockData, xattrBlockHeader)
	if len(blockRaw) != 2 || string(blockRaw[0].suffix) != "b" || string(blockRaw[1].suffix) != "aa" {
		t.Fatalf("repack block order: %+v", blockRaw)
	}
	hashes := []uint32{blockRaw[0].hash, blockRaw[1].hash}
	if blockRaw[0].hash != xattrEntryHash([]byte("b"), bytes.Repeat([]byte{'b'}, 300)) ||
		blockRaw[1].hash != xattrEntryHash([]byte("aa"), bytes.Repeat([]byte{'a'}, 300)) ||
		le32(blockData, 0x0c) != xattrBlockHash(hashes) {
		t.Fatal("repack block hashes wrong")
	}
	if blockRaw[0].offs <= blockRaw[1].offs {
		t.Fatalf("values not packed downward in entry order: %d, %d", blockRaw[0].offs, blockRaw[1].offs)
	}
	// Shrinking all three values makes the whole set fit the inode body:
	// the external block is released and the body is canonically ordered.
	for _, pair := range []struct {
		name  XattrName
		value []byte
	}{{b, []byte("1")}, {aa, []byte("2")}, {ccc, []byte("3")}} {
		if err := fs.XattrSet(current, pair.name, pair.value, 0); err != nil {
			t.Fatalf("repack %+v: %v", pair.name, err)
		}
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	current = xattrReload(t, fs, inode)
	if current.FileACL != 0 || current.Blocks512 != 0 {
		t.Fatalf("repacked attributes still external: block %d sectors %d", current.FileACL, current.Blocks512)
	}
	bodyRaw = xattrParseRawArea(t, current.raw[start+4:], current.raw[start+4:], 0)
	if len(bodyRaw) != 3 || string(bodyRaw[0].suffix) != "b" || string(bodyRaw[1].suffix) != "aa" ||
		string(bodyRaw[2].suffix) != "ccc" || string(bodyRaw[0].value) != "1" ||
		string(bodyRaw[1].value) != "2" || string(bodyRaw[2].value) != "3" {
		t.Fatalf("repacked inline body: %+v", bodyRaw)
	}
	for index := range bodyRaw {
		if bodyRaw[index].hash != 0 {
			t.Fatalf("body entry %d has nonzero hash %08x", index, bodyRaw[index].hash)
		}
	}
	if err := fs.XattrRemove(current, aa); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	current = xattrReload(t, fs, inode)
	bodyRaw = xattrParseRawArea(t, current.raw[start+4:], current.raw[start+4:], 0)
	if len(bodyRaw) != 2 || string(bodyRaw[0].suffix) != "b" || string(bodyRaw[1].suffix) != "ccc" {
		t.Fatalf("body after middle removal: %+v", bodyRaw)
	}
}

func TestXattrPlannerGeometry(t *testing.T) {
	for _, blockSize := range []int{1024, 2048, 4096} {
		entryCost := xattrEntryHeader + round4(1)
		blockMax := blockSize - xattrBlockHeader - entryCost - 4
		for _, tc := range []struct {
			inodeSize int
			extra     int
		}{{128, 0}, {256, 32}, {512, 32}, {1024, 32}} {
			if tc.inodeSize > blockSize {
				continue
			}
			bodyCap := tc.inodeSize - (goodOldIsize + tc.extra + 4)
			bodyMax := bodyCap - entryCost - 4
			if bodyMax >= 0 {
				value := bytes.Repeat([]byte{'v'}, bodyMax)
				plan, err := planXattrLayout([]xattrEntry{{index: 1, suffix: []byte("a"), value: value}}, blockSize, tc.inodeSize, tc.extra)
				if err != nil {
					t.Fatalf("%d/%d body boundary: %v", blockSize, tc.inodeSize, err)
				}
				if len(plan.body) != 1 || len(plan.block) != 0 {
					t.Fatalf("%d/%d body boundary placed body=%d block=%d", blockSize, tc.inodeSize, len(plan.body), len(plan.block))
				}
			}
			plan, err := planXattrLayout([]xattrEntry{{index: 1, suffix: []byte("a"), value: bytes.Repeat([]byte{'v'}, blockMax)}}, blockSize, tc.inodeSize, tc.extra)
			if err != nil {
				t.Fatalf("%d/%d block max: %v", blockSize, tc.inodeSize, err)
			}
			if len(plan.body) != 0 || len(plan.block) != 1 {
				t.Fatalf("%d/%d block max placed body=%d block=%d", blockSize, tc.inodeSize, len(plan.body), len(plan.block))
			}
			if _, err := planXattrLayout([]xattrEntry{{index: 1, suffix: []byte("a"), value: bytes.Repeat([]byte{'v'}, blockMax+1)}}, blockSize, tc.inodeSize, tc.extra); KindOf(err) != KindNoSpace {
				t.Fatalf("%d/%d block overflow: %v", blockSize, tc.inodeSize, err)
			}
		}
		fake := &FS{blockSize: uint32(blockSize), sb: &Superblock{}}
		value := bytes.Repeat([]byte{'g'}, blockMax)
		data := make([]byte, blockSize)
		entry := xattrEntry{index: 1, suffix: []byte("a"), value: value}
		if err := writeXattrBlock(fake, 123, data, []xattrEntry{entry}, 1); err != nil {
			t.Fatalf("%d write block: %v", blockSize, err)
		}
		if le32(data, 0) != xattrMagic || le32(data, 4) != 1 || le32(data, 8) != 1 {
			t.Fatalf("%d block header wrong", blockSize)
		}
		raw := xattrParseRawArea(t, data[xattrBlockHeader:], data, xattrBlockHeader)
		if len(raw) != 1 || !bytes.Equal(raw[0].value, value) {
			t.Fatalf("%d block layout wrong", blockSize)
		}
		hash := xattrEntryHash([]byte("a"), value)
		if raw[0].hash != hash || le32(data, 0x0c) != xattrBlockHash([]uint32{hash}) {
			t.Fatalf("%d block hash wrong", blockSize)
		}
		if raw[0].offs != blockSize-round4(blockMax) {
			t.Fatalf("%d block value offset %d", blockSize, raw[0].offs)
		}
	}
}

func TestXattrSmallBlockNotPromoted(t *testing.T) {
	image := fixture(t, "blockmap-1k")
	before := append([]byte(nil), image.data...)
	ro, err := Mount(image, Options{})
	if err != nil {
		t.Fatalf("1 KiB read-only mount: %v", err)
	}
	if ro.Status().Negotiation.Support != ReadOnly {
		t.Fatalf("1 KiB volume negotiated %v", ro.Status().Negotiation.Support)
	}
	device := &scratchDevice{data: append([]byte(nil), before...)}
	if _, err := mountScratch(device, testClock()); err == nil {
		t.Fatal("1 KiB volume became writable")
	} else if KindOf(err) != KindReadOnly && KindOf(err) != KindUnsupported {
		t.Fatalf("1 KiB writable mount: %v", err)
	}
	if !bytes.Equal(device.data, before) {
		t.Fatal("refused small-block writable mount changed the image")
	}
}

// ---- unknown/ACL preservation and ea_inode fail-closed --------------------

func TestXattrUnknownAndACLPreserved(t *testing.T) {
	fs, device := scratch(t, "canonical")
	inode := xattrNewFile(t, fs, "policy")
	acl := xattrMustName(t, "system.posix_acl_access")
	aclDefault := xattrMustName(t, "system.posix_acl_default")
	rich := xattrMustName(t, "system.richacl")
	trusted := xattrMustName(t, "trusted.label")
	security := xattrMustName(t, "security.selinux")
	system := xattrMustName(t, "system.custom")
	aclValue := bytes.Repeat([]byte{0x12}, 300)
	values := map[uint8][]byte{}
	for _, pair := range []struct {
		name  XattrName
		value []byte
	}{
		{acl, aclValue},
		{aclDefault, []byte{0, 1, 2, 3}},
		{rich, []byte{9, 8, 7, 6, 5}},
		{trusted, []byte("trusted-value")},
		{security, []byte("selinux-context")},
		{system, []byte("system-value")},
	} {
		if err := fs.XattrSet(inode, pair.name, pair.value, 0); err != nil {
			t.Fatalf("set index %d: %v", pair.name.Index, err)
		}
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	current := xattrReload(t, fs, inode)
	for _, pair := range []struct {
		name  XattrName
		value []byte
	}{
		{acl, aclValue},
		{aclDefault, []byte{0, 1, 2, 3}},
		{rich, []byte{9, 8, 7, 6, 5}},
		{trusted, []byte("trusted-value")},
		{security, []byte("selinux-context")},
		{system, []byte("system-value")},
	} {
		value, err := fs.XattrGet(current, pair.name)
		if err != nil || !bytes.Equal(value, pair.value) {
			t.Fatalf("get index %d: %x %v", pair.name.Index, value, err)
		}
		values[pair.name.Index] = pair.value
	}
	names, err := fs.XattrList(current)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 6 || names[0].Index != 2 || len(names[0].Suffix) != 0 || names[1].Index != 3 ||
		names[2].Index != 4 || names[3].Index != 6 || names[4].Index != 7 || names[5].Index != 8 {
		t.Fatalf("ACL/privileged list order: %+v", names)
	}
	if current.FileACL == 0 {
		t.Fatal("large ACL value did not create a block")
	}
	blockData := xattrReadBlock(t, device, current.FileACL, int(fs.blockSize))
	blockRaw := xattrParseRawArea(t, blockData[xattrBlockHeader:], blockData, xattrBlockHeader)
	foundACL := false
	for index := range blockRaw {
		if blockRaw[index].index == 2 {
			foundACL = true
			if len(blockRaw[index].suffix) != 0 || !bytes.Equal(blockRaw[index].value, aclValue) {
				t.Fatalf("ACL block entry wrong: %+v", blockRaw[index])
			}
			if blockRaw[index].hash != xattrEntryHash(nil, aclValue) {
				t.Fatal("empty-name ACL hash wrong")
			}
		}
	}
	if !foundACL {
		t.Fatalf("ACL entry not in block: %+v", blockRaw)
	}
	legacy, err := fs.Xattrs(current)
	if err != nil || len(legacy) != 6 {
		t.Fatalf("old Xattrs on ACL set: %d %v", len(legacy), err)
	}
	// Preserve all privileged entries across repack operations of other
	// attributes.
	if err := fs.XattrSet(current, xattrMustName(t, "user.extra"), bytes.Repeat([]byte{'e'}, 60), 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.XattrRemove(current, system); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	current = xattrReload(t, fs, inode)
	for _, pair := range []struct {
		index uint8
		name  XattrName
	}{
		{2, acl}, {3, aclDefault}, {4, trusted}, {6, security}, {8, rich},
	} {
		index, name := pair.index, pair.name
		value, err := fs.XattrGet(current, name)
		if err != nil || !bytes.Equal(value, values[index]) {
			t.Fatalf("preserved index %d: %x %v", index, value, err)
		}
	}
}

func TestXattrUnknownPreservedAcrossCOW(t *testing.T) {
	fs, device := scratch(t, "canonical")
	a := xattrNewFile(t, fs, "unk-a")
	b := xattrNewFile(t, fs, "unk-b")
	name := xattrMustName(t, "user.shared")
	sharedValue := bytes.Repeat([]byte{'s'}, 300)
	if err := fs.XattrSet(a, name, sharedValue, 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	block := xattrShareBlock(t, fs, a, b)
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	// Turn the block entry into an unknown valid index (5 = Lustre): the
	// index does not participate in the entry or block hash.
	blockSize := int(fs.blockSize)
	blockOff := block * uint64(blockSize)
	rawBlock := device.data[blockOff : blockOff+uint64(blockSize)]
	if le32(rawBlock, 4) != 2 || rawBlock[32+xattrEntryHeader] != 's' {
		t.Fatal("unexpected shared block layout")
	}
	rawBlock[32+1] = 5
	if fs.sb.HasMetadataCsum() {
		putLE32(rawBlock[0x10:], fs.xattrBlockChecksum(block, rawBlock))
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatal(err)
	}
	a = lookupInode(t, fs, root(t, fs), "unk-a")
	b = lookupInode(t, fs, root(t, fs), "unk-b")
	unknown := XattrName{Index: 5, Suffix: []byte("shared")}
	names, err := fs.XattrList(a)
	if err != nil || len(names) != 1 || names[0].Index != 5 || string(names[0].Suffix) != "shared" {
		t.Fatalf("unknown list: %+v %v", names, err)
	}
	if _, err := fs.XattrGet(a, unknown); KindOf(err) != KindUnsupported {
		t.Fatalf("unknown get: %v", err)
	}
	wantKind(t, fs.XattrSet(a, unknown, []byte("x"), 0), KindUnsupported)
	wantKind(t, fs.XattrRemove(a, unknown), KindUnsupported)
	checkVolume(t, device)
	oldBlockBefore := append([]byte(nil), rawBlock...)
	other := xattrMustName(t, "user.other")
	otherValue := bytes.Repeat([]byte{'o'}, 320)
	if err := fs.XattrSet(a, other, otherValue, 0); err != nil {
		t.Fatalf("mutation with unknown entry: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	a = lookupInode(t, fs, root(t, fs), "unk-a")
	b = lookupInode(t, fs, root(t, fs), "unk-b")
	if a.FileACL == 0 || a.FileACL == block || b.FileACL != block {
		t.Fatalf("COW with unknown entry: a %d b %d old %d", a.FileACL, b.FileACL, block)
	}
	state, err := fs.decodeXattrs(a)
	if err != nil {
		t.Fatal(err)
	}
	foundUnknown := false
	foundOther := false
	for _, record := range state.block.entries {
		if record.index == 5 && string(record.suffix) == "shared" && bytes.Equal(record.value, sharedValue) {
			foundUnknown = true
		}
		if record.index == 1 && string(record.suffix) == "other" && bytes.Equal(record.value, otherValue) {
			foundOther = true
		}
	}
	if !foundUnknown || !foundOther {
		t.Fatalf("COW lost entries: %+v", state.block.entries)
	}
	oldBlockAfter := xattrReadBlock(t, device, block, blockSize)
	if le32(oldBlockAfter, 4) != 1 {
		t.Fatalf("old shared block refcount %d", le32(oldBlockAfter, 4))
	}
	xattrBlockUnchangedExceptRefs(t, oldBlockBefore, oldBlockAfter, fs.sb.HasMetadataCsum())
	peerNames, err := fs.XattrList(b)
	if err != nil || len(peerNames) != 1 || peerNames[0].Index != 5 || string(peerNames[0].Suffix) != "shared" {
		t.Fatalf("peer lost unknown entry: %+v %v", peerNames, err)
	}
	legacy, err := fs.Xattrs(b)
	if KindOf(err) != KindUnsupported || legacy != nil {
		t.Fatalf("old Xattrs on unknown entry: %v %v", legacy, err)
	}
}

func TestXattrEAInodeFailClosed(t *testing.T) {
	fs, device := scratch(t, "canonical")
	inode := xattrNewFile(t, fs, "ea")
	name := xattrMustName(t, "user.big")
	value := bytes.Repeat([]byte{'e'}, 300)
	if err := fs.XattrSet(inode, name, value, 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	inode = xattrReload(t, fs, inode)
	block := inode.FileACL
	blockOff := block * uint64(fs.blockSize)
	rawBlock := device.data[blockOff : blockOff+uint64(fs.blockSize)]
	putLE32(rawBlock[32+4:], 7)
	if fs.sb.HasMetadataCsum() {
		putLE32(rawBlock[0x10:], fs.xattrBlockChecksum(block, rawBlock))
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	if err := verifyVolume(device); err != nil {
		t.Fatalf("ea_inode image rejected by checker: %v", err)
	}
	ro, err := Mount(device, Options{})
	if err != nil {
		t.Fatal(err)
	}
	roInode := resolve(t, ro, "/ea")
	names, err := ro.XattrList(roInode)
	if err != nil || len(names) != 1 || string(names[0].Suffix) != "big" {
		t.Fatalf("ea list: %+v %v", names, err)
	}
	if _, err := ro.XattrGet(roInode, name); KindOf(err) != KindUnsupported {
		t.Fatalf("ea get: %v", err)
	}
	if _, err := ro.XattrGet(roInode, xattrMustName(t, "user.missing")); KindOf(err) != KindNoAttr {
		t.Fatalf("missing get beside ea entry: %v", err)
	}
	legacy, err := ro.Xattrs(roInode)
	if err != nil || len(legacy) != 1 || legacy[0].InodeValue != 7 || len(legacy[0].Value) != 0 {
		t.Fatalf("old Xattrs ea entry: %+v %v", legacy, err)
	}
	rw, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatal(err)
	}
	rwInode := resolve(t, rw, "/ea")
	saved := append([]byte(nil), device.data...)
	wantKind(t, rw.XattrSet(rwInode, name, []byte("x"), 0), KindUnsupported)
	wantKind(t, rw.XattrSet(rwInode, xattrMustName(t, "user.other"), []byte("y"), 0), KindUnsupported)
	wantKind(t, rw.XattrRemove(rwInode, name), KindUnsupported)
	wantKind(t, rw.XattrRemove(rwInode, xattrMustName(t, "user.other")), KindNoAttr)
	if rw.Pending() {
		t.Fatal("ea_inode mutation left pending state")
	}
	if !bytes.Equal(device.data, saved) {
		t.Fatal("ea_inode mutation wrote the device")
	}
}

// ---- shared COW, refcounts, release, unlink ------------------------------

func TestXattrSharedCOWAndRelease(t *testing.T) {
	fs, device := scratch(t, "canonical")
	a := xattrNewFile(t, fs, "cow-a")
	b := xattrNewFile(t, fs, "cow-b")
	name := xattrMustName(t, "user.shared")
	oldValue := bytes.Repeat([]byte{'o'}, 300)
	newValue := bytes.Repeat([]byte{'n'}, 300)
	if err := fs.XattrSet(a, name, oldValue, 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	block := xattrShareBlock(t, fs, a, b)
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	blockSize := int(fs.blockSize)
	sectors := uint64(fs.blockSize / 512)
	a = xattrReload(t, fs, a)
	b = xattrReload(t, fs, b)
	if a.FileACL != block || b.FileACL != block || a.Blocks512 != sectors || b.Blocks512 != sectors {
		t.Fatalf("shared setup: a %d/%d b %d/%d block %d", a.FileACL, a.Blocks512, b.FileACL, b.Blocks512, block)
	}
	freeBase, _ := fs.freeCounts()
	oldBlockBefore := xattrReadBlock(t, device, block, blockSize)

	// COW: changing a's attribute allocates a new block, leaves the old
	// block's entries and values byte-exact and only drops its refcount.
	if err := fs.XattrSet(a, name, newValue, 0); err != nil {
		t.Fatalf("shared COW set: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	a = xattrReload(t, fs, a)
	b = xattrReload(t, fs, b)
	newBlock := a.FileACL
	if newBlock == 0 || newBlock == block || b.FileACL != block {
		t.Fatalf("COW layout: a %d b %d old %d", newBlock, b.FileACL, block)
	}
	if a.Blocks512 != sectors || b.Blocks512 != sectors {
		t.Fatalf("COW sector accounting: a %d b %d, want %d", a.Blocks512, b.Blocks512, sectors)
	}
	if freeNow, _ := fs.freeCounts(); freeNow != freeBase-1 {
		t.Fatalf("COW allocation changed free blocks to %d, want %d", freeNow, freeBase-1)
	}
	oldBlockAfter := xattrReadBlock(t, device, block, blockSize)
	if le32(oldBlockAfter, 4) != 1 {
		t.Fatalf("old shared block refcount %d, want 1", le32(oldBlockAfter, 4))
	}
	xattrBlockUnchangedExceptRefs(t, oldBlockBefore, oldBlockAfter, fs.sb.HasMetadataCsum())
	if fs.sb.HasMetadataCsum() && fs.xattrBlockChecksum(block, oldBlockAfter) != le32(oldBlockAfter, 0x10) {
		t.Fatal("old shared block checksum not resealed")
	}
	newData := xattrReadBlock(t, device, newBlock, blockSize)
	raw := xattrParseRawArea(t, newData[xattrBlockHeader:], newData, xattrBlockHeader)
	if le32(newData, 4) != 1 || len(raw) != 1 || !bytes.Equal(raw[0].value, newValue) {
		t.Fatalf("new COW block: refs %d raw %+v", le32(newData, 4), raw)
	}
	if got, err := fs.XattrGet(a, name); err != nil || !bytes.Equal(got, newValue) {
		t.Fatalf("a after COW: %x %v", got, err)
	}
	if got, err := fs.XattrGet(b, name); err != nil || !bytes.Equal(got, oldValue) {
		t.Fatalf("peer after COW: %x %v", got, err)
	}

	// b's block is exclusive now: changing b rewrites it in place.
	exclusiveValue := bytes.Repeat([]byte{'q'}, 310)
	if err := fs.XattrSet(b, name, exclusiveValue, 0); err != nil {
		t.Fatalf("exclusive rewrite: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	b = xattrReload(t, fs, b)
	a = xattrReload(t, fs, a)
	if b.FileACL != block || b.Blocks512 != sectors {
		t.Fatalf("exclusive rewrite moved the block: %d sectors %d", b.FileACL, b.Blocks512)
	}
	if freeNow, _ := fs.freeCounts(); freeNow != freeBase-1 {
		t.Fatalf("exclusive rewrite changed free blocks to %d", freeNow)
	}
	rewritten := xattrReadBlock(t, device, block, blockSize)
	raw = xattrParseRawArea(t, rewritten[xattrBlockHeader:], rewritten, xattrBlockHeader)
	if le32(rewritten, 4) != 1 || len(raw) != 1 || !bytes.Equal(raw[0].value, exclusiveValue) {
		t.Fatalf("exclusive rewrite content: refs %d raw %+v", le32(rewritten, 4), raw)
	}
	if got, err := fs.XattrGet(a, name); err != nil || !bytes.Equal(got, newValue) {
		t.Fatalf("a's own block after b rewrite: %x %v", got, err)
	}
	// Removing each owner frees its block; totals return to the baseline.
	if err := fs.XattrRemove(a, name); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	a = xattrReload(t, fs, a)
	if a.FileACL != 0 || a.Blocks512 != 0 {
		t.Fatalf("removed owner a kept block %d sectors %d", a.FileACL, a.Blocks512)
	}
	if freeNow, _ := fs.freeCounts(); freeNow != freeBase {
		t.Fatalf("freeing a's block gave %d free, want %d", freeNow, freeBase)
	}
	if err := fs.XattrRemove(b, name); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	b = xattrReload(t, fs, b)
	if b.FileACL != 0 || b.Blocks512 != 0 {
		t.Fatalf("removed owner b kept block %d sectors %d", b.FileACL, b.Blocks512)
	}
	if freeNow, _ := fs.freeCounts(); freeNow != freeBase+1 {
		t.Fatalf("final free %d, want %d", freeNow, freeBase+1)
	}

	// Removing the last attribute from one of two sharers decrements the
	// refcount without touching the old block's entries or values; the last
	// owner then frees it.
	c := xattrNewFile(t, fs, "drop-a")
	d := xattrNewFile(t, fs, "drop-b")
	dropName := xattrMustName(t, "user.drop")
	dropValue := bytes.Repeat([]byte{'d'}, 250)
	if err := fs.XattrSet(c, dropName, dropValue, 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	dropBlock := xattrShareBlock(t, fs, c, d)
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	c = xattrReload(t, fs, c)
	d = xattrReload(t, fs, d)
	freeDrop, _ := fs.freeCounts()
	dropBefore := xattrReadBlock(t, device, dropBlock, blockSize)
	if err := fs.XattrRemove(c, dropName); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	c = xattrReload(t, fs, c)
	d = xattrReload(t, fs, d)
	if c.FileACL != 0 || c.Blocks512 != 0 || d.FileACL != dropBlock || d.Blocks512 != sectors {
		t.Fatalf("decrement release: c %d/%d d %d/%d", c.FileACL, c.Blocks512, d.FileACL, d.Blocks512)
	}
	if freeNow, _ := fs.freeCounts(); freeNow != freeDrop {
		t.Fatalf("decrement changed free blocks: %d, want %d", freeNow, freeDrop)
	}
	dropAfter := xattrReadBlock(t, device, dropBlock, blockSize)
	if le32(dropAfter, 4) != 1 {
		t.Fatalf("drop block refcount %d, want 1", le32(dropAfter, 4))
	}
	xattrBlockUnchangedExceptRefs(t, dropBefore, dropAfter, fs.sb.HasMetadataCsum())
	if got, err := fs.XattrGet(d, dropName); err != nil || !bytes.Equal(got, dropValue) {
		t.Fatalf("remaining sharer value: %x %v", got, err)
	}
	if err := fs.XattrRemove(d, dropName); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	d = xattrReload(t, fs, d)
	if d.FileACL != 0 || d.Blocks512 != 0 {
		t.Fatalf("last sharer kept block %d sectors %d", d.FileACL, d.Blocks512)
	}
	if freeNow, _ := fs.freeCounts(); freeNow != freeDrop+1 {
		t.Fatalf("last sharer free blocks %d, want %d", freeNow, freeDrop+1)
	}
}

func TestXattrUnlinkRefcounts(t *testing.T) {
	fs, device := scratch(t, "canonical")
	a := xattrNewFile(t, fs, "link-a")
	b := xattrNewFile(t, fs, "link-b")
	name := xattrMustName(t, "user.shared")
	value := bytes.Repeat([]byte{'u'}, 300)
	if err := fs.XattrSet(a, name, value, 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	block := xattrShareBlock(t, fs, a, b)
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	freeBase, _ := fs.freeCounts()
	blockBefore := xattrReadBlock(t, device, block, int(fs.blockSize))
	if err := fs.Unlink(root(t, fs), []byte("link-b")); err != nil {
		t.Fatalf("unlink sharer: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	blockAfter := xattrReadBlock(t, device, block, int(fs.blockSize))
	if le32(blockAfter, 4) != 1 {
		t.Fatalf("unlink decrement refcount %d, want 1", le32(blockAfter, 4))
	}
	xattrBlockUnchangedExceptRefs(t, blockBefore, blockAfter, fs.sb.HasMetadataCsum())
	if freeNow, _ := fs.freeCounts(); freeNow != freeBase {
		t.Fatalf("unlink decrement free blocks %d, want %d", freeNow, freeBase)
	}
	a = lookupInode(t, fs, root(t, fs), "link-a")
	if got, err := fs.XattrGet(a, name); err != nil || !bytes.Equal(got, value) {
		t.Fatalf("survivor after unlink: %x %v", got, err)
	}
	if err := fs.Unlink(root(t, fs), []byte("link-a")); err != nil {
		t.Fatalf("unlink last owner: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	if freeNow, _ := fs.freeCounts(); freeNow != freeBase+1 {
		t.Fatalf("unlink last owner free blocks %d, want %d", freeNow, freeBase+1)
	}
}

// ---- corruption and checker ----------------------------------------------

type xattrCorruptFixture struct {
	image       []byte
	fs          *FS
	inode       *Inode
	block       uint64
	blockSize   int
	inodeOffset int
	inodeSize   int
	bodyStart   int
}

func newXattrCorruptFixture(t *testing.T) *xattrCorruptFixture {
	t.Helper()
	fs, device := scratch(t, "canonical")
	inode := xattrNewFile(t, fs, "victim")
	for _, pair := range []struct {
		name  string
		value []byte
	}{
		{"user.dupe", []byte("body")},
		{"user.big1", bytes.Repeat([]byte{'a'}, 300)},
		{"user.big2", bytes.Repeat([]byte{'b'}, 400)},
	} {
		if err := fs.XattrSet(inode, xattrMustName(t, pair.name), pair.value, 0); err != nil {
			t.Fatalf("fixture set %s: %v", pair.name, err)
		}
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	inode = xattrReload(t, fs, inode)
	if inode.FileACL == 0 {
		t.Fatal("fixture has no external attribute block")
	}
	state, err := fs.decodeXattrs(inode)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.body) != 1 || string(state.body[0].suffix) != "dupe" || len(state.block.entries) != 2 {
		t.Fatalf("fixture layout: body %d block %d", len(state.body), len(state.block.entries))
	}
	fixture := &xattrCorruptFixture{
		fs:          fs,
		inode:       inode,
		block:       inode.FileACL,
		blockSize:   int(fs.blockSize),
		inodeOffset: xattrInodeOffset(t, fs, inode),
		inodeSize:   int(fs.sb.InodeSize),
		bodyStart:   goodOldIsize + int(inode.ExtraIsize),
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	fixture.image = append([]byte(nil), device.data...)
	return fixture
}

func (fixture *xattrCorruptFixture) device() *scratchDevice {
	return &scratchDevice{data: append([]byte(nil), fixture.image...)}
}

func (fixture *xattrCorruptFixture) editBlock(t *testing.T, device *scratchDevice, edit func(data []byte)) {
	t.Helper()
	off := fixture.block * uint64(fixture.blockSize)
	data := device.data[off : off+uint64(fixture.blockSize)]
	edit(data)
	if fixture.fs.sb.HasMetadataCsum() {
		putLE32(data[0x10:], fixture.fs.xattrBlockChecksum(fixture.block, data))
	}
}

func (fixture *xattrCorruptFixture) editBlockNoChecksum(t *testing.T, device *scratchDevice, edit func(data []byte)) {
	t.Helper()
	off := fixture.block * uint64(fixture.blockSize)
	edit(device.data[off : off+uint64(fixture.blockSize)])
}

func (fixture *xattrCorruptFixture) editInode(t *testing.T, device *scratchDevice, edit func(raw []byte)) {
	t.Helper()
	raw := append([]byte(nil), device.data[fixture.inodeOffset:fixture.inodeOffset+fixture.inodeSize]...)
	edit(raw)
	if fixture.fs.sb.HasMetadataCsum() {
		crc, high := fixture.fs.inodeChecksum(fixture.inode, raw)
		putLE16(raw[inodeChecksumLo:], uint16(crc))
		if high {
			putLE16(raw[inodeChecksumHi:], uint16(crc>>16))
		}
	}
	copy(device.data[fixture.inodeOffset:fixture.inodeOffset+fixture.inodeSize], raw)
}

func xattrExpectCorruptRead(t *testing.T, device *scratchDevice) {
	t.Helper()
	fs, err := Mount(device, Options{})
	if err != nil {
		t.Fatalf("read-only mount of corrupt xattr image: %v", err)
	}
	inode := resolve(t, fs, "/victim")
	if _, err := fs.XattrList(inode); KindOf(err) != KindCorrupt {
		t.Fatalf("XattrList: got %v, want corrupt", err)
	}
	if _, err := fs.XattrGet(inode, xattrMustName(t, "user.big1")); KindOf(err) != KindCorrupt {
		t.Fatalf("XattrGet: got %v, want corrupt", err)
	}
	if _, err := fs.Xattrs(inode); KindOf(err) != KindCorrupt {
		t.Fatalf("legacy Xattrs: got %v, want corrupt", err)
	}
}

func xattrExpectCorruptMutation(t *testing.T, device *scratchDevice) {
	t.Helper()
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("writable mount of corrupt xattr image: %v", err)
	}
	inode := resolve(t, fs, "/victim")
	saved := append([]byte(nil), device.data...)
	if err := fs.XattrSet(inode, xattrMustName(t, "user.other"), []byte("value"), 0); KindOf(err) != KindCorrupt {
		t.Fatalf("XattrSet: got %v, want corrupt", err)
	}
	if fs.Pending() {
		t.Fatal("corrupt xattr set left a pending transaction")
	}
	if !bytes.Equal(device.data, saved) {
		t.Fatal("corrupt xattr set wrote the device")
	}
	if err := fs.XattrRemove(inode, xattrMustName(t, "user.big1")); KindOf(err) != KindCorrupt {
		t.Fatalf("XattrRemove: got %v, want corrupt", err)
	}
	if fs.Pending() || !bytes.Equal(device.data, saved) {
		t.Fatal("corrupt xattr remove changed state")
	}
}

func TestXattrCorruptCases(t *testing.T) {
	fixture := newXattrCorruptFixture(t)
	for _, tc := range []struct {
		name string
		edit func(*testing.T, *xattrCorruptFixture, *scratchDevice)
	}{
		{"block-magic", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { putLE32(data[0:], 0) })
		}},
		{"block-h-blocks", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { putLE32(data[8:], 2) })
		}},
		{"block-refcount-zero", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { putLE32(data[4:], 0) })
		}},
		{"block-checksum", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlockNoChecksum(t, d, func(data []byte) { data[0x20] ^= 1 })
		}},
		{"block-value-past-end", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { putLE16(data[32+2:], uint16(f.blockSize-10)) })
		}},
		{"block-value-overlaps-entries", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { putLE16(data[32+2:], 0) })
		}},
		{"block-values-overlap", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { putLE16(data[32+2:], le16(data, 52+2)) })
		}},
		{"block-value-size-above-limit", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { putLE32(data[32+8:], MaxXattrValue+1) })
		}},
		{"block-duplicate-with-body", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { copy(data[32+xattrEntryHeader:], []byte("dupe")) })
		}},
		{"block-duplicate-inside", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { copy(data[52+xattrEntryHeader:], []byte("big1")) })
		}},
		{"block-nul-suffix", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { data[32+xattrEntryHeader] = 0 })
		}},
		{"block-empty-non-acl-suffix", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { data[32] = 0 })
		}},
		{"block-index-zero", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { data[32+1] = 0 })
		}},
		{"block-unterminated", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { data[32+20+20] = 1 })
		}},
		{"body-value-overlaps-entries", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editInode(t, d, func(raw []byte) { putLE16(raw[f.bodyStart+4+2:], 0) })
		}},
		{"body-index-zero", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editInode(t, d, func(raw []byte) { raw[f.bodyStart+4+1] = 0 })
		}},
		{"body-nul-suffix", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editInode(t, d, func(raw []byte) { raw[f.bodyStart+4+xattrEntryHeader] = 0 })
		}},
		{"body-unterminated", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editInode(t, d, func(raw []byte) { raw[f.bodyStart+4+20] = 1 })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			device := fixture.device()
			tc.edit(t, fixture, device)
			xattrExpectCorruptRead(t, device)
			xattrExpectCorruptMutation(t, device)
		})
	}
}

// TestXattrACLSuffixFailClosed checks malformed ACL/richacl entries whose
// on-disk suffix is non-empty. They must fail closed as corrupt on every
// read path (new and legacy) and on every mutation, without rewriting or
// preserving the malformed entry. Valid ACL entries with empty suffixes are
// still accepted.
func TestXattrACLSuffixFailClosed(t *testing.T) {
	fixture := newXattrCorruptFixture(t)
	for _, tc := range []struct {
		name  string
		where string
		index byte
		edit  func(*testing.T, *xattrCorruptFixture, *scratchDevice)
	}{
		{"body-index-2", "body", 2, func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editInode(t, d, func(raw []byte) { raw[f.bodyStart+4+1] = 2 })
		}},
		{"body-index-3", "body", 3, func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editInode(t, d, func(raw []byte) { raw[f.bodyStart+4+1] = 3 })
		}},
		{"body-index-8", "body", 8, func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editInode(t, d, func(raw []byte) { raw[f.bodyStart+4+1] = 8 })
		}},
		{"block-index-2", "block", 2, func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { data[32+1] = 2 })
		}},
		{"block-index-3", "block", 3, func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { data[32+1] = 3 })
		}},
		{"block-index-8", "block", 8, func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { data[52+1] = 8 })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			device := fixture.device()
			tc.edit(t, fixture, device)
			xattrExpectCorruptRead(t, device)
			if err := verifyVolume(device); err == nil {
				t.Fatalf("verifyVolume accepted malformed ACL suffix in %s", tc.where)
			}
			xattrExpectCorruptMutation(t, device)
		})
	}
	t.Run("empty-acl-suffix-still-valid", func(t *testing.T) {
		fs, device := scratch(t, "canonical")
		inode := xattrNewFile(t, fs, "valid-acl")
		for _, pair := range []struct {
			index byte
			value []byte
		}{
			{2, []byte{1, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}},
			{3, []byte{2, 0, 0, 0}},
			{8, []byte{8, 7, 6, 5}},
		} {
			name := XattrName{Index: pair.index}
			if err := fs.XattrSet(inode, name, pair.value, 0); err != nil {
				t.Fatalf("set valid ACL index %d: %v", pair.index, err)
			}
			current := xattrReload(t, fs, inode)
			if got, err := fs.XattrGet(current, name); err != nil || !bytes.Equal(got, pair.value) {
				t.Fatalf("get valid ACL index %d: %x %v", pair.index, got, err)
			}
		}
		current := xattrReload(t, fs, inode)
		names, err := fs.XattrList(current)
		if err != nil || len(names) != 3 || names[0].Index != 2 || len(names[0].Suffix) != 0 ||
			names[1].Index != 3 || len(names[1].Suffix) != 0 || names[2].Index != 8 || len(names[2].Suffix) != 0 {
			t.Fatalf("valid ACL list: %+v %v", names, err)
		}
		if legacy, err := fs.Xattrs(current); err != nil || len(legacy) != 3 {
			t.Fatalf("valid ACL legacy list: %d %v", len(legacy), err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		checkVolume(t, device)
	})
}

func TestXattrVerifyVolumeCatchesDamage(t *testing.T) {
	fixture := newXattrCorruptFixture(t)
	if err := verifyVolume(fixture.device()); err != nil {
		t.Fatalf("valid fixture rejected: %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*testing.T, *xattrCorruptFixture, *scratchDevice)
	}{
		{"checksum", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlockNoChecksum(t, d, func(data []byte) { data[0x20] ^= 1 })
		}},
		{"refcount-mismatch", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { putLE32(data[4:], 2) })
		}},
		{"entry-hash", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { data[3396] ^= 1 })
		}},
		{"header-hash", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { putLE32(data[0x0c:], 0x12345678) })
		}},
		{"unsorted-entries", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) {
				var first [20]byte
				copy(first[:], data[32:52])
				copy(data[32:52], data[52:72])
				copy(data[52:72], first[:])
			})
		}},
		{"body-acl-suffix", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editInode(t, d, func(raw []byte) { raw[f.bodyStart+4+1] = 2 })
		}},
		{"block-acl-suffix", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) { data[32+1] = 8 })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			device := fixture.device()
			tc.edit(t, fixture, device)
			if err := verifyVolume(device); err == nil {
				t.Fatalf("verifyVolume accepted %s", tc.name)
			}
		})
	}
}

func TestXattrDropBlockZeroRefs(t *testing.T) {
	fixture := newXattrCorruptFixture(t)
	device := fixture.device()
	fixture.editBlock(t, device, func(data []byte) { putLE32(data[4:], 0) })
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("writable mount: %v", err)
	}
	inode := resolve(t, fs, "/victim")
	saved := append([]byte(nil), device.data...)
	err = fs.mutate(func() error {
		live, err := fs.liveMatch(inode)
		if err != nil {
			return err
		}
		if _, err := fs.reserve(2, 0); err != nil {
			return err
		}
		return fs.dropXattrBlock(live)
	})
	wantKind(t, err, KindCorrupt)
	if fs.Pending() {
		t.Fatal("failed zero-refcount drop left pending state")
	}
	if !bytes.Equal(device.data, saved) {
		t.Fatal("failed zero-refcount drop wrote the device")
	}
}

func TestXattrParserLimits(t *testing.T) {
	build := func(buffer []byte, at int, index byte, name []byte, offs int, size int) int {
		buffer[at] = byte(len(name))
		buffer[at+1] = index
		putLE16(buffer[at+2:], uint16(offs))
		putLE32(buffer[at+8:], uint32(size))
		copy(buffer[at+xattrEntryHeader:], name)
		return at + xattrEntryHeader + round4(len(name))
	}
	// 256 entries are accepted; a 257th is refused.
	for _, count := range []int{256, 257} {
		buffer := make([]byte, count*16+4)
		for index := 0; index < count; index++ {
			buffer[index*16] = 0
			buffer[index*16+1] = uint8(xattrIndexACLAccess)
		}
		records, err := parseXattrEntries(buffer, buffer, 0, xattrWhereInode)
		if count == 256 {
			if err != nil || len(records) != 256 {
				t.Fatalf("256 entries: %d %v", len(records), err)
			}
		} else if KindOf(err) != KindCorrupt {
			t.Fatalf("257 entries: %d %v", len(records), err)
		}
	}
	if _, err := parseXattrEntries([]byte{1, 2, 3, 4}, []byte{1, 2, 3, 4}, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
		t.Fatalf("unterminated list: %v", err)
	}
	if _, err := parseXattrEntries(nil, nil, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
		t.Fatalf("empty list: %v", err)
	}
	truncated := make([]byte, 16)
	truncated[0] = 5
	truncated[1] = 1
	if _, err := parseXattrEntries(truncated, truncated, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
		t.Fatalf("truncated name: %v", err)
	}
	shortTerm := make([]byte, 23)
	build(shortTerm, 0, 1, []byte("a"), 0, 0)
	if _, err := parseXattrEntries(shortTerm, shortTerm, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
		t.Fatalf("truncated terminator: %v", err)
	}
	nulName := make([]byte, 64)
	end := build(nulName, 0, 1, []byte("a\x00b"), 0, 0)
	putLE32(nulName[end:], 0)
	if _, err := parseXattrEntries(nulName, nulName, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
		t.Fatalf("NUL in name: %v", err)
	}
	zeroIndex := make([]byte, 64)
	end = build(zeroIndex, 0, 0, []byte("a"), 0, 0)
	putLE32(zeroIndex[end:], 0)
	if _, err := parseXattrEntries(zeroIndex, zeroIndex, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
		t.Fatalf("zero index: %v", err)
	}
	emptyNonACL := make([]byte, 64)
	end = build(emptyNonACL, 0, 1, nil, 0, 0)
	putLE32(emptyNonACL[end:], 0)
	if _, err := parseXattrEntries(emptyNonACL, emptyNonACL, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
		t.Fatalf("empty non-ACL name: %v", err)
	}
	aclEmpty := make([]byte, 64)
	end = build(aclEmpty, 0, uint8(xattrIndexACLAccess), nil, 0, 0)
	putLE32(aclEmpty[end:], 0)
	records, err := parseXattrEntries(aclEmpty, aclEmpty, 0, xattrWhereInode)
	if err != nil || len(records) != 1 || len(records[0].suffix) != 0 {
		t.Fatalf("empty ACL name: %+v %v", records, err)
	}
	for _, index := range []byte{2, 3, 8} {
		aclWithSuffix := make([]byte, 64)
		end = build(aclWithSuffix, 0, index, []byte("x"), 0, 0)
		putLE32(aclWithSuffix[end:], 0)
		if _, err := parseXattrEntries(aclWithSuffix, aclWithSuffix, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
			t.Fatalf("ACL index %d with suffix: %v", index, err)
		}
	}
	unknownValid := make([]byte, 64)
	end = build(unknownValid, 0, 99, []byte("opaque"), 0, 0)
	putLE32(unknownValid[end:], 0)
	records, err = parseXattrEntries(unknownValid, unknownValid, 0, xattrWhereInode)
	if err != nil || len(records) != 1 || records[0].index != 99 || string(records[0].suffix) != "opaque" {
		t.Fatalf("unknown valid entry: %+v %v", records, err)
	}
	// Value bounds, padding and overlap.
	valueBeforeEntries := make([]byte, 256)
	end = build(valueBeforeEntries, 0, 1, []byte("a"), 0, 4)
	putLE32(valueBeforeEntries[end:], 0)
	if _, err := parseXattrEntries(valueBeforeEntries, valueBeforeEntries, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
		t.Fatalf("value before entries: %v", err)
	}
	valuePastEnd := make([]byte, 256)
	end = build(valuePastEnd, 0, 1, []byte("a"), 254, 4)
	putLE32(valuePastEnd[end:], 0)
	if _, err := parseXattrEntries(valuePastEnd, valuePastEnd, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
		t.Fatalf("value past end: %v", err)
	}
	paddingPastEnd := make([]byte, 256)
	end = build(paddingPastEnd, 0, 1, []byte("a"), 254, 2)
	putLE32(paddingPastEnd[end:], 0)
	if _, err := parseXattrEntries(paddingPastEnd, paddingPastEnd, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
		t.Fatalf("padding past end: %v", err)
	}
	tooLarge := make([]byte, 256)
	end = build(tooLarge, 0, 1, []byte("a"), 100, MaxXattrValue+1)
	putLE32(tooLarge[end:], 0)
	if _, err := parseXattrEntries(tooLarge, tooLarge, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
		t.Fatalf("value size above limit: %v", err)
	}
	overlap := make([]byte, 256)
	at := build(overlap, 0, 1, []byte("a"), 200, 4)
	at = build(overlap, at, 1, []byte("b"), 200, 4)
	putLE32(overlap[at:], 0)
	if _, err := parseXattrEntries(overlap, overlap, 0, xattrWhereInode); KindOf(err) != KindCorrupt {
		t.Fatalf("overlapping values: %v", err)
	}
	adjacent := make([]byte, 256)
	at = build(adjacent, 0, 1, []byte("a"), 200, 4)
	at = build(adjacent, at, 1, []byte("b"), 204, 4)
	putLE32(adjacent[at:], 0)
	records, err = parseXattrEntries(adjacent, adjacent, 0, xattrWhereInode)
	if err != nil || len(records) != 2 {
		t.Fatalf("adjacent values: %+v %v", records, err)
	}
}

// ---- ENOSPC, full volume and allocator failure ---------------------------

func TestXattrNoSpacePlanning(t *testing.T) {
	fs, device := scratch(t, "canonical")
	inode := xattrNewFile(t, fs, "too-big")
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	before := xattrReload(t, fs, inode)
	saved := append([]byte(nil), device.data...)
	name := xattrMustName(t, "user.a")
	if err := fs.XattrSet(inode, name, make([]byte, 4041), 0); KindOf(err) != KindNoSpace {
		t.Fatalf("oversized set: %v", err)
	}
	if fs.Pending() {
		t.Fatal("planning failure left pending state")
	}
	after := xattrReload(t, fs, inode)
	if after.Change != before.Change || after.FileACL != before.FileACL || after.Blocks512 != before.Blocks512 {
		t.Fatal("planning failure changed the inode")
	}
	if !bytes.Equal(device.data, saved) {
		t.Fatal("planning failure wrote the device")
	}
	if names, err := fs.XattrList(after); err != nil || len(names) != 0 {
		t.Fatalf("planning failure left attributes: %v %v", names, err)
	}
	checkVolume(t, device)

	keep := xattrNewFile(t, fs, "keep")
	bigName := xattrMustName(t, "user.big")
	if err := fs.XattrSet(keep, bigName, make([]byte, 4000), 0); err != nil {
		t.Fatalf("keep big set: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	current := xattrReload(t, fs, keep)
	saved = append([]byte(nil), device.data...)
	newName := xattrMustName(t, "user.new")
	if err := fs.XattrSet(current, newName, make([]byte, 100), 0); KindOf(err) != KindNoSpace {
		t.Fatalf("addition overflow: %v", err)
	}
	if fs.Pending() || !bytes.Equal(device.data, saved) {
		t.Fatal("addition overflow changed state")
	}
	after = xattrReload(t, fs, keep)
	if after.Change != current.Change || after.FileACL != current.FileACL || after.Blocks512 != current.Blocks512 {
		t.Fatal("addition overflow changed the inode")
	}
	if value, err := fs.XattrGet(after, bigName); err != nil || len(value) != 4000 {
		t.Fatalf("existing value after overflow: %d %v", len(value), err)
	}
	if _, err := fs.XattrGet(after, newName); KindOf(err) != KindNoAttr {
		t.Fatalf("overflowing addition appeared: %v", err)
	}
	checkVolume(t, device)
}

func TestXattrAllocatorFailureRollsBackPending(t *testing.T) {
	fs, device := scratch(t, "canonical")
	a := xattrNewFile(t, fs, "alloc-a")
	b := xattrNewFile(t, fs, "alloc-b")
	c := xattrNewFile(t, fs, "alloc-c")
	name := xattrMustName(t, "user.shared")
	oldValue := bytes.Repeat([]byte{'o'}, 300)
	if err := fs.XattrSet(a, name, oldValue, 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	block := xattrShareBlock(t, fs, a, b)
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	a = xattrReload(t, fs, a)
	// Leave a real pending batch from a completed operation. The failed
	// xattr operations below must neither commit nor drop it.
	if _, err := fs.Create(root(t, fs), []byte("pending-file"), ModeRegular|0o644, 0, 0); err != nil {
		t.Fatal(err)
	}
	if !fs.Pending() {
		t.Fatal("expected a pending batch before the failure")
	}
	pendingBlocks := fs.pendingBlocks()
	saved := append([]byte(nil), device.data...)
	freeBefore, _ := fs.freeCounts()
	changeBefore := xattrReload(t, fs, a).Change
	blockBefore := xattrReadBlock(t, device, block, int(fs.blockSize))
	reserved := fs.sb.ReservedBlocks

	fs.sb.ReservedBlocks = uint64(freeBefore)
	newValue := bytes.Repeat([]byte{'n'}, 300)
	if err := fs.XattrSet(a, name, newValue, 0); KindOf(err) != KindNoSpace {
		fs.sb.ReservedBlocks = reserved
		t.Fatalf("COW allocator failure: %v", err)
	}
	fs.sb.ReservedBlocks = reserved
	if !fs.Pending() || fs.pendingBlocks() != pendingBlocks {
		t.Fatalf("failed COW changed pending batch: pending %v blocks %d, was %d", fs.Pending(), fs.pendingBlocks(), pendingBlocks)
	}
	if !bytes.Equal(device.data, saved) {
		t.Fatal("failed COW wrote the device")
	}
	if _, err := resolveErr(fs, "/pending-file"); err != nil {
		t.Fatalf("failed COW lost pending file: %v", err)
	}
	if freeAfter, _ := fs.freeCounts(); freeAfter != freeBefore {
		t.Fatalf("failed COW changed free blocks: %d -> %d", freeBefore, freeAfter)
	}
	afterA := xattrReload(t, fs, a)
	if afterA.Change != changeBefore || afterA.FileACL != block {
		t.Fatalf("failed COW changed inode: %+v", afterA)
	}
	if got, err := fs.XattrGet(afterA, name); err != nil || !bytes.Equal(got, oldValue) {
		t.Fatalf("value after failed COW: %x %v", got, err)
	}

	// A fresh external block allocation fails the same way.
	reserved = fs.sb.ReservedBlocks
	fs.sb.ReservedBlocks = uint64(freeBefore)
	freshInode := xattrReload(t, fs, c)
	if err := fs.XattrSet(freshInode, xattrMustName(t, "user.newblock"), make([]byte, 300), 0); KindOf(err) != KindNoSpace {
		fs.sb.ReservedBlocks = reserved
		t.Fatalf("new block allocator failure: %v", err)
	}
	fs.sb.ReservedBlocks = reserved
	if !fs.Pending() || fs.pendingBlocks() != pendingBlocks || !bytes.Equal(device.data, saved) {
		t.Fatal("failed new block allocation changed pending state")
	}
	if _, err := resolveErr(fs, "/pending-file"); err != nil {
		t.Fatalf("failed new block allocation lost pending file: %v", err)
	}
	if names, err := fs.XattrList(freshInode); err != nil || len(names) != 0 {
		t.Fatalf("failed new block allocation left attrs: %v %v", names, err)
	}
	// The pending batch is intact and drains normally.
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	if _, err := resolveErr(fs, "/pending-file"); err != nil {
		t.Fatalf("pending file lost: %v", err)
	}
	if got, err := fs.XattrGet(a, name); err != nil || !bytes.Equal(got, oldValue) {
		t.Fatalf("old value after recovery: %x %v", got, err)
	}
	oldAfterFailure := xattrReadBlock(t, device, block, int(fs.blockSize))
	xattrBlockUnchangedExceptRefs(t, blockBefore, oldAfterFailure, fs.sb.HasMetadataCsum())
	if err := fs.XattrSet(a, name, newValue, 0); err != nil {
		t.Fatalf("COW retry after recovery: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	if got, err := fs.XattrGet(xattrReload(t, fs, a), name); err != nil || !bytes.Equal(got, newValue) {
		t.Fatalf("retry value: %x %v", got, err)
	}
}

// xattrPickFreeBlocks returns free blocks that are not in the pending
// transaction, so a test can stage metadata blocks without touching the
// allocation bitmaps.
func xattrPickFreeBlocks(t *testing.T, fs *FS, want int) []uint64 {
	t.Helper()
	if want <= 0 {
		return nil
	}
	selected := map[uint64]bool{}
	if fs.pending != nil {
		for block := range fs.pending.blocks {
			selected[block] = true
		}
		for _, run := range fs.pending.freed {
			for index := uint64(0); index < run.count; index++ {
				selected[run.start+index] = true
			}
		}
	}
	var out []uint64
	for group := fs.groups; group > 0 && len(out) < want; {
		group--
		desc, err := fs.group(uint32(group))
		if err != nil {
			t.Fatal(err)
		}
		if desc.Flags&groupBlockUninit != 0 {
			continue
		}
		data, unlock, err := fs.cache.get(desc.BlockBitmap)
		if err != nil {
			t.Fatal(err)
		}
		bitmap := append([]byte(nil), data...)
		unlock()
		start, count := fs.groupStart(uint32(group)), fs.groupBlocks(uint32(group))
		for bit := uint64(0); bit < count && len(out) < want; bit++ {
			if testBit(bitmap, bit) {
				continue
			}
			block := start + bit
			if block <= uint64(fs.sb.FirstDataBlock) || selected[block] {
				continue
			}
			selected[block] = true
			out = append(out, block)
		}
	}
	if len(out) < want {
		t.Fatalf("only %d free blocks, want %d", len(out), want)
	}
	return out
}

// xattrFillPending stages extra metadata blocks into the pending batch
// through the production transaction layer, so reserve's credit boundary
// can be exercised near maxTxnCredits without allocating anything.
func xattrFillPending(t *testing.T, fs *FS, targetMeta int) {
	t.Helper()
	if targetMeta < 0 || targetMeta > maxTxnCredits {
		t.Fatalf("target pending meta %d outside [0,%d]", targetMeta, maxTxnCredits)
	}
	have := 0
	if fs.pending != nil {
		have = fs.pending.meta
	}
	if targetMeta < have {
		t.Fatalf("pending already holds %d meta blocks, above target %d", have, targetMeta)
	}
	need := targetMeta - have
	if need == 0 {
		return
	}
	blocks := xattrPickFreeBlocks(t, fs, need)
	if err := fs.begin(); err != nil {
		t.Fatalf("begin pending fill: %v", err)
	}
	for _, block := range blocks {
		if _, err := fs.stageZero(block, true); err != nil {
			fs.abort()
			t.Fatalf("stage pending metadata block %d: %v", block, err)
		}
	}
	if err := fs.fold(); err != nil {
		fs.abort()
		t.Fatalf("fold pending fill: %v", err)
	}
	if fs.txn != nil {
		t.Fatal("pending fill left an open transaction")
	}
	if fs.pending == nil || fs.pending.meta != targetMeta {
		got := 0
		if fs.pending != nil {
			got = fs.pending.meta
		}
		t.Fatalf("pending meta = %d, want %d", got, targetMeta)
	}
}

// TestXattrCreditLimitAndStepRollback covers R-06d: near maxTxnCredits the
// xattr reserve either commits the previous pending batch first or refuses
// after reserve with the pending batch intact. It also checks the
// step-credit guard aborts the xattr transaction layer without partial
// staging.
func TestXattrCreditLimitAndStepRollback(t *testing.T) {
	shared := xattrMustName(t, "user.shared")
	oldValue := bytes.Repeat([]byte{'S'}, 700)
	newValue := bytes.Repeat([]byte{'N'}, 700)

	t.Run("reserve-commits-pending-at-limit", func(t *testing.T) {
		fs, device := scratch(t, "xattr-shared")
		a := resolve(t, fs, "/share-a")
		b := resolve(t, fs, "/share-b")
		if err := fs.SetAttributes(b, AttributeChange{SetMode: true, Mode: 0o640}); err != nil {
			t.Fatalf("pending semantic change: %v", err)
		}
		if !fs.Pending() {
			t.Fatal("expected a pending batch after SetAttributes")
		}
		xattrFillPending(t, fs, 245) // 245+4 > 248 forces reserve to commit first
		if fs.pending.meta != 245 || fs.pendingBlocks() < 245 {
			t.Fatalf("pending fill: meta %d blocks %d", fs.pending.meta, fs.pendingBlocks())
		}
		beforeBlocks := fs.pendingBlocks()
		beforeCommits := fs.commits
		saved := append([]byte(nil), device.data...)
		if err := fs.XattrSet(a, shared, newValue, 0); err != nil {
			t.Fatalf("credit-boundary xattr set: %v", err)
		}
		if fs.commits <= beforeCommits {
			t.Fatal("reserve did not commit the pending batch at the credit boundary")
		}
		if bytes.Equal(device.data, saved) {
			t.Fatal("reserve committed pending batch without writing the device")
		}
		if fs.txn != nil {
			t.Fatal("xattr set left an open transaction")
		}
		if fs.pending == nil || fs.pending.meta == 0 || fs.pending.meta > maxTxnCredits-txnHeadroom {
			t.Fatalf("fresh xattr pending batch: meta %v", fs.pending)
		}
		if fs.pendingBlocks() >= beforeBlocks {
			t.Fatalf("old pending batch not committed: %d -> %d blocks", beforeBlocks, fs.pendingBlocks())
		}
		if got, err := fs.XattrGet(resolve(t, fs, "/share-a"), shared); err != nil || !bytes.Equal(got, newValue) {
			t.Fatalf("new value before sync: %x %v", got, err)
		}
		if got, err := fs.XattrGet(resolve(t, fs, "/share-b"), shared); err != nil || !bytes.Equal(got, oldValue) {
			t.Fatalf("peer value before sync: %x %v", got, err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		if fs.Pending() {
			t.Fatal("sync left pending state")
		}
		checkVolume(t, device)
		afterB := resolve(t, fs, "/share-b")
		if afterB.Mode&0o777 != 0o640 {
			t.Fatalf("committed pending semantic change lost: mode %o", afterB.Mode&0o777)
		}
		if got, err := fs.XattrGet(resolve(t, fs, "/share-a"), shared); err != nil || !bytes.Equal(got, newValue) {
			t.Fatalf("new value after sync: %x %v", got, err)
		}
		if got, err := fs.XattrGet(afterB, shared); err != nil || !bytes.Equal(got, oldValue) {
			t.Fatalf("peer value after sync: %x %v", got, err)
		}
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
		checkVolume(t, device)
	})

	t.Run("alloc-failure-at-credit-limit-keeps-pending", func(t *testing.T) {
		fs, device := scratch(t, "xattr-shared")
		a := resolve(t, fs, "/share-a")
		b := resolve(t, fs, "/share-b")
		if err := fs.SetAttributes(b, AttributeChange{SetMode: true, Mode: 0o640}); err != nil {
			t.Fatalf("pending semantic change: %v", err)
		}
		xattrFillPending(t, fs, 240) // 240+4 <= 248 fits without committing
		pendingBlocks := fs.pendingBlocks()
		pendingMeta := fs.pending.meta
		saved := append([]byte(nil), device.data...)
		changeBefore := xattrReload(t, fs, a).Change
		oldBlock := a.FileACL
		oldSectors := a.Blocks512
		if oldBlock == 0 {
			t.Fatal("fixture share-a has no shared block")
		}
		blockBefore := xattrReadBlock(t, device, oldBlock, int(fs.blockSize))
		freeBefore, _ := fs.freeCounts()
		reserved := fs.sb.ReservedBlocks
		fs.sb.ReservedBlocks = uint64(freeBefore)
		err := fs.XattrSet(a, shared, newValue, 0)
		fs.sb.ReservedBlocks = reserved
		wantKind(t, err, KindNoSpace)
		if fs.txn != nil {
			t.Fatal("failed COW left an open transaction")
		}
		if !fs.Pending() || fs.pending.meta != pendingMeta || fs.pendingBlocks() != pendingBlocks {
			t.Fatal("failed COW dropped or changed the near-limit pending batch")
		}
		if !bytes.Equal(device.data, saved) {
			t.Fatal("failed COW wrote the device")
		}
		afterA := xattrReload(t, fs, a)
		if afterA.Change != changeBefore || afterA.FileACL != oldBlock || afterA.Blocks512 != oldSectors {
			t.Fatalf("failed COW changed share-a: %+v", afterA)
		}
		if got, err := fs.XattrGet(afterA, shared); err != nil || !bytes.Equal(got, oldValue) {
			t.Fatalf("value after failed COW: %x %v", got, err)
		}
		if freeAfter, _ := fs.freeCounts(); freeAfter != freeBefore {
			t.Fatalf("failed COW changed free blocks: %d -> %d", freeBefore, freeAfter)
		}
		blockAfter := xattrReadBlock(t, device, oldBlock, int(fs.blockSize))
		xattrBlockUnchangedExceptRefs(t, blockBefore, blockAfter, fs.sb.HasMetadataCsum())
		checkVolume(t, device)
		// Retry with the allocator available: the same pending batch fits,
		// the COW succeeds, and the batch threshold commits everything.
		if err := fs.XattrSet(a, shared, newValue, 0); err != nil {
			t.Fatalf("COW retry: %v", err)
		}
		if fs.Pending() {
			t.Fatal("retry did not commit the batch above batchMeta")
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		checkVolume(t, device)
		afterA = resolve(t, fs, "/share-a")
		afterB := resolve(t, fs, "/share-b")
		if afterA.FileACL == 0 || afterA.FileACL == oldBlock || afterA.Blocks512 != oldSectors {
			t.Fatalf("retry COW layout: acl %d/%d sectors %d, old block %d", afterA.FileACL, oldSectors, afterA.Blocks512, oldBlock)
		}
		if got, err := fs.XattrGet(afterA, shared); err != nil || !bytes.Equal(got, newValue) {
			t.Fatalf("retry value: %x %v", got, err)
		}
		if afterB.Mode&0o777 != 0o640 {
			t.Fatalf("pending semantic change lost on retry: mode %o", afterB.Mode&0o777)
		}
		if afterB.FileACL != oldBlock {
			t.Fatalf("peer moved off old block: %d != %d", afterB.FileACL, oldBlock)
		}
		if got, err := fs.XattrGet(afterB, shared); err != nil || !bytes.Equal(got, oldValue) {
			t.Fatalf("peer value after retry: %x %v", got, err)
		}
		if freeAfter, _ := fs.freeCounts(); freeAfter != freeBefore-1 {
			t.Fatalf("free blocks after COW: %d, want %d", freeAfter, freeBefore-1)
		}
		oldAfter := xattrReadBlock(t, device, oldBlock, int(fs.blockSize))
		if le32(oldAfter, 4) != 1 {
			t.Fatalf("old shared block refcount %d, want 1", le32(oldAfter, 4))
		}
		xattrBlockUnchangedExceptRefs(t, blockBefore, oldAfter, fs.sb.HasMetadataCsum())
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
		checkVolume(t, device)
	})

	t.Run("credit-boundary-remove-commits-pending", func(t *testing.T) {
		fs, device := scratch(t, "xattr-shared")
		a := resolve(t, fs, "/share-a")
		b := resolve(t, fs, "/share-b")
		if err := fs.SetAttributes(b, AttributeChange{SetMode: true, Mode: 0o640}); err != nil {
			t.Fatalf("pending semantic change: %v", err)
		}
		xattrFillPending(t, fs, 245)
		beforeBlocks := fs.pendingBlocks()
		beforeCommits := fs.commits
		saved := append([]byte(nil), device.data...)
		oldBlock := a.FileACL
		oldSectors := a.Blocks512
		freeBefore, _ := fs.freeCounts()
		blockBefore := xattrReadBlock(t, device, oldBlock, int(fs.blockSize))
		if err := fs.XattrRemove(a, shared); err != nil {
			t.Fatalf("credit-boundary xattr remove: %v", err)
		}
		if fs.commits <= beforeCommits {
			t.Fatal("remove did not commit the pending batch at the credit boundary")
		}
		if bytes.Equal(device.data, saved) {
			t.Fatal("remove committed pending batch without writing the device")
		}
		if fs.txn != nil || fs.pending == nil || fs.pending.meta > maxTxnCredits-txnHeadroom {
			t.Fatalf("remove pending state invalid: txn %v pending %+v", fs.txn, fs.pending)
		}
		if fs.pendingBlocks() >= beforeBlocks {
			t.Fatalf("old pending batch not committed by remove: %d -> %d blocks", beforeBlocks, fs.pendingBlocks())
		}
		afterA := resolve(t, fs, "/share-a")
		if afterA.FileACL != 0 || afterA.Blocks512+uint64(fs.blockSize/512) != oldSectors {
			t.Fatalf("remove release accounting: acl %d sectors %d, old %d", afterA.FileACL, afterA.Blocks512, oldSectors)
		}
		if _, err := fs.XattrGet(afterA, shared); KindOf(err) != KindNoAttr {
			t.Fatalf("removed shared attribute still visible: %v", err)
		}
		if got, err := fs.XattrGet(afterA, xattrMustName(t, "user.shared2")); err != nil || string(got) != "shared-two" {
			t.Fatalf("body attribute after remove: %q %v", got, err)
		}
		afterB := resolve(t, fs, "/share-b")
		if afterB.FileACL != oldBlock {
			t.Fatalf("peer lost shared block reference: %d != %d", afterB.FileACL, oldBlock)
		}
		if got, err := fs.XattrGet(afterB, shared); err != nil || !bytes.Equal(got, oldValue) {
			t.Fatalf("peer value after remove: %x %v", got, err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		checkVolume(t, device)
		afterB = resolve(t, fs, "/share-b")
		if afterB.Mode&0o777 != 0o640 {
			t.Fatalf("pending semantic change lost after remove: mode %o", afterB.Mode&0o777)
		}
		if got, err := fs.XattrGet(resolve(t, fs, "/share-b"), shared); err != nil || !bytes.Equal(got, oldValue) {
			t.Fatalf("peer value after sync: %x %v", got, err)
		}
		oldAfter := xattrReadBlock(t, device, oldBlock, int(fs.blockSize))
		if le32(oldAfter, 4) != 1 {
			t.Fatalf("shared block refcount after remove: %d, want 1", le32(oldAfter, 4))
		}
		xattrBlockUnchangedExceptRefs(t, blockBefore, oldAfter, fs.sb.HasMetadataCsum())
		if freeAfter, _ := fs.freeCounts(); freeAfter != freeBefore {
			t.Fatalf("remove decrement changed free blocks: %d -> %d", freeBefore, freeAfter)
		}
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
		checkVolume(t, device)
	})

	t.Run("step-exceeded-aborts-without-touching-pending", func(t *testing.T) {
		fs, device := scratch(t, "xattr-shared")
		b := resolve(t, fs, "/share-b")
		if err := fs.SetAttributes(b, AttributeChange{SetMode: true, Mode: 0o640}); err != nil {
			t.Fatalf("pending semantic change: %v", err)
		}
		if !fs.Pending() {
			t.Fatal("expected a pending batch")
		}
		saved := append([]byte(nil), device.data...)
		pendingMeta := fs.pending.meta
		pendingBlocks := fs.pendingBlocks()
		blocks := xattrPickFreeBlocks(t, fs, 2)
		err := fs.mutate(func() error {
			if _, err := fs.reserve(1, 0); err != nil {
				return err
			}
			if _, err := fs.stageZero(blocks[0], true); err != nil {
				return err
			}
			if _, err := fs.stageZero(blocks[1], true); err != nil {
				return err
			}
			return nil
		})
		if KindOf(err) != KindInternal || !strings.Contains(err.Error(), "credits") {
			t.Fatalf("step overflow: got %v, want internal credit refusal", err)
		}
		if fs.txn != nil {
			t.Fatal("step refusal left an open transaction")
		}
		if !fs.Pending() || fs.pending.meta != pendingMeta || fs.pendingBlocks() != pendingBlocks {
			t.Fatal("step refusal changed or lost the pending batch")
		}
		if !bytes.Equal(device.data, saved) {
			t.Fatal("step refusal wrote the device")
		}
		checkVolume(t, device)
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		checkVolume(t, device)
		if after := resolve(t, fs, "/share-b"); after.Mode&0o777 != 0o640 {
			t.Fatalf("pending semantic change lost after step refusal: mode %o", after.Mode&0o777)
		}
	})
}

// resolveErr walks a path without failing the test.
func resolveErr(fs *FS, path string) (*Inode, error) {
	inode, err := fs.Root()
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(strings.Trim(path, "/"), "/") {
		if part == "" || part == "." {
			continue
		}
		number, _, err := fs.Lookup(inode, []byte(part))
		if err != nil {
			return nil, err
		}
		if inode, err = fs.Inode(number); err != nil {
			return nil, err
		}
	}
	return inode, nil
}

func TestXattrFullVolumeRollback(t *testing.T) {
	fs, device := scratch(t, "canonical")
	a := xattrNewFile(t, fs, "full-a")
	b := xattrNewFile(t, fs, "full-b")
	name := xattrMustName(t, "user.shared")
	oldValue := bytes.Repeat([]byte{'o'}, 300)
	if err := fs.XattrSet(a, name, oldValue, 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	block := xattrShareBlock(t, fs, a, b)
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	filler := xattrNewFile(t, fs, "filler")
	var offset uint64
	for rounds := 0; ; rounds++ {
		if rounds > 256 {
			t.Fatal("volume did not fill")
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		available := fs.availableBlocks()
		if available == 0 {
			break
		}
		want := available
		if want > maxTxnData {
			want = maxTxnData
		}
		chunk := bytes.Repeat([]byte{'f'}, int(want)*int(fs.blockSize))
		current := ok(fs.Inode(filler.Number))
		written, err := fs.WriteFile(current, offset, chunk)
		offset += uint64(written)
		if err != nil {
			wantKind(t, err, KindNoSpace)
			if written == 0 {
				one := make([]byte, int(fs.blockSize))
				n, oneErr := fs.WriteFile(ok(fs.Inode(filler.Number)), offset, one)
				if oneErr != nil || n != len(one) {
					t.Fatalf("fill fallback: wrote %d, err %v", n, oneErr)
				}
				offset += uint64(n)
			}
			continue
		}
		if written != len(chunk) {
			t.Fatalf("short filler write: %d of %d", written, len(chunk))
		}
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if available := fs.availableBlocks(); available != 0 {
		t.Fatalf("available blocks after fill: %d", available)
	}
	a = xattrReload(t, fs, a)
	b = xattrReload(t, fs, b)
	if a.FileACL != block || b.FileACL != block {
		t.Fatal("shared setup lost before fill")
	}
	saved := append([]byte(nil), device.data...)
	freeBefore, _ := fs.freeCounts()
	newValue := bytes.Repeat([]byte{'n'}, 300)
	if err := fs.XattrSet(a, name, newValue, 0); KindOf(err) != KindNoSpace {
		t.Fatalf("COW on full volume: %v", err)
	}
	if fs.Pending() {
		t.Fatal("failed COW on full volume left pending state")
	}
	if !bytes.Equal(device.data, saved) {
		t.Fatal("failed COW on full volume wrote the device")
	}
	afterA := xattrReload(t, fs, a)
	if afterA.Change != a.Change || afterA.FileACL != a.FileACL || afterA.Blocks512 != a.Blocks512 {
		t.Fatalf("failed COW on full volume changed inode: %+v", afterA)
	}
	if freeAfter, _ := fs.freeCounts(); freeAfter != freeBefore {
		t.Fatalf("failed COW changed free blocks: %d -> %d", freeBefore, freeAfter)
	}
	if got, err := fs.XattrGet(afterA, name); err != nil || !bytes.Equal(got, oldValue) {
		t.Fatalf("value after failed full-volume COW: %x %v", got, err)
	}
	// A body-only change needs no free block and leaves the shared block alone.
	small := xattrMustName(t, "user.small")
	if err := fs.XattrSet(afterA, small, []byte("inline"), 0); err != nil {
		t.Fatalf("body-only set on full volume: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	afterA = xattrReload(t, fs, a)
	if afterA.FileACL != a.FileACL || afterA.Blocks512 != a.Blocks512 {
		t.Fatalf("body-only change moved the external block: %d -> %d", a.FileACL, afterA.FileACL)
	}
	if got, err := fs.XattrGet(afterA, small); err != nil || string(got) != "inline" {
		t.Fatalf("body-only value: %q %v", got, err)
	}
	if got, err := fs.XattrGet(xattrReload(t, fs, b), name); err != nil || !bytes.Equal(got, oldValue) {
		t.Fatalf("peer after body-only change: %x %v", got, err)
	}
	if err := verifyVolume(device); err != nil {
		t.Fatalf("verifyVolume after full-volume test: %v", err)
	}
}

// ---- missing ext_attr compat ---------------------------------------------

func TestXattrMissingCompat(t *testing.T) {
	fs, device := scratch(t, "canonical")
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	raw := device.data[superblockOffset : superblockOffset+superblockSize]
	putLE32(raw[0x5C:], le32(raw, 0x5C)&^compatExtAttr)
	sealSuperblock(raw)
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("writable mount without ext_attr: %v", err)
	}
	if fs.sb.Features.Compat&compatExtAttr != 0 {
		t.Fatal("ext_attr came back on mount")
	}
	inode := xattrNewFile(t, fs, "noext")
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if names, err := fs.XattrList(inode); err != nil || len(names) != 0 {
		t.Fatalf("list without ext_attr: %v %v", names, err)
	}
	if _, err := fs.XattrGet(inode, xattrMustName(t, "user.x")); KindOf(err) != KindNoAttr {
		t.Fatalf("get without ext_attr: %v", err)
	}
	wantKind(t, fs.XattrSet(inode, xattrMustName(t, "user.x"), []byte("v"), 0), KindUnsupported)
	wantKind(t, fs.XattrRemove(inode, xattrMustName(t, "user.x")), KindUnsupported)
	if fs.Pending() {
		t.Fatal("unsupported attribute operation dirtied the filesystem")
	}
	hello := resolve(t, fs, "/hello.txt")
	if names, err := fs.XattrList(hello); err != nil || len(names) != 0 {
		t.Fatalf("existing raw body attributes visible without ext_attr: %v %v", names, err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	raw = device.data[superblockOffset : superblockOffset+superblockSize]
	if le32(raw, 0x5C)&compatExtAttr != 0 {
		t.Fatal("ext_attr feature bit was set")
	}
	if err := verifyVolume(device); err != nil {
		t.Fatalf("verifyVolume without ext_attr: %v", err)
	}
}
