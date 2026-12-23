package ext4

import (
	"bytes"
	"sort"
	"testing"
)

// Regression coverage for F-01. Geometry 4096/256/32 leaves 92 bytes of
// inode body after the magic. Entries a and c use 20 bytes each plus the
// 32-byte value and 4-byte terminator, so they fit (76 bytes). Entries b
// and d use 20 bytes each plus the 4000-byte value, terminator and 32-byte
// block header, so they fit one external block (4076 bytes). A greedy fill
// keeps a and b in the body and needs 4108 bytes for c and d outside.

type xattrLayoutAttr struct {
	name  string
	value []byte
}

type xattrLayoutWant struct {
	index  uint8
	suffix string
	value  []byte
}

func xattrLayoutSet() []xattrLayoutAttr {
	return []xattrLayoutAttr{
		{"user.a", nil},
		{"user.b", nil},
		{"user.c", bytes.Repeat([]byte{'c'}, 32)},
		{"user.d", bytes.Repeat([]byte{'d'}, 4000)},
	}
}

func xattrLayoutValue(t testing.TB, attrs []xattrLayoutAttr, name string) []byte {
	t.Helper()
	for _, attr := range attrs {
		if attr.name == name {
			return attr.value
		}
	}
	t.Fatalf("unknown test attribute %q", name)
	return nil
}

func xattrLayoutPick(t testing.TB, attrs []xattrLayoutAttr, names ...string) []xattrLayoutWant {
	t.Helper()
	wants := make([]xattrLayoutWant, 0, len(names))
	for _, full := range names {
		name := xattrMustName(t, full)
		wants = append(wants, xattrLayoutWant{
			index:  name.Index,
			suffix: string(name.Suffix),
			value:  xattrLayoutValue(t, attrs, full),
		})
	}
	return wants
}

func xattrLayoutGeometry(t testing.TB, fs *FS, device *scratchDevice, inode *Inode) {
	t.Helper()
	blockSize, inodeSize, _, _, _ := qaGeometry(t, device.data)
	if blockSize != 4096 || inodeSize != 256 {
		t.Fatalf("image geometry block=%d inode=%d, want 4096/256", blockSize, inodeSize)
	}
	if int(fs.blockSize) != blockSize || int(fs.sb.InodeSize) != inodeSize {
		t.Fatalf("mounted geometry block=%d inode=%d, want %d/%d", fs.blockSize, fs.sb.InodeSize, blockSize, inodeSize)
	}
	if inode.ExtraIsize != 32 {
		t.Fatalf("inode %d extra_isize=%d, want 32", inode.Number, inode.ExtraIsize)
	}
	if !fs.sb.HasMetadataCsum() {
		t.Fatal("fixture has no metadata_csum; the block checksum oracle would be skipped")
	}
}

func xattrLayoutCheckRaw(t testing.TB, what string, raw []xattrRawEntry, wants []xattrLayoutWant, areaSize int) {
	t.Helper()
	if len(raw) != len(wants) {
		t.Fatalf("%s entries: got %d, want %d", what, len(raw), len(wants))
	}
	valueOff := areaSize
	for index := range wants {
		want := &wants[index]
		got := &raw[index]
		if got.index != want.index || string(got.suffix) != want.suffix ||
			got.size != len(want.value) || !bytes.Equal(got.value, want.value) {
			t.Fatalf("%s entry %d: index=%d suffix=%q size=%d, want index=%d suffix=%q size=%d",
				what, index, got.index, got.suffix, got.size, want.index, want.suffix, len(want.value))
		}
		if len(want.value) == 0 {
			if got.offs != 0 {
				t.Fatalf("%s entry %d empty value offset=%d, want 0", what, index, got.offs)
			}
			continue
		}
		valueOff -= round4(len(want.value))
		if got.offs != valueOff {
			t.Fatalf("%s entry %d value offset=%d, want %d", what, index, got.offs, valueOff)
		}
	}
}

