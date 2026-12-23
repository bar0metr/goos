package ext4

// QA acceptance tests for M7 X02/X03/X04/X07 on the committed pinned
// fixtures. The raw parsing helpers below read the ext4 structures directly
// from the image bytes; they do not call the GoOS xattr decoder, so the
// expected layout, values, refcounts and block bytes are independent of the
// implementation under test.

import (
	"bytes"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

type qaRawEntry struct {
	index      uint8
	suffix     string
	value      []byte
	inodeValue uint32
	hash       uint32
}

type qaRawInode struct {
	number    uint32
	fileACL   uint64
	blocks512 uint64
	extra     int
	body      []qaRawEntry
	block     []qaRawEntry
}

func qaGeometry(t testing.TB, data []byte) (blockSize, inodeSize, inodesPerGroup, descSize int, freeBlocks uint64) {
	t.Helper()
	sb := data[superblockOffset : superblockOffset+superblockSize]
	blockSize = 1024 << le32(sb, 0x18)
	inodeSize = int(le16(sb, 0x58))
	inodesPerGroup = int(le32(sb, 0x28))
	descSize = 32
	if le32(sb, 0x60)&0x80 != 0 { // incompat 64bit
		descSize = int(le16(sb, 0xfe))
		if descSize == 0 {
			descSize = 64
		}
	}
	freeBlocks = uint64(le32(sb, 0x0c)) | uint64(le32(sb, 0x158))<<32
	return
}

func qaRawInodeOffset(t testing.TB, data []byte, number uint32) int {
	t.Helper()
	blockSize, inodeSize, perGroup, descSize, _ := qaGeometry(t, data)
	group := int((number - 1) / uint32(perGroup))
	index := int((number - 1) % uint32(perGroup))
	gd := blockSize + group*descSize
	table := uint64(le32(data, gd+8))
	if descSize >= 64 {
		table |= uint64(le32(data, gd+0x28)) << 32
	}
	return int(table)*blockSize + index*inodeSize
}

func qaRawReadEntryList(t testing.TB, entries, base []byte) []qaRawEntry {
	t.Helper()
	var out []qaRawEntry
	for offset, count := 0, 0; offset+4 <= len(entries); count++ {
		if count > 256 {
			t.Fatalf("raw xattr entry list is unbounded")
		}
		if le32(entries, offset) == 0 {
			return out
		}
		if offset+16 > len(entries) {
			t.Fatalf("raw xattr entry header at %d is outside %d bytes", offset, len(entries))
		}
		nameLen := int(entries[offset])
		index := entries[offset+1]
		valueOff := int(le16(entries, offset+2))
		inodeValue := le32(entries, offset+4)
		valueSize := int(le32(entries, offset+8))
		if offset+16+nameLen > len(entries) {
			t.Fatalf("raw xattr name at %d is outside %d bytes", offset, len(entries))
		}
		entry := qaRawEntry{
			index:      index,
			suffix:     string(entries[offset+16 : offset+16+nameLen]),
			inodeValue: inodeValue,
			hash:       le32(entries, offset+12),
		}
		if inodeValue == 0 && valueSize > 0 {
			if valueOff < 0 || valueOff+valueSize > len(base) {
				t.Fatalf("raw xattr value at %d+%d is outside %d bytes", valueOff, valueSize, len(base))
			}
			entry.value = append([]byte(nil), base[valueOff:valueOff+valueSize]...)
		}
		out = append(out, entry)
		offset += (16 + nameLen + 3) &^ 3
	}
	t.Fatalf("raw xattr entry list has no terminator")
	return nil
}

func qaRawInodeAt(t testing.TB, data []byte, number uint32) qaRawInode {
	t.Helper()
	blockSize, inodeSize, _, _, _ := qaGeometry(t, data)
	offset := qaRawInodeOffset(t, data, number)
	if offset < 0 || offset+inodeSize > len(data) {
		t.Fatalf("raw inode %d at %d is outside the image", number, offset)
	}
	raw := data[offset : offset+inodeSize]
	out := qaRawInode{
		number:    number,
		fileACL:   uint64(le32(raw, 0x68)) | uint64(le32(raw, 0x76))<<32,
		blocks512: uint64(le32(raw, 0x1c)),
		extra:     int(le16(raw, 0x80)),
	}
	bodyStart := goodOldIsize + out.extra
	if bodyStart+4 <= len(raw) && le32(raw, bodyStart) == xattrMagic {
		area := raw[bodyStart+4:]
		out.body = qaRawReadEntryList(t, area, area)
	}
	if out.fileACL != 0 {
		if out.fileACL >= uint64(len(data)/blockSize) {
			t.Fatalf("raw inode %d file ACL block %d is outside the image", number, out.fileACL)
		}
		block := data[int(out.fileACL)*blockSize : (int(out.fileACL)+1)*blockSize]
		if le32(block, 0) != xattrMagic {
			t.Fatalf("raw inode %d attribute block %d has magic %#x", number, out.fileACL, le32(block, 0))
		}
		out.block = qaRawReadEntryList(t, block[xattrBlockHeader:], block)
	}
	return out
}

func qaRawRootInode(t testing.TB, data []byte) qaRawInode {
	return qaRawInodeAt(t, data, 2)
}

func qaRawFirstExtentBlock(t testing.TB, data []byte, inode qaRawInode) uint64 {
	t.Helper()
	blockSize, inodeSize, _, _, _ := qaGeometry(t, data)
	offset := qaRawInodeOffset(t, data, inode.number)
	raw := data[offset : offset+inodeSize]
	if le16(raw, 0x28) != 0xf30a {
		t.Fatalf("inode %d has no inline extent header", inode.number)
	}
	if le16(raw, 0x28+2) < 1 || le16(raw, 0x28+6) != 0 {
		return 0
	}
	entry := raw[0x28+12:]
	blocks := uint64(le32(entry, 0))
	length := int(le16(entry, 4))
	start := uint64(le32(entry, 8)) | uint64(le16(entry, 6))<<32
	_ = blocks
	_ = length
	_ = blockSize
	return start
}

func qaRawLookup(t testing.TB, data []byte, dirNumber uint32, name string) uint32 {
	t.Helper()
	blockSize, _, _, _, _ := qaGeometry(t, data)
	dir := qaRawInodeAt(t, data, dirNumber)
	blockNumber := qaRawFirstExtentBlock(t, data, dir)
	if blockNumber == 0 || blockNumber >= uint64(len(data)/blockSize) {
		t.Fatalf("directory inode %d has no data block", dirNumber)
	}
	block := data[int(blockNumber)*blockSize : (int(blockNumber)+1)*blockSize]
	for offset := 0; offset+8 <= len(block); {
		inode := le32(block, offset)
		recLen := int(le16(block, offset+4))
		nameLen := int(block[offset+6])
		if recLen < 8 || offset+recLen > len(block) {
			break
		}
		if inode != 0 && offset+8+nameLen <= len(block) && string(block[offset+8:offset+8+nameLen]) == name {
			return inode
		}
		offset += recLen
	}
	t.Fatalf("raw path component %q not found in directory inode %d", name, dirNumber)
	return 0
}

func qaRawInodeForPath(t testing.TB, data []byte, path string) uint32 {
	t.Helper()
	number := uint32(2)
	for _, part := range strings.Split(strings.Trim(path, "/"), "/") {
		if part == "" {
			continue
		}
		number = qaRawLookup(t, data, number, part)
	}
	return number
}

func qaRawParse(t testing.TB, data []byte, path string) qaRawInode {
	t.Helper()
	return qaRawInodeAt(t, data, qaRawInodeForPath(t, data, path))
}

func qaRawParseInode(t testing.TB, data []byte, number uint32) qaRawInode {
	t.Helper()
	return qaRawInodeAt(t, data, number)
}

func qaRawMapEqual(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		other, ok := b[key]
		if !ok || !bytes.Equal(value, other) {
			return false
		}
	}
	return true
}

