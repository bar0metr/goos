package ext4

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// Independent QA regression coverage for the original C04 invariant:
// no metadata block may be allocated or freed as data. Helpers in this file
// derive the protected ranges from raw fixture bytes through the existing
// qaSparse* oracle and never consult the production placement/free guard.

const qaFreeProtectedReason = "freeing protected metadata block"

type qaFreeRange struct {
	first, last uint64
	kind        string
	group       int
}

func qaFreeProtectedRanges(t testing.TB, data []byte) []qaFreeRange {
	t.Helper()
	image := qaSparseLoad(t, data)
	itable := uint64(image.InodesPerGroup) * uint64(image.InodeSize) / image.BlockSize
	var ranges []qaFreeRange
	appendRange := func(first, last uint64, kind string, group int) {
		if first < last {
			ranges = append(ranges, qaFreeRange{first: first, last: last, kind: kind, group: group})
		}
	}
	for group := 0; group < image.Groups; group++ {
		if qaSparseHasSuper(image, uint64(group)) {
			first, last, ok := qaSparseSpan(image, group)
			if !ok {
				t.Fatalf("%s: group %d superblock span does not fit", "fixture", group)
			}
			appendRange(first, first+1, "super", group)
			appendRange(first+1, first+1+image.DescBlocks, "gdt", group)
			appendRange(first+1+image.DescBlocks, last, "reserved-gdt", group)
		}
		desc := image.Group[group]
		appendRange(desc.BlockBitmap, desc.BlockBitmap+1, "block-bitmap", group)
		appendRange(desc.InodeBitmap, desc.InodeBitmap+1, "inode-bitmap", group)
		appendRange(desc.InodeTable, desc.InodeTable+itable, "inode-table", group)
	}
	return ranges
}

func qaFreeIsProtected(ranges []qaFreeRange, block uint64) (qaFreeRange, bool) {
	for _, r := range ranges {
		if block >= r.first && block < r.last {
			return r, true
		}
	}
	return qaFreeRange{}, false
}

func qaFreeTargetBlock(t testing.TB, data []byte, image *qaSparseImage, kind string, group int) uint64 {
	t.Helper()
	switch kind {
	case "primary-gdt":
		if image.DescBlocks == 0 {
			t.Fatal("fixture has no descriptor blocks")
		}
		return image.FirstDataBlock + 1
	case "primary-reserved-first":
		if image.ReservedGDT == 0 {
			t.Fatalf("fixture has no primary reserved GDT blocks")
		}
		return image.FirstDataBlock + 1 + image.DescBlocks
	case "primary-reserved-last":
		if image.ReservedGDT == 0 {
			t.Fatalf("fixture has no primary reserved GDT blocks")
		}
		_, last, ok := qaSparseSpan(image, 0)
		if !ok {
			t.Fatal("primary span does not fit")
		}
		return last - 1
	case "backup-super":
		if group <= 0 || group >= image.Groups || !qaSparseHasSuper(image, uint64(group)) {
			t.Fatalf("group %d is not a backup superblock group", group)
		}
		return image.groupStart(group)
	case "backup-gdt":
		if group <= 0 || group >= image.Groups || !qaSparseHasSuper(image, uint64(group)) {
			t.Fatalf("group %d is not a backup descriptor group", group)
		}
		return image.groupStart(group) + 1
	case "backup-reserved-first":
		if group <= 0 || group >= image.Groups || !qaSparseHasSuper(image, uint64(group)) || image.ReservedGDT == 0 {
			t.Fatalf("group %d has no backup reserved GDT blocks", group)
		}
		return image.groupStart(group) + 1 + image.DescBlocks
	case "backup-reserved-last":
		if group <= 0 || group >= image.Groups || !qaSparseHasSuper(image, uint64(group)) || image.ReservedGDT == 0 {
			t.Fatalf("group %d has no backup reserved GDT blocks", group)
		}
		_, last, ok := qaSparseSpan(image, group)
		if !ok {
			t.Fatalf("group %d span does not fit", group)
		}
		return last - 1
	case "block-bitmap":
		if group < 0 || group >= image.Groups {
			t.Fatalf("group %d outside image", group)
		}
		return image.Group[group].BlockBitmap
	case "inode-bitmap":
		if group < 0 || group >= image.Groups {
			t.Fatalf("group %d outside image", group)
		}
		return image.Group[group].InodeBitmap
	case "inode-table-first":
		if group < 0 || group >= image.Groups {
			t.Fatalf("group %d outside image", group)
		}
		return image.Group[group].InodeTable
	case "inode-table-last":
		if group < 0 || group >= image.Groups {
			t.Fatalf("group %d outside image", group)
		}
		itable := uint64(image.InodesPerGroup) * uint64(image.InodeSize) / image.BlockSize
		if itable == 0 {
			t.Fatal("fixture has a zero-block inode table")
		}
		return image.Group[group].InodeTable + itable - 1
	default:
		t.Fatalf("unknown protected target kind %q", kind)
		return 0
	}
}

type qaFreeBlockState struct {
	meta bool
	sum  [32]byte
}

type qaFreeTxnSnapshot struct {
	present         bool
	meta, data      int
	freeBlocks      int64
	freeInodes      int64
	stepStart       int
	stepCost        int
	freed           []freedRun
	orphans         []uint32
	orphansEdited   bool
	orphanFileEdits map[int]uint32
	blocks          map[uint64]qaFreeBlockState
}

func qaFreeSnapshotTxn(t *txn) qaFreeTxnSnapshot {
	if t == nil {
		return qaFreeTxnSnapshot{}
	}
	snapshot := qaFreeTxnSnapshot{
		present:       true,
		meta:          t.meta,
		data:          t.data,
		freeBlocks:    t.freeBlocks,
		freeInodes:    t.freeInodes,
		stepStart:     t.stepStart,
		stepCost:      t.stepCost,
		freed:         append([]freedRun(nil), t.freed...),
		orphans:       append([]uint32(nil), t.orphans...),
		orphansEdited: t.orphansEdited,
		blocks:        make(map[uint64]qaFreeBlockState, len(t.blocks)),
	}
	if len(t.orphanFileEdits) > 0 {
		snapshot.orphanFileEdits = make(map[int]uint32, len(t.orphanFileEdits))
		for slot, value := range t.orphanFileEdits {
			snapshot.orphanFileEdits[slot] = value
		}
	}
	for block, staged := range t.blocks {
		snapshot.blocks[block] = qaFreeBlockState{meta: staged.meta, sum: sha256.Sum256(staged.data)}
	}
	return snapshot
}