func xattrLayoutState(t testing.TB, fs *FS, device *scratchDevice, inode *Inode, wantBody, wantBlock []xattrLayoutWant) {
	t.Helper()
	current := xattrReload(t, fs, inode)
	xattrLayoutGeometry(t, fs, device, current)

	start := goodOldIsize + int(current.ExtraIsize)
	if le32(current.raw, start) != xattrMagic {
		t.Fatalf("inode %d xattr body magic missing", current.Number)
	}
	bodyArea := current.raw[start+4:]
	bodyRaw := xattrParseRawArea(t, bodyArea, bodyArea, 0)
	xattrLayoutCheckRaw(t, "body", bodyRaw, wantBody, len(bodyArea))
	for index := range bodyRaw {
		if bodyRaw[index].hash != 0 {
			t.Fatalf("body entry %d hash=%08x, want 0", index, bodyRaw[index].hash)
		}
	}

	blockSize := int(fs.blockSize)
	if len(wantBlock) == 0 {
		if current.FileACL != 0 || current.Blocks512 != 0 {
			t.Fatalf("inode %d has external block %d sectors %d, want none", current.Number, current.FileACL, current.Blocks512)
		}
	} else {
		if current.FileACL == 0 {
			t.Fatalf("inode %d has no external attribute block", current.Number)
		}
		if current.Blocks512 != uint64(blockSize/512) {
			t.Fatalf("inode %d xattr sectors=%d, want %d", current.Number, current.Blocks512, blockSize/512)
		}
		block := current.FileACL
		blockData := xattrReadBlock(t, device, block, blockSize)
		if le32(blockData, 0) != xattrMagic || le32(blockData, 4) != 1 || le32(blockData, 8) != 1 {
			t.Fatalf("external block %d header magic=%08x refs=%d blocks=%d, want %08x/1/1",
				block, le32(blockData, 0), le32(blockData, 4), le32(blockData, 8), xattrMagic)
		}
		blockRaw := xattrParseRawArea(t, blockData[xattrBlockHeader:], blockData, xattrBlockHeader)
		xattrLayoutCheckRaw(t, "external block", blockRaw, wantBlock, blockSize)
		hashes := make([]uint32, len(blockRaw))
		for index := range blockRaw {
			hashes[index] = xattrEntryHash([]byte(wantBlock[index].suffix), wantBlock[index].value)
			if blockRaw[index].hash != hashes[index] {
				t.Fatalf("external entry %d hash=%08x, want %08x", index, blockRaw[index].hash, hashes[index])
			}
		}
		if le32(blockData, 0x0c) != xattrBlockHash(hashes) {
			t.Fatalf("external block hash=%08x, want %08x", le32(blockData, 0x0c), xattrBlockHash(hashes))
		}
		if fs.sb.HasMetadataCsum() && fs.xattrBlockChecksum(block, blockData) != le32(blockData, 0x10) {
			t.Fatalf("external block %d checksum=%08x, want %08x",
				block, le32(blockData, 0x10), fs.xattrBlockChecksum(block, blockData))
		}
	}

	present := make([]xattrLayoutWant, 0, len(wantBody)+len(wantBlock))
	present = append(present, wantBody...)
	present = append(present, wantBlock...)
	sort.Slice(present, func(i, j int) bool {
		left, right := present[i], present[j]
		if left.index != right.index {
			return left.index < right.index
		}
		if len(left.suffix) != len(right.suffix) {
			return len(left.suffix) < len(right.suffix)
		}
		return left.suffix < right.suffix
	})
	names, err := fs.XattrList(current)
	if err != nil {
		t.Fatalf("XattrList: %v", err)
	}
	if len(names) != len(present) {
		t.Fatalf("XattrList returned %d names, want %d", len(names), len(present))
	}
	for index := range present {
		want := &present[index]
		if names[index].Index != want.index || string(names[index].Suffix) != want.suffix {
			t.Fatalf("XattrList[%d]={%d,%q}, want {%d,%q}",
				index, names[index].Index, names[index].Suffix, want.index, want.suffix)
		}
		value, err := fs.XattrGet(current, XattrName{Index: want.index, Suffix: []byte(want.suffix)})
		if err != nil {
			t.Fatalf("XattrGet(%d:%s): %v", want.index, want.suffix, err)
		}
		if len(value) != len(want.value) || !bytes.Equal(value, want.value) {
			t.Fatalf("XattrGet(%d:%s) returned %d bytes, want %d", want.index, want.suffix, len(value), len(want.value))
		}
	}

	if err := verifyVolume(device); err != nil {
		t.Fatalf("verifyVolume: %v", err)
	}
	checkVolume(t, device)
}