func qaRawKey(entry qaRawEntry) string {
	return fmt.Sprintf("%d:%s", entry.index, entry.suffix)
}

func qaRawMap(entries []qaRawEntry) map[string][]byte {
	out := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		out[qaRawKey(entry)] = entry.value
	}
	return out
}

func qaRawAll(inode qaRawInode) map[string][]byte {
	out := qaRawMap(inode.body)
	for key, value := range qaRawMap(inode.block) {
		out[key] = value
	}
	return out
}

func qaRawBlockHeader(t testing.TB, data []byte, block uint64) (magic, refs, blocks, hash, checksum uint32, raw []byte) {
	t.Helper()
	blockSize, _, _, _, _ := qaGeometry(t, data)
	if block == 0 || block >= uint64(len(data)/blockSize) {
		t.Fatalf("attribute block %d is outside the image", block)
	}
	raw = data[int(block)*blockSize : (int(block)+1)*blockSize]
	return le32(raw, 0), le32(raw, 4), le32(raw, 8), le32(raw, 12), le32(raw, 0x10), raw
}

func qaRawFreeBlocks(t testing.TB, data []byte) uint64 {
	t.Helper()
	_, _, _, _, free := qaGeometry(t, data)
	return free
}

func qaRawFreeInodes(t testing.TB, data []byte) uint32 {
	t.Helper()
	return le32(data[superblockOffset:superblockOffset+superblockSize], 0x10)
}