type qaFreeMountSnapshot struct {
	writes, flushes   int
	pending           qaFreeTxnSnapshot
	pendingPresent    bool
	logPresent        bool
	logHead, logSeq   uint32
	logTail, logTailS uint32
}

func qaFreeCapture(fs *FS, device *scratchDevice) qaFreeMountSnapshot {
	snapshot := qaFreeMountSnapshot{
		writes:         device.writes,
		flushes:        device.flushes,
		pending:        qaFreeSnapshotTxn(fs.pending),
		pendingPresent: fs.Pending(),
	}
	if fs.log != nil {
		snapshot.logPresent = true
		snapshot.logHead, snapshot.logSeq = fs.log.head, fs.log.seq
		snapshot.logTail, snapshot.logTailS = fs.log.tail, fs.log.tailSeq
	}
	return snapshot
}

func qaFreeUnchanged(t *testing.T, fs *FS, device *scratchDevice, before qaFreeMountSnapshot) {
	t.Helper()
	if fs.txn != nil {
		t.Fatal("failed freeBlocks left the running transaction active")
	}
	if fs.Pending() != before.pendingPresent {
		t.Fatalf("failed freeBlocks changed Pending: %v -> %v", before.pendingPresent, fs.Pending())
	}
	if after := qaFreeSnapshotTxn(fs.pending); !reflect.DeepEqual(after, before.pending) {
		t.Fatalf("failed freeBlocks changed the pending transaction: before=%+v after=%+v", before.pending, after)
	}
	if device.writes != before.writes || device.flushes != before.flushes {
		t.Fatalf("failed freeBlocks touched the device: writes %d->%d flushes %d->%d", before.writes, device.writes, before.flushes, device.flushes)
	}
	if before.logPresent {
		if fs.log == nil {
			t.Fatal("failed freeBlocks dropped the journal log")
		}
		if fs.log.head != before.logHead || fs.log.seq != before.logSeq || fs.log.tail != before.logTail || fs.log.tailSeq != before.logTailS {
			t.Fatal("failed freeBlocks changed journal log state")
		}
	}
}