func TestXattrLayoutFalseNoSpaceFullSet(t *testing.T) {
	fs, device := scratch(t, "canonical")
	inode := xattrNewFile(t, fs, "layout-full")
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	current := xattrReload(t, fs, inode)
	xattrLayoutGeometry(t, fs, device, current)
	freeBase, _ := fs.freeCounts()

	attrs := xattrLayoutSet()
	for _, attr := range attrs {
		if err := fs.XattrSet(current, xattrMustName(t, attr.name), attr.value, 0); err != nil {
			t.Fatalf("set %s (%d bytes): %v", attr.name, len(attr.value), err)
		}
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	xattrLayoutState(t, fs, device, inode,
		xattrLayoutPick(t, attrs, "user.a", "user.c"),
		xattrLayoutPick(t, attrs, "user.b", "user.d"))
	if freeNow, _ := fs.freeCounts(); freeNow != freeBase-1 {
		t.Fatalf("free blocks after full set=%d, want %d (one external block)", freeNow, freeBase-1)
	}
}

func TestXattrLayoutFalseNoSpaceIncremental(t *testing.T) {
	fs, device := scratch(t, "canonical")
	inode := xattrNewFile(t, fs, "layout-incremental")
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	current := xattrReload(t, fs, inode)
	xattrLayoutGeometry(t, fs, device, current)
	freeBase, _ := fs.freeCounts()

	attrs := xattrLayoutSet()
	steps := []struct {
		name  string
		body  []string
		block []string
	}{
		{"user.a", []string{"user.a"}, nil},
		{"user.c", []string{"user.a", "user.c"}, nil},
		{"user.d", []string{"user.a", "user.c"}, []string{"user.d"}},
		{"user.b", []string{"user.a", "user.c"}, []string{"user.b", "user.d"}},
	}
	for _, step := range steps {
		value := xattrLayoutValue(t, attrs, step.name)
		if err := fs.XattrSet(current, xattrMustName(t, step.name), value, 0); err != nil {
			t.Fatalf("set %s (%d bytes): %v", step.name, len(value), err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatalf("sync after %s: %v", step.name, err)
		}
		current = xattrReload(t, fs, inode)
		xattrLayoutState(t, fs, device, inode,
			xattrLayoutPick(t, attrs, step.body...),
			xattrLayoutPick(t, attrs, step.block...))
		wantFree := freeBase
		if len(step.block) > 0 {
			wantFree = freeBase - 1
		}
		if freeNow, _ := fs.freeCounts(); freeNow != wantFree {
			t.Fatalf("free blocks after %s=%d, want %d", step.name, freeNow, wantFree)
		}
	}
}

func xattrLayoutCost(entry xattrEntry) int {
	return xattrEntryHeader + round4(len(entry.suffix)) + round4(len(entry.value))
}

func xattrLayoutOracle(entries []xattrEntry, blockSize, inodeSize, extraIsize int) ([]bool, bool) {
	costs := make([]int, len(entries))
	total := 0
	for index := range entries {
		costs[index] = xattrLayoutCost(entries[index])
		total += costs[index]
	}
	bodyCap := inodeSize - goodOldIsize - extraIsize - 8
	if bodyCap < 0 {
		bodyCap = 0
	}
	blockCap := blockSize - xattrBlockHeader - 4
	best := -1
	var chosen []bool
	for mask := 0; mask < 1<<uint(len(entries)); mask++ {
		bodyCost := 0
		for index := range entries {
			if mask&(1<<uint(index)) != 0 {
				bodyCost += costs[index]
			}
		}
		if bodyCost > bodyCap || total-bodyCost > blockCap {
			continue
		}
		candidate := make([]bool, len(entries))
		for index := range entries {
			candidate[index] = mask&(1<<uint(index)) != 0
		}
		better := best < 0 || bodyCost > best
		if !better && bodyCost == best {
			for index := range entries {
				if candidate[index] == chosen[index] {
					continue
				}
				better = candidate[index]
				break
			}
		}
		if better {
			best, chosen = bodyCost, candidate
		}
	}
	if best < 0 {
		return nil, false
	}
	return chosen, true
}

func xattrLayoutCheckPlan(t testing.TB, plan xattrPlan, sorted []xattrEntry, mask []bool) {
	t.Helper()
	bodyAt, blockAt := 0, 0
	for index := range sorted {
		var got xattrEntry
		if mask[index] {
			if bodyAt >= len(plan.body) {
				t.Fatalf("plan body ended before canonical entry %d", index)
			}
			got = plan.body[bodyAt]
			bodyAt++
		} else {
			if blockAt >= len(plan.block) {
				t.Fatalf("plan block ended before canonical entry %d", index)
			}
			got = plan.block[blockAt]
			blockAt++
		}
		want := sorted[index]
		if got.index != want.index || !bytes.Equal(got.suffix, want.suffix) || !bytes.Equal(got.value, want.value) {
			t.Fatalf("canonical entry %d placed as {%d,%q,%d}, want {%d,%q,%d}",
				index, got.index, got.suffix, len(got.value), want.index, want.suffix, len(want.value))
		}
	}
	if bodyAt != len(plan.body) || blockAt != len(plan.block) {
		t.Fatalf("plan body=%d block=%d, oracle body=%d block=%d", len(plan.body), len(plan.block), bodyAt, blockAt)
	}
	for index := 1; index < len(plan.body); index++ {
		previous, current := plan.body[index-1], plan.body[index]
		if compareXattrKey(previous.index, previous.suffix, current.index, current.suffix) >= 0 {
			t.Fatalf("body entries %d,%d out of canonical order", index-1, index)
		}
	}
	for index := 1; index < len(plan.block); index++ {
		previous, current := plan.block[index-1], plan.block[index]
		if compareXattrKey(previous.index, previous.suffix, current.index, current.suffix) >= 0 {
			t.Fatalf("block entries %d,%d out of canonical order", index-1, index)
		}
	}
}

func TestXattrLayoutPlannerMatchesExhaustiveOracle(t *testing.T) {
	repeat := func(char byte, count int) []byte { return bytes.Repeat([]byte{char}, count) }
	cases := []struct {
		name       string
		entries    []xattrEntry
		blockSize  int
		inodeSize  int
		extra      int
		infeasible bool
	}{
		{
			name: "prompt-earliest-tie",
			entries: []xattrEntry{
				{index: 1, suffix: []byte("a"), value: nil},
				{index: 1, suffix: []byte("b"), value: nil},
				{index: 1, suffix: []byte("c"), value: repeat('c', 32)},
				{index: 1, suffix: []byte("d"), value: repeat('d', 4000)},
			},
			blockSize: 4096, inodeSize: 256, extra: 32,
		},
		{
			name: "all-inline-exact-body",
			entries: []xattrEntry{
				{index: 1, suffix: []byte("a"), value: nil},
				{index: 1, suffix: []byte("b"), value: nil},
				{index: 2, suffix: nil, value: nil},
				{index: 1, suffix: []byte("c"), value: repeat('c', 12)},
			},
			blockSize: 4096, inodeSize: 256, extra: 32,
		},
		{
			name: "mixed-indices-and-lengths",
			entries: []xattrEntry{
				{index: 1, suffix: []byte("aa"), value: repeat('1', 10)},
				{index: 1, suffix: []byte("z"), value: repeat('2', 18)},
				{index: 2, suffix: nil, value: []byte{1, 2, 3, 4}},
				{index: 4, suffix: []byte("trusted-long"), value: repeat('3', 40)},
				{index: 1, suffix: []byte("b"), value: nil},
			},
			blockSize: 4096, inodeSize: 256, extra: 32,
		},
		{
			name: "earliest-tie-prefers-first-over-completion-without-it",
			entries: []xattrEntry{
				{index: 1, suffix: []byte("a"), value: repeat('a', 44)},
				{index: 1, suffix: []byte("b"), value: repeat('b', 12)},
				{index: 1, suffix: []byte("c"), value: repeat('c', 28)},
				{index: 2, suffix: nil, value: nil},
			},
			blockSize: 4096, inodeSize: 256, extra: 32,
		},
		{
			name: "infeasible-exact-capacity-gap",
			entries: []xattrEntry{
				{index: 1, suffix: []byte("a"), value: nil},
				{index: 1, suffix: []byte("b"), value: nil},
				{index: 1, suffix: []byte("c"), value: repeat('c', 32)},
				{index: 1, suffix: []byte("d"), value: repeat('d', 4036)},
			},
			blockSize: 4096, inodeSize: 256, extra: 32, infeasible: true,
		},
		{
			name: "infeasible-total-overflow",
			entries: []xattrEntry{
				{index: 1, suffix: []byte("a"), value: nil},
				{index: 1, suffix: []byte("b"), value: nil},
				{index: 1, suffix: []byte("c"), value: repeat('c', 32)},
				{index: 1, suffix: []byte("d"), value: repeat('d', 4060)},
			},
			blockSize: 4096, inodeSize: 256, extra: 32, infeasible: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sorted := append([]xattrEntry(nil), tc.entries...)
			sortXattrEntries(sorted)
			mask, feasible := xattrLayoutOracle(sorted, tc.blockSize, tc.inodeSize, tc.extra)
			plan, err := planXattrLayout(tc.entries, tc.blockSize, tc.inodeSize, tc.extra)
			if tc.infeasible {
				if feasible {
					t.Fatal("oracle found a feasible layout")
				}
				if KindOf(err) != KindNoSpace {
					t.Fatalf("planner error = %v, want no space", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("planner rejected feasible set: %v", err)
			}
			if !feasible {
				t.Fatal("oracle found no feasible layout")
			}
			xattrLayoutCheckPlan(t, plan, sorted, mask)
		})
	}
}

func TestXattrLayoutPlannerCanonicalAndOrderIndependent(t *testing.T) {
	entries := []xattrEntry{
		{index: 1, suffix: []byte("zz"), value: bytes.Repeat([]byte{'z'}, 20)},
		{index: 4, suffix: []byte("t"), value: bytes.Repeat([]byte{'t'}, 300)},
		{index: 1, suffix: []byte("a"), value: []byte("v")},
		{index: 2, suffix: nil, value: []byte{1, 2, 3, 4, 5, 6, 7, 8}},
		{index: 1, suffix: []byte("bbb"), value: bytes.Repeat([]byte{'b'}, 50)},
	}
	sorted := append([]xattrEntry(nil), entries...)
	sortXattrEntries(sorted)
	mask, feasible := xattrLayoutOracle(sorted, 4096, 256, 32)
	if !feasible {
		t.Fatal("oracle found no feasible layout")
	}
	base, err := planXattrLayout(entries, 4096, 256, 32)
	if err != nil {
		t.Fatal(err)
	}
	xattrLayoutCheckPlan(t, base, sorted, mask)
	for shift := 1; shift < len(entries); shift++ {
		rotated := append([]xattrEntry(nil), entries[shift:]...)
		rotated = append(rotated, entries[:shift]...)
		plan, err := planXattrLayout(rotated, 4096, 256, 32)
		if err != nil {
			t.Fatalf("rotation %d: %v", shift, err)
		}
		xattrLayoutCheckPlan(t, plan, sorted, mask)
		if len(plan.body) != len(base.body) || len(plan.block) != len(base.block) {
			t.Fatalf("rotation %d changed placement sizes", shift)
		}
		for index := range base.body {
			if !bytes.Equal(plan.body[index].suffix, base.body[index].suffix) ||
				!bytes.Equal(plan.body[index].value, base.body[index].value) {
				t.Fatalf("rotation %d changed body entry %d", shift, index)
			}
		}
		for index := range base.block {
			if !bytes.Equal(plan.block[index].suffix, base.block[index].suffix) ||
				!bytes.Equal(plan.block[index].value, base.block[index].value) {
				t.Fatalf("rotation %d changed block entry %d", shift, index)
			}
		}
	}
}

func TestXattrLayoutPlannerEntryLimit(t *testing.T) {
	entries := make([]xattrEntry, 2*maxXattrEntries+1)
	for index := range entries {
		entries[index] = xattrEntry{index: 1, suffix: []byte("a")}
	}
	if _, err := planXattrLayout(entries, 4096, 256, 32); KindOf(err) != KindNoSpace {
		t.Fatalf("513 entries = %v, want no space", err)
	}
}