func qaRawChecksumChangedOnly(t testing.TB, before, after []byte, checksumOffset int) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("block sizes differ: %d and %d", len(before), len(after))
	}
	for index := range before {
		if index >= 4 && index < 8 {
			continue // h_refcount
		}
		if index >= checksumOffset && index < checksumOffset+4 {
			continue // h_checksum
		}
		if before[index] != after[index] {
			t.Fatalf("shared attribute block byte %#x changed beyond refcount/checksum: %#x -> %#x", index, before[index], after[index])
		}
	}
}

func qaName(t testing.TB, full string) XattrName {
	t.Helper()
	name, err := ParseXattrName([]byte(full))
	if err != nil {
		t.Fatalf("ParseXattrName(%q): %v", full, err)
	}
	return name
}

func qaAclAccessRaw() []byte {
	return []byte{1, 0, 0, 0, 1, 0, 6, 0, 4, 0, 4, 0, 0x20, 0, 4, 0}
}

func TestAcceptanceXattrMixedFixtureRaw(t *testing.T) {
	data := fixture(t, "xattr-mixed").data
	raw := qaRawParse(t, data, "/mixed")
	if raw.fileACL == 0 {
		t.Fatal("/mixed has no external attribute block")
	}
	magic, refs, blocks, _, _, _ := qaRawBlockHeader(t, data, raw.fileACL)
	if magic != xattrMagic || refs != 1 || blocks != 1 {
		t.Fatalf("/mixed block header magic=%#x refs=%d blocks=%d, want %#x/1/1", magic, refs, blocks, uint32(xattrMagic))
	}
	want := map[string][]byte{
		"1:inline":   []byte("alpha"),
		"1:empty":    {},
		"1:binary":   {0x00, 0x01, 0x02, 0x7f, 0x80, 0xfe, 0xff, 0x10, 0x20, 0x30, 0x40},
		"1:large":    bytes.Repeat([]byte{'L'}, 600),
		"4:trusted1": []byte("trusted-value"),
		"6:goostest": []byte("security-value"),
		"7:goostest": []byte("system-value"),
		"2:":         qaAclAccessRaw(),
		"10:unknown": []byte("unknown-valid"),
	}
	all := qaRawAll(raw)
	if len(all) != len(want) {
		t.Fatalf("/mixed raw xattrs: got %v, want %d entries", all, len(want))
	}
	for key, value := range want {
		got, ok := all[key]
		if !ok || !bytes.Equal(got, value) {
			t.Fatalf("/mixed raw xattr %s = %x (present %v), want %x", key, got, ok, value)
		}
	}
	// The fixture's placement: body holds user.inline, user.empty and the
	// ACL; the external block holds the six overflowing entries. The gnu.*
	// entry is a valid on-disk index 10 that GoOS does not address.
	body := qaRawMap(raw.body)
	for _, key := range []string{"1:inline", "1:empty", "2:"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("/mixed body lacks %s: %v", key, body)
		}
	}
	if len(body) != 3 {
		t.Fatalf("/mixed body has %d entries: %v", len(body), body)
	}
	block := qaRawMap(raw.block)
	if len(block) != 6 || block["10:unknown"] == nil || block["1:large"] == nil {
		t.Fatalf("/mixed block entries: %v", block)
	}

	external := qaRawParse(t, data, "/external")
	if external.fileACL == 0 || len(external.body) != 0 {
		t.Fatalf("/external placement: block=%d body=%d", external.fileACL, len(external.body))
	}
	if got := qaRawAll(external)["1:external"]; !bytes.Equal(got, bytes.Repeat([]byte{'E'}, 700)) {
		t.Fatalf("/external value: %x", got)
	}
	dir := qaRawParse(t, data, "/dir")
	if dir.fileACL != 0 || !bytes.Equal(qaRawAll(dir)["1:dir"], []byte("dir-value")) {
		t.Fatalf("/dir raw attrs: acl=%d attrs=%v", dir.fileACL, qaRawAll(dir))
	}
	target := qaRawParse(t, data, "/symlink-target")
	if target.fileACL != 0 || !bytes.Equal(qaRawAll(target)["1:target"], []byte("target-value")) {
		t.Fatalf("/symlink-target raw attrs: acl=%d attrs=%v", target.fileACL, qaRawAll(target))
	}
	plain := qaRawParse(t, data, "/plain")
	if plain.fileACL != 0 || len(qaRawAll(plain)) != 0 {
		t.Fatalf("/plain has attributes: %v", qaRawAll(plain))
	}

	fs, device := scratch(t, "xattr-mixed")
	inode := resolve(t, fs, "/mixed")
	names, err := fs.XattrList(inode)
	if err != nil {
		t.Fatal(err)
	}
	// Linux's sorted xattr key order: index, then name length, then bytes.
	wantOrder := []string{"1:empty", "1:large", "1:binary", "1:inline", "2:", "4:trusted1", "6:goostest", "7:goostest", "10:unknown"}
	if len(names) != len(wantOrder) {
		t.Fatalf("XattrList returned %d names: %v", len(names), names)
	}
	for index, name := range names {
		if got := fmt.Sprintf("%d:%s", name.Index, string(name.Suffix)); got != wantOrder[index] {
			t.Fatalf("XattrList[%d] = %s, want %s", index, got, wantOrder[index])
		}
	}
	for _, full := range []string{
		"user.inline", "user.empty", "user.binary", "user.large",
		"trusted.trusted1", "security.goostest", "system.goostest",
		"system.posix_acl_access",
	} {
		name := qaName(t, full)
		got, err := fs.XattrGet(inode, name)
		if err != nil {
			t.Fatalf("XattrGet(%s): %v", full, err)
		}
		key := fmt.Sprintf("%d:%s", name.Index, string(name.Suffix))
		if !bytes.Equal(got, want[key]) {
			t.Fatalf("XattrGet(%s) = %x, want %x", full, got, want[key])
		}
	}
	if _, err := fs.XattrGet(inode, XattrName{Index: 10, Suffix: []byte("unknown")}); KindOf(err) != KindUnsupported {
		t.Fatalf("unknown valid index get = %v, want unsupported", err)
	}
	if _, err := ParseXattrName([]byte("gnu.unknown")); KindOf(err) != KindUnsupported {
		t.Fatalf("gnu.unknown by name = %v, want unsupported", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
}

func TestAcceptanceXattrMixedMutationPreservesForeign(t *testing.T) {
	fs, device := scratch(t, "xattr-mixed")
	inode := resolve(t, fs, "/mixed")
	before := qaRawParseInode(t, device.data, inode.Number)
	foreign := map[string][]byte{}
	for key, value := range qaRawAll(before) {
		if !strings.HasPrefix(key, "1:") {
			foreign[key] = append([]byte(nil), value...)
		}
	}
	if len(foreign) != 5 || foreign["10:unknown"] == nil {
		t.Fatalf("fixture foreign entries before mutation: %v", foreign)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(fs.XattrSet(inode, qaName(t, "user.large"), bytes.Repeat([]byte{'Q'}, 600), 0))
	must(fs.XattrSet(inode, qaName(t, "user.new"), []byte("new-value"), 0))
	must(fs.XattrSet(inode, qaName(t, "user.extra"), []byte("extra"), 0))
	must(fs.XattrRemove(inode, qaName(t, "user.binary")))
	must(fs.XattrRemove(inode, qaName(t, "user.empty")))
	must(fs.Sync())
	after := qaRawParseInode(t, device.data, inode.Number)
	all := qaRawAll(after)
	for key, value := range foreign {
		if got, ok := all[key]; !ok || !bytes.Equal(got, value) {
			t.Fatalf("foreign entry %s changed: got %x (present %v), want %x", key, got, ok, value)
		}
	}
	if got := all["1:large"]; !bytes.Equal(got, bytes.Repeat([]byte{'Q'}, 600)) {
		t.Fatalf("replaced user.large: %x", got)
	}
	if got := all["1:new"]; string(got) != "new-value" {
		t.Fatalf("new user attr: %q", got)
	}
	if _, ok := all["1:binary"]; ok {
		t.Fatal("removed user.binary is still on disk")
	}
	if _, ok := all["1:empty"]; ok {
		t.Fatal("removed user.empty is still on disk")
	}
	if after.fileACL == 0 {
		t.Fatal("foreign entries lost their external block")
	}
	if _, refs, blocks, _, _, _ := qaRawBlockHeader(t, device.data, after.fileACL); refs != 1 || blocks != 1 {
		t.Fatalf("mutated block refs=%d blocks=%d, want 1/1", refs, blocks)
	}

	// Removing every user.* entry must leave the block and every foreign
	// entry, including the unknown index 10, intact.
	for _, full := range []string{"user.inline", "user.large", "user.new", "user.extra"} {
		must(fs.XattrRemove(resolve(t, fs, "/mixed"), qaName(t, full)))
	}
	must(fs.Sync())
	afterUser := qaRawParseInode(t, device.data, inode.Number)
	all = qaRawAll(afterUser)
	for key := range all {
		if strings.HasPrefix(key, "1:") {
			t.Fatalf("user entry %s survived removal", key)
		}
	}
	for key, value := range foreign {
		if got, ok := all[key]; !ok || !bytes.Equal(got, value) {
			t.Fatalf("foreign entry %s lost after removing user.*: got %x (present %v), want %x", key, got, ok, value)
		}
	}
	if afterUser.fileACL == 0 {
		t.Fatal("block freed while foreign entries remain")
	}

	// Addressable privileged entries can be removed, but the unknown valid
	// entry is not addressable and must remain with its block.
	for _, full := range []string{"trusted.trusted1", "security.goostest", "system.goostest", "system.posix_acl_access"} {
		must(fs.XattrRemove(resolve(t, fs, "/mixed"), qaName(t, full)))
	}
	must(fs.Sync())
	final := qaRawParseInode(t, device.data, inode.Number)
	left := qaRawAll(final)
	if len(left) != 1 || !bytes.Equal(left["10:unknown"], []byte("unknown-valid")) {
		t.Fatalf("after removing addressable entries: %v", left)
	}
	// The lone unknown entry may stay in an external block or be repacked
	// into the inode body; either way it must be preserved byte-exact and
	// the volume checker must accept the result.
	if final.fileACL != 0 && len(final.body) != 0 {
		t.Fatalf("unknown entry in both body and block: acl=%d body=%v", final.fileACL, final.body)
	}
	must(fs.Unmount())
	checkVolume(t, device)
}

func TestAcceptanceXattrSharedFixtureProof(t *testing.T) {
	data := fixture(t, "xattr-shared").data
	a0 := qaRawParse(t, data, "/share-a")
	b0 := qaRawParse(t, data, "/share-b")
	if a0.fileACL == 0 || a0.fileACL != b0.fileACL {
		t.Fatalf("fixture precondition failed: share-a ACL %d, share-b ACL %d", a0.fileACL, b0.fileACL)
	}
	block := a0.fileACL
	magic, refs, blocks, _, _, blockBefore := qaRawBlockHeader(t, data, block)
	if magic != xattrMagic || refs != 2 || blocks != 1 {
		t.Fatalf("fixture precondition failed: shared block magic=%#x refs=%d blocks=%d", magic, refs, blocks)
	}
	sharedValue := bytes.Repeat([]byte{'S'}, 700)
	for name, raw := range map[string]qaRawInode{"/share-a": a0, "/share-b": b0} {
		all := qaRawAll(raw)
		if !bytes.Equal(all["1:shared"], sharedValue) || string(all["1:shared2"]) != "shared-two" {
			t.Fatalf("%s raw attrs: %v", name, all)
		}
	}
	freeBefore := qaRawFreeBlocks(t, data)
	inodesBefore := qaRawFreeInodes(t, data)

	fs, device := scratch(t, "xattr-shared")
	a := resolve(t, fs, "/share-a")
	b := resolve(t, fs, "/share-b")
	if got, err := fs.XattrGet(a, qaName(t, "user.shared")); err != nil || !bytes.Equal(got, sharedValue) {
		t.Fatalf("API share-a user.shared: %x %v", got, err)
	}
	if got, err := fs.XattrGet(b, qaName(t, "user.shared")); err != nil || !bytes.Equal(got, sharedValue) {
		t.Fatalf("API share-b user.shared: %x %v", got, err)
	}

	newValue := bytes.Repeat([]byte{'Q'}, 700)
	if err := fs.XattrSet(a, qaName(t, "user.shared"), newValue, 0); err != nil {
		t.Fatalf("COW set on shared block: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	a1 := qaRawParseInode(t, device.data, a.Number)
	b1 := qaRawInodeAt(t, device.data, b.Number)
	if a1.fileACL == 0 || a1.fileACL == block {
		t.Fatalf("COW did not move share-a to a fresh block: old %d new %d", block, a1.fileACL)
	}
	_, newRefs, newBlocks, _, _, _ := qaRawBlockHeader(t, device.data, a1.fileACL)
	if newRefs != 1 || newBlocks != 1 {
		t.Fatalf("new block refs=%d blocks=%d, want 1/1", newRefs, newBlocks)
	}
	if !bytes.Equal(qaRawAll(a1)["1:shared"], newValue) {
		t.Fatal("share-a does not hold the new value after COW")
	}
	if !bytes.Equal(qaRawAll(a1)["1:shared2"], []byte("shared-two")) {
		t.Fatal("share-a lost user.shared2 during COW")
	}
	magic, refs, blocks, hash, _, blockAfter := qaRawBlockHeader(t, device.data, block)
	if magic != xattrMagic || refs != 1 || blocks != 1 || hash != le32(blockBefore, 12) {
		t.Fatalf("old shared block header after COW: magic=%#x refs=%d blocks=%d hash=%#x", magic, refs, blocks, hash)
	}
	qaRawChecksumChangedOnly(t, blockBefore, blockAfter, 0x10)
	if b1.fileACL != block {
		t.Fatalf("peer share-b moved from old block %d to %d", block, b1.fileACL)
	}
	if !bytes.Equal(qaRawAll(b1)["1:shared"], sharedValue) || string(qaRawAll(b1)["1:shared2"]) != "shared-two" {
		t.Fatal("peer share-b attributes changed during share-a COW")
	}
	if got, err := fs.XattrGet(resolve(t, fs, "/share-b"), qaName(t, "user.shared")); err != nil || !bytes.Equal(got, sharedValue) {
		t.Fatalf("API share-b after COW: %x %v", got, err)
	}
	if got := qaRawFreeBlocks(t, device.data); got != freeBefore-1 {
		t.Fatalf("free blocks after COW = %d, want %d (one new block)", got, freeBefore-1)
	}
	checkVolume(t, device)

	// Removing every attribute of share-a frees its private COW block while
	// the old shared block stays at refcount 1 for share-b.
	for _, full := range []string{"user.shared", "user.shared2"} {
		if err := fs.XattrRemove(resolve(t, fs, "/share-a"), qaName(t, full)); err != nil {
			t.Fatalf("remove %s from share-a: %v", full, err)
		}
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	a2 := qaRawParse(t, device.data, "/share-a")
	b2 := qaRawParse(t, device.data, "/share-b")
	if a2.fileACL != 0 || len(qaRawAll(a2)) != 0 {
		t.Fatalf("share-a after removing all attrs: acl=%d attrs=%v", a2.fileACL, qaRawAll(a2))
	}
	if b2.fileACL != block || !bytes.Equal(qaRawAll(b2)["1:shared"], sharedValue) {
		t.Fatalf("share-b peer after share-a release: acl=%d attrs=%v", b2.fileACL, qaRawAll(b2))
	}
	if _, refs, _, _, _, _ := qaRawBlockHeader(t, device.data, block); refs != 1 {
		t.Fatalf("old shared block refcount after share-a release = %d, want 1", refs)
	}
	if got := qaRawFreeBlocks(t, device.data); got != freeBefore {
		t.Fatalf("free blocks after freeing private COW block = %d, want %d", got, freeBefore)
	}

	// Removing share-b's attributes drops the last reference and frees the
	// original shared block.
	for _, full := range []string{"user.shared", "user.shared2"} {
		if err := fs.XattrRemove(resolve(t, fs, "/share-b"), qaName(t, full)); err != nil {
			t.Fatalf("remove %s from share-b: %v", full, err)
		}
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	b3 := qaRawParse(t, device.data, "/share-b")
	if b3.fileACL != 0 || len(qaRawAll(b3)) != 0 {
		t.Fatalf("share-b after removing all attrs: acl=%d attrs=%v", b3.fileACL, qaRawAll(b3))
	}
	if got := qaRawFreeBlocks(t, device.data); got != freeBefore+1 {
		t.Fatalf("free blocks after freeing the shared block = %d, want %d", got, freeBefore+1)
	}
	if got := qaRawFreeInodes(t, device.data); got != inodesBefore {
		t.Fatalf("free inodes after COW/free = %d, want %d", got, inodesBefore)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
}

func TestAcceptanceXattrSharedShrinkToInline(t *testing.T) {
	fs, device := scratch(t, "xattr-shared")
	a := resolve(t, fs, "/share-a")
	block := a.FileACL
	if block == 0 {
		t.Fatal("fixture share-a has no shared xattr block")
	}
	freeBefore := qaRawFreeBlocks(t, device.data)
	if err := fs.XattrSet(a, qaName(t, "user.shared"), []byte("tiny"), 0); err != nil {
		t.Fatalf("shrink shared attr to inline: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	a1 := qaRawParseInode(t, device.data, a.Number)
	b1 := qaRawParse(t, device.data, "/share-b")
	if a1.fileACL != 0 {
		t.Fatalf("shrunk share-a still has block %d", a1.fileACL)
	}
	if got := qaRawAll(a1)["1:shared"]; string(got) != "tiny" {
		t.Fatalf("share-a shrunk value: %q", got)
	}
	if b1.fileACL != block || !bytes.Equal(qaRawAll(b1)["1:shared"], bytes.Repeat([]byte{'S'}, 700)) {
		t.Fatalf("peer share-b changed when share-a moved inline: acl=%d", b1.fileACL)
	}
	if _, refs, _, _, _, _ := qaRawBlockHeader(t, device.data, block); refs != 1 {
		t.Fatalf("old shared block refcount after inline migration = %d, want 1", refs)
	}
	if got := qaRawFreeBlocks(t, device.data); got != freeBefore {
		t.Fatalf("free blocks after inline migration = %d, want %d (no block allocated)", got, freeBefore)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
}

// TestAcceptanceXattrSharedCrashCuts is X07 on the Linux-created shared
// block fixture. Every power cut around the single COW operation must recover
// to either the old state (A and B sharing block refcount 2) or the new
// state (A in a private block refcount 1, B still in the old block refcount
// 1), with a consistent volume and an idempotent repeated replay.
func TestAcceptanceXattrSharedCrashCuts(t *testing.T) {
	base := fixture(t, "xattr-shared").data
	aNum := qaRawInodeForPath(t, base, "/share-a")
	bNum := qaRawInodeForPath(t, base, "/share-b")
	original := qaRawInodeAt(t, base, aNum)
	oldBlock := original.fileACL
	if oldBlock == 0 || oldBlock != qaRawInodeAt(t, base, bNum).fileACL {
		t.Fatal("crash base does not have the shared block precondition")
	}
	oldValue := bytes.Repeat([]byte{'S'}, 700)
	newValue := bytes.Repeat([]byte{'Q'}, 700)
	freeBase := qaRawFreeBlocks(t, base)
	device := newCrashDevice(base)
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatal(err)
	}
	a := resolve(t, fs, "/share-a")
	if err := fs.XattrSet(a, qaName(t, "user.shared"), newValue, 0); err != nil {
		t.Fatalf("COW mutation: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	if len(device.events) == 0 {
		t.Fatal("COW mutation recorded no device events")
	}
	random := rand.New(rand.NewSource(77))
	cuts := 0
	for point := 0; point <= len(device.events); point++ {
		image := device.imageAt(point, random)
		recovered, reopened := recoverAt(t, append([]byte(nil), image...))
		if err := reopened.Unmount(); err != nil {
			t.Fatalf("cut %d: unmount after recovery: %v", point, err)
		}
		araw := qaRawInodeAt(t, recovered.data, aNum)
		braw := qaRawInodeAt(t, recovered.data, bNum)
		aAll := qaRawAll(araw)
		bAll := qaRawAll(braw)
		if !bytes.Equal(bAll["1:shared"], oldValue) || string(bAll["1:shared2"]) != "shared-two" {
			t.Fatalf("cut %d: peer share-b changed: %v", point, bAll)
		}
		free := qaRawFreeBlocks(t, recovered.data)
		oldState := araw.fileACL == oldBlock && bytes.Equal(aAll["1:shared"], oldValue) && braw.fileACL == oldBlock
		newState := araw.fileACL != 0 && araw.fileACL != oldBlock && bytes.Equal(aAll["1:shared"], newValue) && braw.fileACL == oldBlock
		if !oldState && !newState {
			t.Fatalf("cut %d: mixed attribute state: A acl=%d shared=%x, B acl=%d", point, araw.fileACL, aAll["1:shared"], braw.fileACL)
		}
		oldMagic, oldRefs, oldBlocks, _, _, _ := qaRawBlockHeader(t, recovered.data, oldBlock)
		if oldMagic != xattrMagic || oldBlocks != 1 {
			t.Fatalf("cut %d: old block header magic=%#x blocks=%d", point, oldMagic, oldBlocks)
		}
		if oldState {
			if oldRefs != 2 {
				t.Fatalf("cut %d: old state has %d users on old block", point, oldRefs)
			}
			if free != freeBase {
				t.Fatalf("cut %d: old state free blocks %d, want %d", point, free, freeBase)
			}
		} else {
			if oldRefs != 1 {
				t.Fatalf("cut %d: new state has %d users on old block", point, oldRefs)
			}
			magic, refs, blocks, _, _, _ := qaRawBlockHeader(t, recovered.data, araw.fileACL)
			if magic != xattrMagic || refs != 1 || blocks != 1 {
				t.Fatalf("cut %d: private block header magic=%#x refs=%d blocks=%d", point, magic, refs, blocks)
			}
			if !bytes.Equal(aAll["1:shared2"], []byte("shared-two")) {
				t.Fatalf("cut %d: share-a lost shared2 in new state", point)
			}
			if free != freeBase-1 {
				t.Fatalf("cut %d: new state free blocks %d, want %d", point, free, freeBase-1)
			}
		}
		if len(reopened.orphans) != 0 || reopened.sb.LastOrphan != 0 {
			t.Fatalf("cut %d: recovery left orphans %v", point, reopened.orphans)
		}
		if err := verifyVolume(recovered); err != nil {
			t.Fatalf("cut %d: verifyVolume: %v", point, err)
		}
		// A repeated replay from the same cut image must yield the same raw
		// xattr state, block references and free counts.
		again, againFS := recoverAt(t, append([]byte(nil), image...))
		if err := againFS.Unmount(); err != nil {
			t.Fatalf("cut %d: repeated recovery unmount: %v", point, err)
		}
		arawAgain := qaRawInodeAt(t, again.data, aNum)
		brawAgain := qaRawInodeAt(t, again.data, bNum)
		if !qaRawMapEqual(qaRawAll(araw), qaRawAll(arawAgain)) ||
			!qaRawMapEqual(qaRawAll(braw), qaRawAll(brawAgain)) ||
			araw.fileACL != arawAgain.fileACL || braw.fileACL != brawAgain.fileACL ||
			qaRawFreeBlocks(t, again.data) != free {
			t.Fatalf("cut %d: repeated replay differs", point)
		}
		if err := verifyVolume(again); err != nil {
			t.Fatalf("cut %d: verifyVolume after repeated replay: %v", point, err)
		}
		cuts++
	}
	if cuts < 2 {
		t.Fatalf("only %d crash cuts", cuts)
	}
	t.Logf("%d events, %d COW crash cuts recovered to one committed state", len(device.events), cuts)
}