// qaFreeExpectRefused runs one freeBlocks call in an isolated mutate and then
// aborts it with a sentinel regardless of the freeBlocks result. It asserts
// the exact error class/substring, unchanged pending/device/journal state and,
// when requested, that the running transaction did not stage or alter a byte.
func qaFreeExpectRefused(t *testing.T, fs *FS, device *scratchDevice, start, count uint64, reason string, noStaging bool) error {
	t.Helper()
	before := qaFreeCapture(fs, device)
	sentinel := errors.New("qa free refusal sentinel")
	var callErr error
	var staged bool
	err := fs.mutate(func() error {
		txnBefore := qaFreeSnapshotTxn(fs.txn)
		callErr = fs.freeBlocks(start, count)
		if noStaging && !reflect.DeepEqual(txnBefore, qaFreeSnapshotTxn(fs.txn)) {
			staged = true
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("mutate sentinel = %v, want sentinel", err)
	}
	if staged {
		t.Fatalf("freeBlocks(%d,%d) staged transaction state before refusing", start, count)
	}
	if callErr == nil {
		t.Fatalf("freeBlocks(%d,%d) succeeded, want error containing %q", start, count, reason)
	}
	if KindOf(callErr) != KindCorrupt {
		t.Fatalf("freeBlocks(%d,%d) error = %v, want KindCorrupt", start, count, callErr)
	}
	if reason != "" && !strings.Contains(callErr.Error(), reason) {
		t.Fatalf("freeBlocks(%d,%d) error %q does not contain %q", start, count, callErr.Error(), reason)
	}
	qaFreeUnchanged(t, fs, device, before)
	return callErr
}

func qaFreeFresh(t *testing.T, name string) (*FS, *scratchDevice) {
	t.Helper()
	device := &scratchDevice{data: fixture(t, name).data}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("%s: writable mount: %v", name, err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("%s: baseline Sync: %v", name, err)
	}
	return fs, device
}

func qaFreeFinish(t *testing.T, fs *FS, device *scratchDevice, fixtureName string) {
	t.Helper()
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s: unmount: %v", fixtureName, err)
	}
	qaSparseStateClean(t, device.data)
	qaSparseChecksums(t, device.data)
	qaSparseBackupsUnchanged(t, fixture(t, fixtureName).data, device.data)
	if err := verifyVolume(device); err != nil {
		t.Fatalf("%s: verifyVolume after free tests: %v", fixtureName, err)
	}
}

func qaFreeAllocated(t testing.TB, data []byte, image *qaSparseImage, block uint64) bool {
	t.Helper()
	group := int((block - image.FirstDataBlock) / image.BlocksPerGroup)
	if group < 0 || group >= image.Groups {
		t.Fatalf("block %d outside image", block)
	}
	bitmap := qaSparseBitmap(t, data, image, group)
	return qaSparseBit(bitmap, block-image.groupStart(group))
}

func qaFreeFirstAllowed(t testing.TB, data []byte, image *qaSparseImage) uint64 {
	t.Helper()
	protected := qaFreeProtectedRanges(t, data)
	bitmap := qaSparseBitmap(t, data, image, 0)
	start := image.groupStart(0)
	for bit := uint64(0); bit < image.groupBlocks(0); bit++ {
		block := start + bit
		if block <= image.FirstDataBlock || qaSparseBit(bitmap, bit) {
			continue
		}
		if _, ok := qaFreeIsProtected(protected, block); ok {
			continue
		}
		return block
	}
	t.Fatal("fixture group 0 has no unprotected free block")
	return 0
}

// --- A: direct metadata matrix ---------------------------------------------

func TestQASparseSuper2FreeRejectsProtectedMetadata(t *testing.T) {
	type target struct {
		kind  string
		group int
	}
	specs := []struct {
		name    string
		targets []target
	}{
		{"sparse-super2", []target{
			{"primary-gdt", 0}, {"block-bitmap", 0}, {"inode-bitmap", 0},
			{"inode-table-first", 0}, {"inode-table-last", 0},
			{"backup-super", 1}, {"backup-gdt", 1}, {"block-bitmap", 1},
			{"inode-bitmap", 1}, {"inode-table-first", 1}, {"inode-table-last", 1},
			{"inode-table-last", 7}, {"backup-super", 7}, {"backup-gdt", 7}, {"block-bitmap", 7},
		}},
		{"sparse-super2-gdt", []target{
			{"primary-gdt", 0}, {"backup-super", 1}, {"backup-gdt", 1},
			{"block-bitmap", 1}, {"inode-bitmap", 1}, {"inode-table-first", 1},
			{"inode-table-last", 1}, {"inode-table-last", 7}, {"backup-super", 7}, {"backup-gdt", 7},
		}},
		{"uninit-control", []target{
			{"primary-gdt", 0}, {"primary-reserved-first", 0}, {"primary-reserved-last", 0},
			{"backup-super", 1}, {"backup-gdt", 1}, {"backup-reserved-first", 1},
			{"backup-reserved-last", 1}, {"backup-super", 3}, {"backup-super", 7},
			{"block-bitmap", 0}, {"inode-bitmap", 0}, {"inode-table-last", 7},
		}},
		{"uninit-nonflex", []target{
			{"primary-gdt", 0}, {"primary-reserved-first", 0}, {"primary-reserved-last", 0},
			{"backup-super", 1}, {"backup-gdt", 1}, {"backup-reserved-first", 1},
			{"backup-reserved-last", 1}, {"block-bitmap", 1}, {"inode-bitmap", 1},
			{"inode-table-first", 1}, {"inode-table-last", 1}, {"block-bitmap", 0},
		}},
		{"uninit-wide", []target{
			{"primary-gdt", 0}, {"primary-reserved-last", 0},
			{"backup-super", 1}, {"backup-gdt", 1}, {"backup-reserved-last", 1},
			{"inode-table-last", 1},
		}},
		{"sparse2-both", []target{
			{"primary-gdt", 0}, {"primary-reserved-first", 0}, {"primary-reserved-last", 0},
			{"backup-super", 1}, {"backup-gdt", 1}, {"backup-reserved-first", 1},
			{"backup-reserved-last", 1}, {"backup-super", 5}, {"backup-reserved-last", 5},
			{"block-bitmap", 1}, {"inode-table-last", 5},
		}},
		{"sparse2-both-gdt", []target{
			{"primary-gdt", 0}, {"primary-reserved-last", 0},
			{"backup-super", 1}, {"backup-gdt", 1}, {"backup-reserved-last", 1},
			{"backup-reserved-last", 5}, {"inode-table-last", 5},
		}},
		{"nonsparse", []target{
			{"primary-gdt", 0}, {"backup-super", 1}, {"backup-gdt", 1},
			{"backup-super", 2}, {"backup-super", 3},
			{"block-bitmap", 0}, {"inode-table-last", 3},
		}},
		{"nonsparse-gdt", []target{
			{"primary-gdt", 0}, {"backup-super", 1}, {"backup-gdt", 1},
			{"backup-super", 2}, {"backup-super", 3}, {"inode-table-last", 3},
		}},
		{"sparse2-flex", []target{
			{"primary-gdt", 0}, {"backup-super", 1}, {"backup-gdt", 1},
			{"backup-super", 7}, {"backup-gdt", 7}, {"block-bitmap", 1},
			{"inode-table-first", 7}, {"inode-table-last", 7},
		}},
		{"sparse2-orphan", []target{
			{"primary-gdt", 0}, {"backup-super", 1}, {"backup-gdt", 1},
			{"backup-super", 3}, {"backup-gdt", 3}, {"block-bitmap", 0},
			{"inode-table-last", 1},
		}},
		{"sparse2-two-diff", []target{
			{"primary-gdt", 0}, {"backup-super", 1}, {"backup-gdt", 1},
			{"backup-super", 10}, {"backup-gdt", 10}, {"inode-table-last", 10},
			{"block-bitmap", 0},
		}},
		{"sparse2-two-diff-gdt", []target{
			{"primary-gdt", 0}, {"backup-super", 10}, {"backup-gdt", 10},
			{"inode-table-last", 10},
		}},
		{"sparse2-one", []target{
			{"primary-gdt", 0}, {"backup-super", 1}, {"backup-gdt", 1}, {"block-bitmap", 0},
		}},
		{"sparse2-one-gdt", []target{
			{"primary-gdt", 0}, {"backup-super", 1}, {"backup-gdt", 1},
		}},
		{"sparse2-zero", []target{
			{"primary-gdt", 0}, {"block-bitmap", 0}, {"inode-bitmap", 0}, {"inode-table-last", 0},
		}},
		{"sparse2-zero-gdt", []target{{"primary-gdt", 0}, {"block-bitmap", 0}}},
		{"uninit-seed", []target{
			{"primary-gdt", 0}, {"backup-super", 1}, {"backup-gdt", 1}, {"block-bitmap", 0},
		}},
		{"uninit-orphan", []target{
			{"primary-gdt", 0}, {"backup-super", 1}, {"backup-reserved-last", 1}, {"block-bitmap", 0},
		}},
	}
	for _, spec := range specs {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			original := fixture(t, spec.name).data
			image := qaSparseLoad(t, original)
			ranges := qaFreeProtectedRanges(t, original)
			fs, device := qaFreeFresh(t, spec.name)
			for _, target := range spec.targets {
				name := fmt.Sprintf("%s/g%d", target.kind, target.group)
				t.Run(name, func(t *testing.T) {
					block := qaFreeTargetBlock(t, original, image, target.kind, target.group)
					hit, ok := qaFreeIsProtected(ranges, block)
					if !ok {
						t.Fatalf("oracle says block %d (%s) is not protected", block, target.kind)
					}
					if block >= image.BlocksCount || block <= image.FirstDataBlock {
						t.Fatalf("target block %d outside writable data range", block)
					}
					qaFreeExpectRefused(t, fs, device, block, 1, qaFreeProtectedReason, true)
					t.Logf("%s block=%d oracle=%s/g%d", target.kind, block, hit.kind, hit.group)
				})
			}
			// Everything refused above must leave a valid, cleanly closable
			// volume whose formatting, checksums and backup copies still hold.
			qaFreeFinish(t, fs, device, spec.name)
		})
	}
	// Explicit flex placement assertion: group 7's inode table is physically
	// inside backup group 1, outside its reserved super/GDT span.
	t.Run("flex-foreign-table-location", func(t *testing.T) {
		data := fixture(t, "sparse2-flex").data
		image := qaSparseLoad(t, data)
		first := image.Group[7].InodeTable
		itable := uint64(image.InodesPerGroup) * uint64(image.InodeSize) / image.BlockSize
		start, spanEnd, ok := qaSparseSpan(image, 1)
		if !ok {
			t.Fatal("group 1 span does not fit")
		}
		if first < spanEnd || first+itable > image.groupStart(1)+image.groupBlocks(1) {
			t.Fatalf("group 7 inode table [%d,%d) is not inside backup group 1 after span end %d", first, first+itable, spanEnd)
		}
		if first < start {
			t.Fatalf("group 7 inode table starts before group 1 (%d)", start)
		}
	})
}

