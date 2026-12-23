package ext4

// QA acceptance tests for M7 X01/X02/X05/X06 at the ext4 API boundary:
// name parsing and flags, same-value no-op, stale handles, read-only mounts,
// geometry-aware boundary math (1/2/4 KiB layouts without promotion), and
// ENOSPC/allocator rollback against a raw baseline.

import (
	"bytes"
	"strings"
	"testing"
)

func qaNewFile(t testing.TB, fs *FS, name string) *Inode {
	t.Helper()
	inode, err := fs.Create(root(t, fs), []byte(name), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return inode
}

func TestAcceptanceXattrNameValidation(t *testing.T) {
	good := []struct {
		full string
		idx  uint8
		sfx  string
	}{
		{"user.x", 1, "x"},
		{"user." + strings.Repeat("a", 250), 1, strings.Repeat("a", 250)},
		{"trusted.t", 4, "t"},
		{"security.s", 6, "s"},
		{"system.s", 7, "s"},
		{"system.posix_acl_access", 2, ""},
		{"system.posix_acl_default", 3, ""},
		{"system.richacl", 8, ""},
	}
	for _, tc := range good {
		name, err := ParseXattrName([]byte(tc.full))
		if err != nil {
			t.Fatalf("ParseXattrName(%q): %v", tc.full, err)
		}
		if name.Index != tc.idx || string(name.Suffix) != tc.sfx {
			t.Fatalf("ParseXattrName(%q) = {%d,%q}, want {%d,%q}", tc.full, name.Index, name.Suffix, tc.idx, tc.sfx)
		}
	}
	bad := []struct {
		full []byte
		kind Kind
	}{
		{[]byte("user."), KindInvalid},
		{[]byte("trusted."), KindInvalid},
		{[]byte("security."), KindInvalid},
		{[]byte("system."), KindInvalid},
		{[]byte("user.a\x00b"), KindInvalid},
		{[]byte("user." + strings.Repeat("b", 251)), KindNameTooLong},
		{[]byte("bogus.x"), KindUnsupported},
		{[]byte("gnu.unknown"), KindUnsupported},
	}
	for _, tc := range bad {
		_, err := ParseXattrName(tc.full)
		if KindOf(err) != tc.kind {
			t.Fatalf("ParseXattrName(%q) = %v, want %v", tc.full, err, tc.kind)
		}
	}
	// A suffix is owned by XattrName: mutating the parsed suffix or the
	// caller's input must not alias the other.
	input := []byte("user.copy")
	name, err := ParseXattrName(input)
	if err != nil {
		t.Fatal(err)
	}
	input[5] = 'X'
	if string(name.Suffix) != "copy" {
		t.Fatalf("suffix aliases the caller's buffer: %q", name.Suffix)
	}
	name.Suffix[0] = 'Y'
	if string(name.Suffix) != "Yopy" {
		t.Fatal("owned suffix not mutable")
	}
}

func TestAcceptanceXattrAPIErrorsAndNoOp(t *testing.T) {
	fs, device := scratch(t, "canonical")
	file := qaNewFile(t, fs, "qa-api-file")
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	name := qaName(t, "user.alpha")
	if err := fs.XattrSet(file, name, []byte("one"), 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	saved := append([]byte(nil), device.data...)
	current := ok(fs.Inode(file.Number))

	// Same-value set is a real no-op: no pending transaction, no bytes
	// written, no ctime change.
	changeBefore := current.Change
	if err := fs.XattrSet(current, name, []byte("one"), 0); err != nil {
		t.Fatalf("same-value set: %v", err)
	}
	if fs.Pending() {
		t.Fatal("same-value set left a pending transaction")
	}
	if !bytes.Equal(device.data, saved) {
		t.Fatal("same-value set wrote the device")
	}
	if after := ok(fs.Inode(file.Number)); after.Change != changeBefore {
		t.Fatalf("same-value set changed ctime: %v -> %v", changeBefore, after.Change)
	}

	// Every failed operation is atomic: no pending state and no disk bytes.
	checks := []struct {
		what string
		run  func() error
		kind Kind
	}{
		{"create existing", func() error { return fs.XattrSet(current, name, []byte("two"), XattrCreate) }, KindExists},
		{"replace missing", func() error { return fs.XattrSet(current, qaName(t, "user.missing"), []byte("v"), XattrReplace) }, KindNoAttr},
		{"both flags missing", func() error {
			return fs.XattrSet(current, qaName(t, "user.new"), []byte("v"), XattrCreate|XattrReplace)
		}, KindNoAttr},
		{"both flags existing", func() error {
			return fs.XattrSet(current, name, []byte("v"), XattrCreate|XattrReplace)
		}, KindExists},
		{"unknown flag", func() error { return fs.XattrSet(current, qaName(t, "user.new"), []byte("v"), 0x80) }, KindInvalid},
		{"oversize value", func() error {
			return fs.XattrSet(current, qaName(t, "user.new"), make([]byte, MaxXattrValue+1), 0)
		}, KindInvalid},
		{"empty suffix", func() error { return fs.XattrSet(current, XattrName{Index: 1}, []byte("v"), 0) }, KindInvalid},
		{"unknown index", func() error {
			return fs.XattrSet(current, XattrName{Index: 10, Suffix: []byte("x")}, []byte("v"), 0)
		}, KindUnsupported},
		{"get missing", func() error { _, err := fs.XattrGet(current, qaName(t, "user.missing")); return err }, KindNoAttr},
		{"remove missing", func() error { return fs.XattrRemove(current, qaName(t, "user.missing")) }, KindNoAttr},
		{"remove empty suffix", func() error { return fs.XattrRemove(current, XattrName{Index: 1}) }, KindInvalid},
	}
	for _, check := range checks {
		err := check.run()
		if KindOf(err) != check.kind {
			t.Fatalf("%s: got %v, want %v", check.what, err, check.kind)
		}
		if fs.Pending() {
			t.Fatalf("%s left a pending transaction", check.what)
		}
		if !bytes.Equal(device.data, saved) {
			t.Fatalf("%s wrote the device", check.what)
		}
	}
	if got, err := fs.XattrGet(current, name); err != nil || string(got) != "one" {
		t.Fatalf("value after failed operations: %q %v", got, err)
	}

	// A freed and reused inode changes generation: the stale handle must
	// fail without touching the new object.
	stale := qaNewFile(t, fs, "qa-stale")
	if err := fs.Unlink(root(t, fs), []byte("qa-stale")); err != nil {
		t.Fatal(err)
	}
	fresh := qaNewFile(t, fs, "qa-stale")
	if fresh.Number != stale.Number || fresh.Generation == stale.Generation {
		t.Fatalf("expected inode reuse with a new generation: %d/%d, %d/%d", fresh.Number, stale.Number, fresh.Generation, stale.Generation)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.XattrSet(stale, qaName(t, "user.x"), []byte("v"), 0); KindOf(err) != KindStale {
		t.Fatalf("stale set: %v, want stale", err)
	}
	if err := fs.XattrRemove(stale, qaName(t, "user.x")); KindOf(err) != KindStale {
		t.Fatalf("stale remove: %v, want stale", err)
	}
	if names, err := fs.XattrList(ok(fs.Inode(fresh.Number))); err != nil || len(names) != 0 {
		t.Fatalf("stale operation touched the new inode: %v %v", names, err)
	}
	if fs.Pending() {
		t.Fatal("stale operation left pending state")
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
}

func TestAcceptanceXattrReadOnlyAndNoPromotion(t *testing.T) {
	ro := mount(t, fixture(t, "canonical"))
	hello := resolve(t, ro, "/hello.txt")
	names, err := ro.XattrList(hello)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0].Index != 1 || string(names[0].Suffix) != "large" ||
		names[1].Index != 1 || string(names[1].Suffix) != "small" {
		t.Fatalf("canonical fixture attribute order: %+v", names)
	}
	if got, err := ro.XattrGet(hello, names[0]); err != nil || !bytes.Equal(got, bytes.Repeat([]byte{'x'}, 600)) {
		t.Fatalf("large fixture value: %d bytes, %v", len(got), err)
	}
	if got, err := ro.XattrGet(hello, names[1]); err != nil || string(got) != "inline-value" {
		t.Fatalf("small fixture value: %q %v", got, err)
	}
	if err := ro.XattrSet(hello, qaName(t, "user.x"), []byte("v"), 0); KindOf(err) != KindReadOnly {
		t.Fatalf("read-only set: %v", err)
	}
	if err := ro.XattrRemove(hello, names[1]); KindOf(err) != KindReadOnly {
		t.Fatalf("read-only remove: %v", err)
	}
	if ro.Pending() {
		t.Fatal("read-only xattr calls left pending state")
	}
	for _, name := range []string{"legacy", "blockmap-1k"} {
		_, err := Mount(fixture(t, name), Options{Writable: true, Clock: testClock()})
		if KindOf(err) != KindReadOnly {
			t.Fatalf("writable mount of %s = %v, want read-only (no feature promotion)", name, err)
		}
	}
}

func TestAcceptanceXattrGeometryBoundaries(t *testing.T) {
	type geometry struct {
		blockSize, inodeSize, extra int
	}
	geometries := []geometry{
		{4096, 256, 32},
		{2048, 256, 32},
		{1024, 256, 32},
		{4096, 128, 0},
	}
	for _, g := range geometries {
		bodyCap := g.inodeSize - (goodOldIsize + g.extra + 4)
		entryCost := xattrEntryHeader + round4(1) // suffix "a"
		// A value that exactly fills the inode-body area stays in the body;
		// one more byte spills into the external block.
		if bodyCap >= entryCost+4 {
			valueLen := (bodyCap - entryCost - 4) &^ 3
			plan, err := planXattrLayout([]xattrEntry{{index: 1, suffix: []byte("a"), value: make([]byte, valueLen)}}, g.blockSize, g.inodeSize, g.extra)
			if err != nil {
				t.Fatalf("geometry %+v exact body: %v", g, err)
			}
			if len(plan.body) != 1 || len(plan.block) != 0 {
				t.Fatalf("geometry %+v exact body: body=%d block=%d", g, len(plan.body), len(plan.block))
			}
			plan, err = planXattrLayout([]xattrEntry{{index: 1, suffix: []byte("a"), value: make([]byte, valueLen+1)}}, g.blockSize, g.inodeSize, g.extra)
			if err != nil {
				t.Fatalf("geometry %+v body+1: %v", g, err)
			}
			if len(plan.body) != 0 || len(plan.block) != 1 {
				t.Fatalf("geometry %+v body+1: body=%d block=%d, want spill to block", g, len(plan.body), len(plan.block))
			}
		}
		// The external block boundary is geometry-derived, not hardcoded to
		// 4 KiB: the largest padded value that fits succeeds, one more byte
		// is KindNoSpace.
		maxValue := (g.blockSize - xattrBlockHeader - entryCost - 4) &^ 3
		if maxValue > bodyCap && maxValue <= MaxXattrValue {
			plan, err := planXattrLayout([]xattrEntry{{index: 1, suffix: []byte("a"), value: make([]byte, maxValue)}}, g.blockSize, g.inodeSize, g.extra)
			if err != nil {
				t.Fatalf("geometry %+v max block value %d: %v", g, maxValue, err)
			}
			if len(plan.body) != 0 || len(plan.block) != 1 || len(plan.block[0].value) != maxValue {
				t.Fatalf("geometry %+v max block placement: body=%d block=%d", g, len(plan.body), len(plan.block))
			}
			if _, err := planXattrLayout([]xattrEntry{{index: 1, suffix: []byte("a"), value: make([]byte, maxValue+1)}}, g.blockSize, g.inodeSize, g.extra); KindOf(err) != KindNoSpace {
				t.Fatalf("geometry %+v block+1 = %v, want no space", g, err)
			}
		}
	}
	if _, err := planXattrLayout(nil, 4096, 256, 33); KindOf(err) != KindCorrupt {
		t.Fatalf("unaligned extra-isize = %v, want corrupt geometry", err)
	}
	big := []xattrEntry{{index: 1, suffix: []byte("a"), value: make([]byte, MaxXattrValue+1)}}
	if _, err := planXattrLayout(big, 4096, 256, 32); KindOf(err) != KindInvalid {
		t.Fatalf("value above MaxXattrValue = %v, want invalid", err)
	}
}

func TestAcceptanceXattrENOSPCBaseline(t *testing.T) {
	fs, device := scratch(t, "xattr-shared")
	a := resolve(t, fs, "/share-a")
	b := resolve(t, fs, "/share-b")
	oldBlock := a.FileACL
	oldValue := bytes.Repeat([]byte{'S'}, 700)
	newValue := bytes.Repeat([]byte{'Q'}, 700)
	if oldBlock == 0 || oldBlock != b.FileACL {
		t.Fatalf("fixture precondition: share-a ACL %d, share-b ACL %d", oldBlock, b.FileACL)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	freeCount, _ := fs.freeCounts()
	freeBefore := uint64(freeCount)
	saved := append([]byte(nil), device.data...)
	reserved := fs.sb.ReservedBlocks

	// Allocator failure: no block is available for the COW.
	fs.sb.ReservedBlocks = freeBefore
	err := fs.XattrSet(a, qaName(t, "user.shared"), newValue, 0)
	fs.sb.ReservedBlocks = reserved
	if KindOf(err) != KindNoSpace {
		t.Fatalf("COW with no allocatable block = %v, want no space", err)
	}
	if fs.Pending() {
		t.Fatal("failed COW left pending state")
	}
	if !bytes.Equal(device.data, saved) {
		t.Fatal("failed COW wrote the device")
	}
	raw := qaRawParse(t, device.data, "/share-a")
	if raw.fileACL != oldBlock || !bytes.Equal(qaRawAll(raw)["1:shared"], oldValue) {
		t.Fatalf("failed COW changed raw attributes: acl=%d attrs=%v", raw.fileACL, qaRawAll(raw))
	}
	if _, refs, _, _, _, _ := qaRawBlockHeader(t, device.data, oldBlock); refs != 2 {
		t.Fatalf("failed COW changed old block refcount to %d, want 2", refs)
	}
	if got := qaRawFreeBlocks(t, device.data); got != freeBefore {
		t.Fatalf("free blocks after failed COW = %d, want %d", got, freeBefore)
	}

	// A body-only addition needs no block and succeeds even while every
	// free block is reserved. It leaves a pending batch, which the next
	// failed COW must preserve untouched.
	fs.sb.ReservedBlocks = freeBefore
	err = fs.XattrSet(a, qaName(t, "user.extra"), []byte("extra"), 0)
	fs.sb.ReservedBlocks = reserved
	if err != nil {
		t.Fatalf("body-only set with no allocatable blocks: %v", err)
	}
	if !fs.Pending() {
		t.Fatal("body-only set left no pending batch")
	}
	savedPending := append([]byte(nil), device.data...)
	fs.sb.ReservedBlocks = freeBefore
	err = fs.XattrSet(a, qaName(t, "user.shared"), newValue, 0)
	fs.sb.ReservedBlocks = reserved
	if KindOf(err) != KindNoSpace {
		t.Fatalf("COW over pending batch = %v, want no space", err)
	}
	if !fs.Pending() {
		t.Fatal("failed COW dropped the earlier pending batch")
	}
	if !bytes.Equal(device.data, savedPending) {
		t.Fatal("failed COW over a pending batch wrote the device")
	}
	if _, refs, _, _, _, _ := qaRawBlockHeader(t, device.data, oldBlock); refs != 2 {
		t.Fatalf("pending failure changed old block refcount to %d", refs)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if got, err := fs.XattrGet(resolve(t, fs, "/share-a"), qaName(t, "user.extra")); err != nil || string(got) != "extra" {
		t.Fatalf("pending body-only value after sync: %q %v", got, err)
	}
	if got, err := fs.XattrGet(resolve(t, fs, "/share-a"), qaName(t, "user.shared")); err != nil || !bytes.Equal(got, oldValue) {
		t.Fatalf("old value after failed COW and sync: %x %v", got, err)
	}
	if got, err := fs.XattrGet(resolve(t, fs, "/share-b"), qaName(t, "user.shared")); err != nil || !bytes.Equal(got, oldValue) {
		t.Fatalf("peer value after failed COW: %x %v", got, err)
	}
	if got := qaRawFreeBlocks(t, device.data); got != freeBefore {
		t.Fatalf("free blocks after body-only sync = %d, want %d", got, freeBefore)
	}

	// Planning ENOSPC on an attribute-free file: the largest block value
	// plus one byte is refused before staging anything.
	plain := resolve(t, fs, "/plain")
	saved = append([]byte(nil), device.data...)
	entryCost := xattrEntryHeader + 4 // suffix "a"
	maxValue := (4096 - xattrBlockHeader - entryCost - 4) &^ 3
	if err := fs.XattrSet(plain, qaName(t, "user.a"), make([]byte, maxValue+1), 0); KindOf(err) != KindNoSpace {
		t.Fatalf("planning overflow = %v, want no space", err)
	}
	if fs.Pending() || !bytes.Equal(device.data, saved) {
		t.Fatal("planning overflow left state")
	}
	if names, err := fs.XattrList(plain); err != nil || len(names) != 0 {
		t.Fatalf("planning overflow left attributes: %v %v", names, err)
	}

	// Once the allocator is usable again the COW succeeds and keeps the
	// pending body-only attribute, the peer and the accounting consistent.
	if err := fs.XattrSet(resolve(t, fs, "/share-a"), qaName(t, "user.shared"), newValue, 0); err != nil {
		t.Fatalf("COW retry after rollback: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	aAfter := qaRawParse(t, device.data, "/share-a")
	bAfter := qaRawParse(t, device.data, "/share-b")
	if aAfter.fileACL == 0 || aAfter.fileACL == oldBlock {
		t.Fatalf("retry COW did not get a new block: old %d new %d", oldBlock, aAfter.fileACL)
	}
	if !bytes.Equal(qaRawAll(aAfter)["1:shared"], newValue) || string(qaRawAll(aAfter)["1:extra"]) != "extra" {
		t.Fatalf("share-a after retry: %v", qaRawAll(aAfter))
	}
	if bAfter.fileACL != oldBlock || !bytes.Equal(qaRawAll(bAfter)["1:shared"], oldValue) {
		t.Fatal("peer changed across failed COW and retry")
	}
	if _, refs, _, _, _, _ := qaRawBlockHeader(t, device.data, oldBlock); refs != 1 {
		t.Fatalf("old block refcount after retry = %d, want 1", refs)
	}
	if got := qaRawFreeBlocks(t, device.data); got != freeBefore-1 {
		t.Fatalf("free blocks after successful COW = %d, want %d", got, freeBefore-1)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
}

func TestAcceptanceXattrCorruptFailClosed(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, fs *FS, block []byte)
	}{
		{
			name: "xattr-block-checksum",
			mutate: func(t *testing.T, fs *FS, block []byte) {
				block[0x10] ^= 0xff
			},
		},
		{
			name: "refcount-zero",
			mutate: func(t *testing.T, fs *FS, block []byte) {
				putLE32(block[4:], 0)
			},
		},
		{
			name: "entry-value-offset-outside-block",
			mutate: func(t *testing.T, fs *FS, block []byte) {
				// First external entry starts at 32. Its value offset is a
				// little-endian u16 at entry+2; point it beyond the block.
				putLE16(block[32+2:], 0xfff0)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs, device := scratch(t, "xattr-mixed")
			inode := resolve(t, fs, "/mixed")
			blockNumber := inode.FileACL
			if blockNumber == 0 {
				t.Fatal("/mixed has no xattr block")
			}
			blockSize, _, _, _, _ := qaGeometry(t, device.data)
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			// Work on a copy so the checksum helper sees the final bytes.
			raw := append([]byte(nil), device.data[blockNumber*uint64(blockSize):(blockNumber+1)*uint64(blockSize)]...)
			tc.mutate(t, fs, raw)
			if tc.name != "xattr-block-checksum" {
				// Recompute the checksum so the structural corruption, not a
				// stale checksum, is what fails closed.
				putLE32(raw[0x10:], fs.xattrBlockChecksum(blockNumber, raw))
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			copy(device.data[blockNumber*uint64(blockSize):(blockNumber+1)*uint64(blockSize)], raw)
			fs2, err := mountScratch(device, testClock())
			if err != nil {
				t.Fatalf("mount after corruption: %v", err)
			}
			inode = resolve(t, fs2, "/mixed")
			savedAfterMount := append([]byte(nil), device.data...)
			if _, err := fs2.XattrList(inode); KindOf(err) != KindCorrupt {
				t.Fatalf("list corrupt: %v, want corrupt", err)
			}
			if _, err := fs2.XattrGet(inode, qaName(t, "user.inline")); KindOf(err) != KindCorrupt {
				t.Fatalf("get corrupt: %v, want corrupt", err)
			}
			if err := fs2.XattrSet(inode, qaName(t, "user.attack"), []byte("v"), 0); KindOf(err) != KindCorrupt {
				t.Fatalf("set corrupt: %v, want corrupt", err)
			}
			if err := fs2.XattrRemove(inode, qaName(t, "user.large")); KindOf(err) != KindCorrupt {
				t.Fatalf("remove corrupt: %v, want corrupt", err)
			}
			if fs2.Pending() {
				t.Fatal("corrupt xattr operation left pending state")
			}
			if !bytes.Equal(device.data, savedAfterMount) {
				t.Fatal("fail-closed corrupt xattr operation wrote the device")
			}
		})
	}
}