// --- B: cross-group runs and precedence ------------------------------------

func TestQASparseSuper2FreeCrossGroupPrecedence(t *testing.T) {
	t.Run("protected-first", func(t *testing.T) {
		fs, device := qaFreeFresh(t, "sparse-super2")
		qaFreeExpectRefused(t, fs, device, 4096, 1, qaFreeProtectedReason, true)
		qaFreeExpectRefused(t, fs, device, 4097, 5000, qaFreeProtectedReason, true)
		qaFreeFinish(t, fs, device, "sparse-super2")
	})
	t.Run("protected-last-after-allocated-prefix", func(t *testing.T) {
		fs, device := qaFreeFresh(t, "sparse-super2")
		prefix, run, err := qaSparseAlloc(t, fs, 4094, 2)
		if err != nil || prefix != 4094 || run != 2 {
			t.Fatalf("allocate prefix = (%d,%d,%v), want (4094,2,nil)", prefix, run, err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		qaFreeExpectRefused(t, fs, device, 4094, 3, qaFreeProtectedReason, true)
		image := qaSparseLoad(t, device.data)
		for _, block := range []uint64{4094, 4095} {
			if !qaFreeAllocated(t, device.data, image, block) {
				t.Fatalf("prefix block %d was cleared by refused run", block)
			}
		}
		if qaFreeAllocated(t, device.data, image, 4098) {
			t.Fatal("unrelated block 4098 changed in refused run")
		}
		// The allocated prefix is still legitimate data and remains freeable.
		if err := fs.mutate(func() error {
			if _, err := fs.reserve(creditsFreeBlock, 0); err != nil {
				return err
			}
			return fs.freeBlocks(4094, 2)
		}); err != nil {
			t.Fatalf("free legitimate prefix: %v", err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		image = qaSparseLoad(t, device.data)
		for _, block := range []uint64{4094, 4095} {
			if qaFreeAllocated(t, device.data, image, block) {
				t.Fatalf("legitimate prefix block %d stayed allocated", block)
			}
		}
		qaFreeFinish(t, fs, device, "sparse-super2")
	})
	t.Run("protected-middle-with-free-suffix", func(t *testing.T) {
		fs, device := qaFreeFresh(t, "sparse-super2")
		if _, _, err := qaSparseAlloc(t, fs, 4094, 2); err != nil {
			t.Fatal(err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		image := qaSparseLoad(t, device.data)
		if qaFreeAllocated(t, device.data, image, 4098) {
			t.Fatal("test precondition: block 4098 should be free")
		}
		qaFreeExpectRefused(t, fs, device, 4094, 5, qaFreeProtectedReason, true)
		image = qaSparseLoad(t, device.data)
		for _, block := range []uint64{4094, 4095, 4096, 4097} {
			if !qaFreeAllocated(t, device.data, image, block) {
				t.Fatalf("block %d was cleared by refused run with free suffix", block)
			}
		}
		if qaFreeAllocated(t, device.data, image, 4098) {
			t.Fatal("free suffix block 4098 was allocated by refused run")
		}
		// The prefix is raw allocator data without an inode owner; release it
		// before verifyVolume, then confirm it is genuinely free again.
		if err := fs.mutate(func() error {
			if _, err := fs.reserve(creditsFreeBlock, 0); err != nil {
				return err
			}
			return fs.freeBlocks(4094, 2)
		}); err != nil {
			t.Fatalf("free legitimate prefix after refusal: %v", err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		image = qaSparseLoad(t, device.data)
		for _, block := range []uint64{4094, 4095} {
			if qaFreeAllocated(t, device.data, image, block) {
				t.Fatalf("legitimate prefix block %d stayed allocated", block)
			}
		}
		qaFreeFinish(t, fs, device, "sparse-super2")
	})
	t.Run("free-prefix-protected-later", func(t *testing.T) {
		fs, device := qaFreeFresh(t, "sparse-super2")
		image := qaSparseLoad(t, device.data)
		if qaFreeAllocated(t, device.data, image, 4094) || qaFreeAllocated(t, device.data, image, 4095) {
			t.Fatal("test precondition: blocks 4094/4095 should be free")
		}
		qaFreeExpectRefused(t, fs, device, 4094, 5, qaFreeProtectedReason, true)
		qaFreeFinish(t, fs, device, "sparse-super2")
	})
	t.Run("multi-group-crossing", func(t *testing.T) {
		fs, device := qaFreeFresh(t, "sparse-super2")
		qaFreeExpectRefused(t, fs, device, 4094, 2054, qaFreeProtectedReason, true)
		qaFreeExpectRefused(t, fs, device, 2048, 4097, qaFreeProtectedReason, true)
		qaFreeFinish(t, fs, device, "sparse-super2")
	})
	t.Run("both-bits-crossing-reserved-gdt", func(t *testing.T) {
		for _, name := range []string{"sparse2-both", "sparse2-both-gdt"} {
			t.Run(name, func(t *testing.T) {
				data := fixture(t, name).data
				image := qaSparseLoad(t, data)
				// Find a genuine free data block before the group-1 span so the
				// prefix is valid and the refusal must not stage/clear it.
				prefix := uint64(0)
				bitmap := qaSparseBitmap(t, data, image, 0)
				protective := qaFreeProtectedRanges(t, data)
				for block := uint64(2040); block < 2048; block++ {
					if !qaSparseBit(bitmap, block) {
						if _, protected := qaFreeIsProtected(protective, block); !protected {
							prefix = block
							break
						}
					}
				}
				if prefix == 0 {
					t.Fatal("fixture has no free prefix block before group 1")
				}
				fs, device := qaFreeFresh(t, name)
				block, run, err := qaSparseAlloc(t, fs, prefix, 1)
				if err != nil || block != prefix || run != 1 {
					t.Fatalf("prefix alloc = (%d,%d,%v), want (%d,1,nil)", block, run, err, prefix)
				}
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				count := (2048 + 5 + 1) - prefix // allocated prefix + span [2048,2053) + one free block
				qaFreeExpectRefused(t, fs, device, prefix, count, qaFreeProtectedReason, true)
				image = qaSparseLoad(t, device.data)
				if !qaFreeAllocated(t, device.data, image, prefix) {
					t.Fatalf("prefix block %d was cleared by refused both-bits run", prefix)
				}
				if qaFreeAllocated(t, device.data, image, 2053) {
					t.Fatal("free block after both-bits span was allocated by refused run")
				}
				// Release the raw allocated prefix before verifyVolume and
				// confirm the legitimate free actually cleared its bit.
				if err := fs.mutate(func() error {
					if _, err := fs.reserve(creditsFreeBlock, 0); err != nil {
						return err
					}
					return fs.freeBlocks(prefix, 1)
				}); err != nil {
					t.Fatalf("free legitimate prefix block %d after refusal: %v", prefix, err)
				}
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				image = qaSparseLoad(t, device.data)
				if qaFreeAllocated(t, device.data, image, prefix) {
					t.Fatalf("legitimate prefix block %d stayed allocated", prefix)
				}
				qaFreeFinish(t, fs, device, name)
			})
		}
	})
	t.Run("nonsparse-crossing", func(t *testing.T) {
		fs, device := qaFreeFresh(t, "nonsparse")
		qaFreeExpectRefused(t, fs, device, 2047, 2051, qaFreeProtectedReason, true)
		qaFreeFinish(t, fs, device, "nonsparse")
	})
}

// --- C: invalid arguments and existing error precedence ---------------------

func TestQASparseSuper2FreeInvalidArgumentsAndPrecedence(t *testing.T) {
	fs, device := qaFreeFresh(t, "sparse-super2")
	image := qaSparseLoad(t, fixture(t, "sparse-super2").data)
	cases := []struct {
		name   string
		start  uint64
		count  uint64
		reason string
	}{
		{"start-zero", 0, 1, "freeing a reserved block"},
		{"zero-count-data", 4098, 0, "freeing a reserved block"},
		{"zero-count-protected", 4096, 0, "freeing a reserved block"},
		{"start-at-blocks", image.BlocksCount, 1, "freeing blocks beyond the volume"},
		{"start-after-blocks", image.BlocksCount + 1, 1, "freeing blocks beyond the volume"},
		{"run-past-end", image.BlocksCount - 1, 2, "freeing blocks beyond the volume"},
		{"overflow-small-start", 2, ^uint64(0), "freeing blocks beyond the volume"},
		{"overflow-max-start", ^uint64(0), 1, "freeing blocks beyond the volume"},
		{"zero-start-protected", 0, 4097, "freeing a reserved block"},
		{"overflow-protected-start", image.BlocksCount - 4096, 4097, "freeing blocks beyond the volume"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			qaFreeExpectRefused(t, fs, device, tc.start, tc.count, tc.reason, true)
		})
	}
	t.Run("uninitialized-group", func(t *testing.T) {
		// Group 4 is a real BLOCK_UNINIT group in sparse-super2; its first
		// block is free in the uninitialized bitmap. Existing per-chunk error
		// stays distinct and leaves durable state untouched.
		qaFreeExpectRefused(t, fs, device, image.groupStart(4), 1, "freeing a block in an uninitialized group", false)
	})
	t.Run("already-free", func(t *testing.T) {
		block := uint64(1000)
		if qaFreeAllocated(t, device.data, image, block) {
			t.Fatalf("test precondition: block %d should be free", block)
		}
		qaFreeExpectRefused(t, fs, device, block, 1, "freeing a free block", false)
	})
	qaFreeFinish(t, fs, device, "sparse-super2")
}

// --- D: legitimate free/reuse, multi-group and end of volume ----------------

func TestQASparseSuper2FreeLegitimateReuse(t *testing.T) {
	for _, name := range qaSparseFixtureNames {
		name := name
		t.Run(name, func(t *testing.T) {
			original := fixture(t, name).data
			pre := qaSparseLoad(t, original)
			block := qaFreeFirstAllowed(t, original, pre)
			group := int((block - pre.FirstDataBlock) / pre.BlocksPerGroup)
			fs, device := qaFreeFresh(t, name)
			baseline := qaSparseLoad(t, device.data)
			preSBFree, preSBInodes := qaSparsePrimaryFreeCounts(t, device.data)
			if preSBFree == 0 || baseline.InodesCount == 0 {
				t.Fatal("fixture has invalid baseline counters")
			}
			preDescFree := baseline.Group[group].FreeBlocks
			got, run, err := qaSparseAlloc(t, fs, block, 1)
			if err != nil || got != block || run != 1 {
				t.Fatalf("first data allocation = (%d,%d,%v), want (%d,1,nil)", got, run, err, block)
			}
			if err := fs.mutate(func() error {
				data, err := fs.stageData(got, false)
				if err != nil {
					return err
				}
				copy(data, []byte("qa-free-data-payload"))
				return nil
			}); err != nil {
				t.Fatalf("stage data: %v", err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if !bytes.HasPrefix(device.data[block*qaSparseBlockSize:(block+1)*qaSparseBlockSize], []byte("qa-free-data-payload")) {
				t.Fatal("data payload was not written to the allocated block")
			}
			image := qaSparseLoad(t, device.data)
			if !qaFreeAllocated(t, device.data, image, block) {
				t.Fatal("allocated block bit is clear after Sync")
			}
			if image.Group[group].FreeBlocks != preDescFree-1 {
				t.Fatalf("group %d free blocks %d, want %d", group, image.Group[group].FreeBlocks, preDescFree-1)
			}
			gotFree, gotInodes := qaSparsePrimaryFreeCounts(t, device.data)
			if gotFree != preSBFree-1 || gotInodes != preSBInodes {
				t.Fatalf("superblock counts after allocate = %d/%d, want %d/%d", gotFree, gotInodes, preSBFree-1, preSBInodes)
			}
			if err := fs.mutate(func() error {
				if _, err := fs.reserve(creditsFreeBlock, 0); err != nil {
					return err
				}
				return fs.freeBlocks(block, 1)
			}); err != nil {
				t.Fatalf("legitimate freeBlocks(%d,1): %v", block, err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			image = qaSparseLoad(t, device.data)
			if qaFreeAllocated(t, device.data, image, block) {
				t.Fatalf("freed block %d bit stayed set", block)
			}
			if image.Group[group].FreeBlocks != preDescFree {
				t.Fatalf("group %d free blocks %d after free, want %d", group, image.Group[group].FreeBlocks, preDescFree)
			}
			gotFree, gotInodes = qaSparsePrimaryFreeCounts(t, device.data)
			if gotFree != preSBFree || gotInodes != preSBInodes {
				t.Fatalf("superblock counts after free = %d/%d, want %d/%d", gotFree, gotInodes, preSBFree, preSBInodes)
			}
			qaSparseChecksums(t, device.data)
			qaSparseBackupsUnchanged(t, original, device.data)
			again, againRun, err := qaSparseAlloc(t, fs, block, 1)
			if err != nil || again != block || againRun != 1 {
				t.Fatalf("reuse after free = (%d,%d,%v), want (%d,1,nil)", again, againRun, err, block)
			}
			if err := fs.mutate(func() error { return fs.freeBlocks(again, 1) }); err != nil {
				t.Fatalf("free reused block: %v", err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			qaFreeFinish(t, fs, device, name)
		})
	}
}

func TestQASparseSuper2FreeMultiGroupAndEndOfVolume(t *testing.T) {
	t.Run("legitimate-cross-group-run", func(t *testing.T) {
		for _, name := range []string{"sparse2-zero", "sparse2-zero-gdt"} {
			t.Run(name, func(t *testing.T) {
				fs, device := qaFreeFresh(t, name)
				baseline := qaSparseLoad(t, device.data)
				preFree, preInodes := qaSparsePrimaryFreeCounts(t, device.data)
				for _, pair := range []struct {
					goal uint64
					want uint64
				}{{2047, 2047}, {2048, 2048}} {
					block, run, err := qaSparseAlloc(t, fs, pair.goal, 1)
					if err != nil || run != 1 || block != pair.want {
						t.Fatalf("allocate %d = (%d,%d,%v), want (%d,1,nil)", pair.goal, block, run, err, pair.want)
					}
				}
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				image := qaSparseLoad(t, device.data)
				for _, block := range []uint64{2047, 2048} {
					if !qaFreeAllocated(t, device.data, image, block) {
						t.Fatalf("cross-group block %d not allocated", block)
					}
				}
				if err := fs.mutate(func() error {
					if _, err := fs.reserve(creditsFreeRun, 0); err != nil {
						return err
					}
					return fs.freeBlocks(2047, 2)
				}); err != nil {
					t.Fatalf("free legitimate cross-group run: %v", err)
				}
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				image = qaSparseLoad(t, device.data)
				for _, block := range []uint64{2047, 2048} {
					if qaFreeAllocated(t, device.data, image, block) {
						t.Fatalf("cross-group block %d stayed allocated after free", block)
					}
				}
				gotFree, gotInodes := qaSparsePrimaryFreeCounts(t, device.data)
				if gotFree != preFree || gotInodes != preInodes {
					t.Fatalf("counts after cross-group free = %d/%d, want %d/%d", gotFree, gotInodes, preFree, preInodes)
				}
				if image.Group[0].FreeBlocks != baseline.Group[0].FreeBlocks {
					t.Fatalf("group 0 free blocks %d, want %d", image.Group[0].FreeBlocks, baseline.Group[0].FreeBlocks)
				}
				if image.Group[1].FreeBlocks != baseline.Group[1].FreeBlocks {
					t.Fatalf("group 1 free blocks %d, want %d", image.Group[1].FreeBlocks, baseline.Group[1].FreeBlocks)
				}
				qaSparseChecksums(t, device.data)
				qaSparseBackupsUnchanged(t, fixture(t, name).data, device.data)
				qaFreeFinish(t, fs, device, name)
			})
		}
	})
	t.Run("end-of-volume-data-block", func(t *testing.T) {
		for _, name := range []string{"sparse-super2", "sparse2-one"} {
			t.Run(name, func(t *testing.T) {
				fs, device := qaFreeFresh(t, name)
				baseline := qaSparseLoad(t, device.data)
				last := baseline.BlocksCount - 1
				preFree, preInodes := qaSparsePrimaryFreeCounts(t, device.data)
				block, run, err := qaSparseAlloc(t, fs, last, 1)
				if err != nil || block != last || run != 1 {
					t.Fatalf("allocate last block = (%d,%d,%v), want (%d,1,nil)", block, run, err, last)
				}
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				if err := fs.mutate(func() error {
					if _, err := fs.reserve(creditsFreeBlock, 0); err != nil {
						return err
					}
					return fs.freeBlocks(last, 1)
				}); err != nil {
					t.Fatalf("free last block %d: %v", last, err)
				}
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				image := qaSparseLoad(t, device.data)
				if qaFreeAllocated(t, device.data, image, last) {
					t.Fatalf("last block %d stayed allocated", last)
				}
				gotFree, gotInodes := qaSparsePrimaryFreeCounts(t, device.data)
				if gotFree != preFree || gotInodes != preInodes {
					t.Fatalf("counts after last-block free = %d/%d, want %d/%d", gotFree, gotInodes, preFree, preInodes)
				}
				qaSparseChecksums(t, device.data)
				qaFreeFinish(t, fs, device, name)
			})
		}
	})
}

// --- D: rollback, credits and pending preservation -------------------------

func qaFreeAllocateCommitted(t *testing.T, name string, goal uint64) (*FS, *scratchDevice, uint64, uint64) {
	t.Helper()
	original := fixture(t, name).data
	image := qaSparseLoad(t, original)
	if goal == 0 {
		goal = qaFreeFirstAllowed(t, original, image)
	}
	fs, device := qaFreeFresh(t, name)
	block, run, err := qaSparseAlloc(t, fs, goal, 1)
	if err != nil || run != 1 || block != goal {
		t.Fatalf("%s: allocate committed block at %d = (%d,%d,%v)", name, goal, block, run, err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	return fs, device, block, run
}

func TestQASparseSuper2FreeRollbackCreditsAndPending(t *testing.T) {
	t.Run("abort-after-successful-free", func(t *testing.T) {
		fs, device, block, run := qaFreeAllocateCommitted(t, "sparse-super2", 0)
		before := qaFreeCapture(fs, device)
		image := qaSparseLoad(t, device.data)
		injected := errors.New("qa injected failure after free")
		err := fs.mutate(func() error {
			if err := fs.freeBlocks(block, run); err != nil {
				return err
			}
			return injected
		})
		if !errors.Is(err, injected) {
			t.Fatalf("mutate = %v, want injected sentinel", err)
		}
		if !qaFreeAllocated(t, device.data, image, block) {
			t.Fatal("aborted free cleared the block bit")
		}
		qaFreeUnchanged(t, fs, device, before)
		// Retry the freed operation with a proper credit reservation.
		if err := fs.mutate(func() error {
			if _, err := fs.reserve(creditsFreeBlock, 0); err != nil {
				return err
			}
			return fs.freeBlocks(block, run)
		}); err != nil {
			t.Fatalf("retry free after abort: %v", err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		image = qaSparseLoad(t, device.data)
		if qaFreeAllocated(t, device.data, image, block) {
			t.Fatal("retry free left block allocated")
		}
		qaFreeFinish(t, fs, device, "sparse-super2")
	})
	t.Run("insufficient-credits-single-group", func(t *testing.T) {
		fs, device, block, run := qaFreeAllocateCommitted(t, "sparse-super2", 0)
		before := qaFreeCapture(fs, device)
		image := qaSparseLoad(t, device.data)
		sentinel := errors.New("qa credit abort sentinel")
		var callErr error
		err := fs.mutate(func() error {
			if _, err := fs.reserve(1, 0); err != nil {
				return err
			}
			callErr = fs.freeBlocks(block, run)
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("mutate sentinel = %v", err)
		}
		if KindOf(callErr) != KindInternal || !strings.Contains(callErr.Error(), "credit") {
			t.Fatalf("credit-limited free = %v, want KindInternal credits error", callErr)
		}
		if !qaFreeAllocated(t, device.data, image, block) {
			t.Fatal("credit-aborted free cleared block bit")
		}
		qaFreeUnchanged(t, fs, device, before)
		if err := fs.mutate(func() error {
			if _, err := fs.reserve(creditsFreeBlock, 0); err != nil {
				return err
			}
			return fs.freeBlocks(block, run)
		}); err != nil {
			t.Fatalf("retry with full credits: %v", err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		image = qaSparseLoad(t, device.data)
		if qaFreeAllocated(t, device.data, image, block) {
			t.Fatal("credit retry left block allocated")
		}
		qaFreeFinish(t, fs, device, "sparse-super2")
	})
	t.Run("insufficient-credits-cross-group", func(t *testing.T) {
		fs, device := qaFreeFresh(t, "sparse2-zero")
		preFree, preInodes := qaSparsePrimaryFreeCounts(t, device.data)
		for _, want := range []uint64{2047, 2048} {
			block, run, err := qaSparseAlloc(t, fs, want, 1)
			if err != nil || block != want || run != 1 {
				t.Fatalf("allocate %d = (%d,%d,%v)", want, block, run, err)
			}
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		before := qaFreeCapture(fs, device)
		image := qaSparseLoad(t, device.data)
		sentinel := errors.New("qa cross credit abort sentinel")
		var callErr error
		err := fs.mutate(func() error {
			if _, err := fs.reserve(creditsFreeBlock, 0); err != nil {
				return err
			}
			callErr = fs.freeBlocks(2047, 2)
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("mutate sentinel = %v", err)
		}
		if KindOf(callErr) != KindInternal || !strings.Contains(callErr.Error(), "credit") {
			t.Fatalf("cross-group credit-limited free = %v, want KindInternal credits error", callErr)
		}
		image = qaSparseLoad(t, device.data)
		for _, block := range []uint64{2047, 2048} {
			if !qaFreeAllocated(t, device.data, image, block) {
				t.Fatalf("credit-aborted cross-group free cleared block %d", block)
			}
		}
		qaFreeUnchanged(t, fs, device, before)
		if err := fs.mutate(func() error {
			if _, err := fs.reserve(creditsFreeRun, 0); err != nil {
				return err
			}
			return fs.freeBlocks(2047, 2)
		}); err != nil {
			t.Fatalf("cross-group retry with full credits: %v", err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		gotFree, gotInodes := qaSparsePrimaryFreeCounts(t, device.data)
		if gotFree != preFree || gotInodes != preInodes {
			t.Fatalf("cross-group retry counts = %d/%d, want %d/%d", gotFree, gotInodes, preFree, preInodes)
		}
		qaSparseChecksums(t, device.data)
		qaFreeFinish(t, fs, device, "sparse2-zero")
	})
	t.Run("pending-preserved-across-refusal", func(t *testing.T) {
		fs, device := qaFreeFresh(t, "sparse-super2")
		if _, err := fs.Create(root(t, fs), []byte("qa-pending-file"), ModeRegular|0o644, 0, 0); err != nil {
			t.Fatal(err)
		}
		if !fs.Pending() {
			t.Fatal("test precondition: Create did not leave a pending transaction")
		}
		before := qaFreeCapture(fs, device)
		if before.pending.present == false {
			t.Fatal("test precondition: pending snapshot missing")
		}
		qaFreeExpectRefused(t, fs, device, 4096, 1, qaFreeProtectedReason, true)
		if !fs.Pending() {
			t.Fatal("refused free dropped the pending transaction")
		}
		if err := fs.Sync(); err != nil {
			t.Fatalf("Sync pending after refusal: %v", err)
		}
		if _, _, err := fs.Lookup(root(t, fs), []byte("qa-pending-file")); err != nil {
			t.Fatalf("pending file lost after refusal: %v", err)
		}
		qaFreeFinish(t, fs, device, "sparse-super2")
	})
	t.Run("pending-free-survives-later-failure", func(t *testing.T) {
		fs, device, block, run := qaFreeAllocateCommitted(t, "sparse-super2", 0)
		if err := fs.mutate(func() error {
			if err := fs.freeBlocks(block, run); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("free into pending: %v", err)
		}
		if !fs.Pending() {
			t.Fatal("successful free did not leave a pending transaction")
		}
		before := qaFreeCapture(fs, device)
		injected := errors.New("qa later failure")
		if err := fs.mutate(func() error { return injected }); !errors.Is(err, injected) {
			t.Fatalf("later failed mutate = %v, want injected sentinel", err)
		}
		qaFreeUnchanged(t, fs, device, before)
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		image := qaSparseLoad(t, device.data)
		if qaFreeAllocated(t, device.data, image, block) {
			t.Fatalf("pending free of block %d was lost after later failure", block)
		}
		qaFreeFinish(t, fs, device, "sparse-super2")
	})
}

// --- E: end-to-end crafted inode extent caller path -------------------------

func qaFreeCraftedMetadataExtent(t *testing.T, fixtureName string, protectedBlock uint64, fileName string) (*scratchDevice, uint32) {
	t.Helper()
	original := fixture(t, fixtureName).data
	image := qaSparseLoad(t, original)
	if qaSparseHasMetadataCsum(image) || !qaSparseHasGDTCsum(image) {
		t.Fatalf("%s is not the GDT_CSUM-only profile used for the raw inode craft", fixtureName)
	}
	device := &scratchDevice{data: qaSparseCopy(original)}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("initial writable mount: %v", err)
	}
	file, err := fs.Create(root(t, fs), []byte(fileName), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte{'M'}, int(qaSparseBlockSize))
	if n, err := fs.WriteFile(file, 0, payload); err != nil || n != len(payload) {
		t.Fatalf("crafted file WriteFile = %d, %v", n, err)
	}
	number := file.Number
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	data := qaSparseCopy(device.data)
	image = qaSparseLoad(t, data)
	if protectedBlock >= image.BlocksCount {
		t.Fatalf("protected block %d outside volume", protectedBlock)
	}
	group := int((number - 1) / image.InodesPerGroup)
	index := uint64(number-1) % uint64(image.InodesPerGroup)
	inodeSize := uint64(image.InodeSize)
	table := image.Group[group].InodeTable
	offset := int(table*image.BlockSize + index*inodeSize)
	if offset < 0 || offset+int(inodeSize) > len(data) {
		t.Fatalf("crafted inode %d outside image", number)
	}
	inode := data[offset : offset+int(inodeSize)]
	if qaSparseU16(inode, 0)&0xF000 != 0x8000 {
		t.Fatalf("crafted inode %d is not a regular file (mode %#o)", number, qaSparseU16(inode, 0))
	}
	if qaSparseU32(inode, 0x20)&0x80000 == 0 {
		t.Fatalf("crafted inode %d lacks the extents flag", number)
	}
	if qaSparseU16(inode, 0x28) != 0xF30A || qaSparseU16(inode, 0x28+6) != 0 {
		t.Fatalf("crafted inode %d extent root is not a depth-0 tree", number)
	}
	if qaSparseU16(inode, 0x28+2) == 0 {
		t.Fatalf("crafted inode %d has no extent entries", number)
	}
	entry := inode[0x34 : 0x34+12]
	qaSparsePutU16(entry, 4, 1) // length one block
	qaSparsePutU16(entry, 6, uint16(protectedBlock>>32))
	qaSparsePutU32(entry, 8, uint32(protectedBlock))
	return &scratchDevice{data: data}, number
}

func TestQASparseSuper2CraftedMetadataExtentTruncateUnlinkRefused(t *testing.T) {
	const fixtureName = "sparse-super2-gdt"
	const fileName = "qa-free-extent"
	for _, action := range []string{"truncate", "unlink"} {
		action := action
		t.Run(action, func(t *testing.T) {
			// 4096 is the backup superblock of group 1 in this fixture; it is
			// allocated in the bitmap and independent oracle says protected.
			original := fixture(t, fixtureName).data
			ranges := qaFreeProtectedRanges(t, original)
			if _, ok := qaFreeIsProtected(ranges, 4096); !ok {
				t.Fatal("oracle says backup superblock 4096 is not protected")
			}
			device, number := qaFreeCraftedMetadataExtent(t, fixtureName, 4096, fileName)
			fs, err := mountScratch(device, testClock())
			if err != nil {
				t.Fatalf("mount crafted extent image: %v", err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			before := qaFreeCapture(fs, device)
			file := resolve(t, fs, "/"+fileName)
			if file.Number != number {
				t.Fatalf("resolved crafted inode %d, want %d", file.Number, number)
			}
			var callErr error
			switch action {
			case "truncate":
				callErr = fs.Truncate(file, 0)
			case "unlink":
				callErr = fs.Unlink(root(t, fs), []byte(fileName))
			}
			if KindOf(callErr) != KindCorrupt || !strings.Contains(callErr.Error(), qaFreeProtectedReason) {
				t.Fatalf("crafted %s error = %v, want KindCorrupt containing %q", action, callErr, qaFreeProtectedReason)
			}
			if fs.txn != nil {
				t.Fatalf("crafted %s left a running transaction", action)
			}
			qaFreeUnchanged(t, fs, device, before)
			// Refusal must leave the inode and its metadata-shaped extent
			// untouched; the volume remains usable for ordinary operations.
			extra, err := fs.Create(root(t, fs), []byte("qa-after-extent-refusal"), ModeRegular|0o644, 0, 0)
			if err != nil {
				t.Fatalf("ordinary create after crafted %s refusal: %v", action, err)
			}
			if _, err := fs.WriteFile(extra, 0, []byte("still usable\n")); err != nil {
				t.Fatal(err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			qaSparseChecksums(t, device.data)
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
			qaSparseChecksums(t, device.data)
			qaSparseBackupsUnchanged(t, original, device.data)
			// Do not call verifyVolume here: the deliberately crafted inode
			// still names metadata by design, so the ownership oracle is
			// expected to reject that synthetic input.
		})
	}
}
