package ext4

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

func qaOrphanExpectedContent(size int) []byte {
	out := make([]byte, size)
	for index := range out {
		out[index] = byte((index*37 + 11) % 251)
	}
	return out
}

func TestQAOrphanPinUnpinLifecycle(t *testing.T) {
	fs, device := scratch(t, "orphan-clean")
	initialFree := fs.Info().FreeBlocks
	initialInodes := fs.Info().FreeInodes

	payload := qaOrphanExpectedContent(64 << 10)
	held, err := fs.Create(root(t, fs), []byte("held"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := fs.WriteFile(held, 0, payload); err != nil || count != len(payload) {
		t.Fatalf("write held: %d, %v", count, err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	beforeUnlink := fs.Info().FreeBlocks
	if err := fs.Pin(held); err != nil {
		t.Fatal(err)
	}
	if err := fs.Pin(held); err != nil {
		t.Fatalf("second pin: %v", err)
	}
	if err := fs.Unlink(root(t, fs), []byte("held")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if got := fs.Info().FreeBlocks; got != beforeUnlink {
		t.Fatalf("open-unlinked file freed blocks before last close: %d -> %d", beforeUnlink, got)
	}
	if _, _, err := fs.Lookup(root(t, fs), []byte("held")); KindOf(err) != KindNotFound {
		t.Fatalf("unlinked name lookup: %v", err)
	}
	current, err := fs.HeldInode(held.Number)
	if err != nil {
		t.Fatalf("HeldInode after unlink: %v", err)
	}
	if current.Links != 0 || current.Size != uint64(len(payload)) || current.Generation != held.Generation {
		t.Fatalf("held inode after unlink: links=%d size=%d generation=%d", current.Links, current.Size, current.Generation)
	}
	probe := []byte("still-live-after-unlink")
	if count, err := fs.WriteFile(current, 0, probe); err != nil || count != len(probe) {
		t.Fatalf("write held after unlink: %d, %v", count, err)
	}
	expected := append([]byte(nil), payload...)
	copy(expected, probe)
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, len(expected))
	if count, err := fs.ReadFile(current, 0, buffer); err != nil || count != len(buffer) || !bytes.Equal(buffer, expected) {
		t.Fatalf("read held after unlink: count=%d err=%v equal=%v", count, err, bytes.Equal(buffer, expected))
	}
	state := qaOrphanStateAt(t, device.data)
	if _, ok := qaOrphanSlotFor(state.slots, held.Number); !ok {
		t.Fatalf("open-unlinked inode %d absent from orphan file", held.Number)
	}
	heldBlocks := qaRawFileBlocks(t, device.data, held.Number)
	if len(heldBlocks) == 0 {
		t.Fatal("held file has no allocated blocks")
	}

	otherData := qaOrphanExpectedContent(32 << 10)
	other, err := fs.Create(root(t, fs), []byte("other"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := fs.WriteFile(other, 0, otherData); err != nil || count != len(otherData) {
		t.Fatalf("write other: %d, %v", count, err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	otherBlocks := qaRawPathBlocks(t, device.data, "/other")
	if len(otherBlocks) == 0 {
		t.Fatal("new file has no allocated blocks")
	}
	used := map[uint64]bool{}
	for _, block := range heldBlocks {
		used[block] = true
	}
	for _, block := range otherBlocks {
		if used[block] {
			t.Fatalf("new file reused held block %d before last close", block)
		}
	}
	if got := qaRawReadPath(t, device.data, "/other"); !bytes.Equal(got, otherData) {
		t.Fatal("new file content differs while held file is pinned")
	}

	beforeFirstUnpin := fs.Info().FreeBlocks
	if err := fs.Unpin(held); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.HeldInode(held.Number); err != nil {
		t.Fatalf("first Unpin released a multiply-pinned inode: %v", err)
	}
	state = qaOrphanStateAt(t, device.data)
	if _, ok := qaOrphanSlotFor(state.slots, held.Number); !ok {
		t.Fatal("first Unpin removed the orphan slot")
	}
	if got := fs.Info().FreeBlocks; got != beforeFirstUnpin {
		t.Fatalf("first Unpin freed blocks: %d -> %d", beforeFirstUnpin, got)
	}
	if err := fs.Unpin(held); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.HeldInode(held.Number); err == nil {
		t.Fatal("last Unpin left the unlinked inode reachable")
	}
	afterClose := fs.Info().FreeBlocks
	if delta, want := afterClose-beforeFirstUnpin, uint64(len(heldBlocks)); delta != want {
		t.Fatalf("last close freed %d blocks, want %d", delta, want)
	}
	state = qaOrphanStateAt(t, device.data)
	if _, ok := qaOrphanSlotFor(state.slots, held.Number); ok {
		t.Fatal("last close left orphan slot for freed inode")
	}
	if got := qaRawReadPath(t, device.data, "/other"); !bytes.Equal(got, otherData) {
		t.Fatal("other file changed after held inode reclamation")
	}
	if err := fs.Unlink(root(t, fs), []byte("other")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if got := fs.Info().FreeBlocks; got != initialFree {
		t.Fatalf("free blocks after all unlinked = %d, want %d", got, initialFree)
	}
	if got := fs.Info().FreeInodes; got != initialInodes {
		t.Fatalf("free inodes after all unlinked = %d, want %d", got, initialInodes)
	}
	reused, err := fs.Create(root(t, fs), []byte("reused"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := fs.WriteFile(reused, 0, otherData); err != nil || count != len(otherData) {
		t.Fatalf("write reused: %d, %v", count, err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if stale, err := fs.Inode(held.Number); err == nil && stale.Generation == held.Generation {
		t.Fatal("reused inode kept the freed handle's generation")
	}
	if reused.Number == held.Number && reused.Generation == held.Generation {
		t.Fatal("reused inode kept the freed inode's generation")
	}
	if got := qaRawReadPath(t, device.data, "/reused"); !bytes.Equal(got, otherData) {
		t.Fatal("reused file content differs")
	}
	if err := fs.Unlink(root(t, fs), []byte("reused")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	compat, incompat, ro, sbstate, last, inode := qaOrphanFeatureBits(device.data)
	if compat&qaOrphanCompatFile == 0 || inode == 0 || ro&qaOrphanROPresent != 0 ||
		incompat&0x4 != 0 || sbstate&0x1 == 0 || last != 0 {
		t.Fatalf("final superblock: compat=%#x incompat=%#x ro=%#x state=%#x last=%d", compat, incompat, ro, sbstate, last)
	}
	if state := qaOrphanStateAt(t, device.data); len(state.slots) != 0 {
		t.Fatalf("final orphan file has %d occupied slots", len(state.slots))
	}
	checkVolume(t, device)
}

func qaFragmentFile(t *testing.T, fs *FS, name string, count int) (*Inode, []byte) {
	t.Helper()
	file, err := fs.Create(root(t, fs), []byte(name), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	size := (count-1)*8192 + 4096
	expected := make([]byte, size)
	for extent := 0; extent < count; extent++ {
		chunk := bytes.Repeat([]byte{byte('A' + extent%26)}, 4096)
		copy(chunk, fmt.Sprintf("extent-%03d", extent))
		offset := extent * 8192
		if count, err := fs.WriteFile(file, uint64(offset), chunk); err != nil || count != len(chunk) {
			t.Fatalf("write extent %d: %d, %v", extent, count, err)
		}
		copy(expected[offset:], chunk)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	current, err := fs.Inode(file.Number)
	if err != nil {
		t.Fatal(err)
	}
	if current.Size != uint64(len(expected)) {
		t.Fatalf("fragmented file size %d, want %d", current.Size, len(expected))
	}
	return current, expected
}

func TestQAOrphanTruncateRecovery(t *testing.T) {
	device := newCrashDevice(fixture(t, "orphan-clean").data)
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatal(err)
	}
	// More than 512 single-block freed runs force at least one mid-shrink
	// commit under the batched-transaction limits; the truncate itself is
	// still allowed to be atomic when it fits one transaction.
	file, expected := qaFragmentFile(t, fs, "victim.bin", 1024)
	initialNumber, initialGeneration, initialSize := file.Number, file.Generation, file.Size
	initialAlloc := file.Blocks512 / 8
	const target = 64 * 8192
	start := len(device.events)
	if err := fs.Truncate(file, target); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	end := len(device.events)
	if end <= start {
		t.Fatal("truncate emitted no events")
	}
	classes := device.classify()
	pointSet := map[int]bool{start: true, end: true}
	boundaries := []int{start, end}
	for point := start; point < end; point++ {
		switch classes[point] {
		case classFlush, classCommit, classSuper:
			boundaries = append(boundaries, point, point+1)
		}
	}
	// Sample boundaries across the whole truncate rather than taking every
	// home write of a 400-extent file. First/last commits are always present,
	// so both the sized orphan entry and late cleanup transactions are cut.
	for index, point := range boundaries {
		if index < 12 || index >= len(boundaries)-12 || index%max(1, len(boundaries)/24) == 0 {
			if point >= start && point <= end {
				pointSet[point] = true
			}
		}
	}
	random := rand.New(rand.NewSource(17))
	sample := 40
	if end-start+1 < sample {
		sample = end - start + 1
	}
	for len(pointSet) < sample && end-start > 1 {
		pointSet[start+random.Intn(end-start+1)] = true
	}
	points := make([]int, 0, len(pointSet))
	for point := range pointSet {
		if point >= start && point <= end {
			points = append(points, point)
		}
	}
	// Sort without importing another package for a tiny deterministic count.
	for i := 1; i < len(points); i++ {
		for j := i; j > 0 && points[j] < points[j-1]; j-- {
			points[j], points[j-1] = points[j-1], points[j]
		}
	}
	sawOld, sawNew, sawOrphanCleanup := false, false, false
	for _, point := range points {
		image := device.imageAt(point, rand.New(rand.NewSource(int64(1000+point))))
		recoveredDev := &scratchDevice{data: image}
		recovered, err := mountScratch(recoveredDev, testClock())
		if err != nil {
			t.Fatalf("cut %d/%d: recovery: %v", point, end, err)
		}
		if recovered.Status().Recovery.Orphans != 0 {
			sawOrphanCleanup = true
		}
		linked := resolve(t, recovered, "/victim.bin")
		if linked.Number != initialNumber || linked.Generation != initialGeneration || linked.Links != 1 {
			t.Fatalf("cut %d: linked inode identity changed: number=%d generation=%d links=%d", point, linked.Number, linked.Generation, linked.Links)
		}
		switch linked.Size {
		case initialSize:
			sawOld = true
		case target:
			sawNew = true
		default:
			t.Fatalf("cut %d: interrupted truncate recovered size %d, want old %d or target %d", point, linked.Size, initialSize, target)
		}
		buffer := make([]byte, linked.Size)
		if count, err := recovered.ReadFile(linked, 0, buffer); err != nil || uint64(count) != linked.Size {
			t.Fatalf("cut %d: read linked file: %d/%d, %v", point, count, linked.Size, err)
		}
		if !bytes.Equal(buffer, expected[:linked.Size]) {
			t.Fatalf("cut %d: linked file payload differs at size %d", point, linked.Size)
		}
		if linked.Size == target {
			wantAlloc := linked.Blocks512 / 8
			if wantAlloc == 0 || wantAlloc >= initialAlloc {
				t.Fatalf("cut %d: target-size file kept %d blocks (initial %d)", point, wantAlloc, initialAlloc)
			}
		}
		if err := recovered.Unmount(); err != nil {
			t.Fatalf("cut %d: unmount after recovery: %v", point, err)
		}
		checkVolume(t, recoveredDev)
	}
	if !sawOld || !sawNew {
		t.Fatalf("cuts did not exercise both sides of truncate: old=%v new=%v", sawOld, sawNew)
	}
	if !sawOrphanCleanup {
		t.Fatal("no cut required recovery to finish the truncate orphan")
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}

	t.Run("truncate-to-zero", func(t *testing.T) {
		fs, device := scratch(t, "orphan-clean")
		file, _ := qaFragmentFile(t, fs, "zeroed.bin", 6)
		afterAlloc := fs.Info().FreeBlocks
		startBlocks := file.Blocks512 / 8
		if err := fs.Truncate(file, 0); err != nil {
			t.Fatal(err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		linked := resolve(t, fs, "/zeroed.bin")
		if linked.Size != 0 || linked.Blocks512 != 0 || linked.Links != 1 {
			t.Fatalf("truncate to zero: size=%d blocks=%d links=%d", linked.Size, linked.Blocks512, linked.Links)
		}
		if got, want := fs.Info().FreeBlocks, afterAlloc+startBlocks; got != want {
			t.Fatalf("truncate to zero free blocks %d, want %d after freeing %d", got, want, startBlocks)
		}
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
		if state := qaOrphanStateAt(t, device.data); len(state.slots) != 0 {
			t.Fatalf("truncate to zero left %d orphan slots", len(state.slots))
		}
		checkVolume(t, device)
	})
}

func TestQAOrphanExhaustionFallback(t *testing.T) {
	fs, device := scratch(t, "orphan-small")
	work, err := fs.Mkdir(root(t, fs), []byte("work"), 0o755, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	const capacity = 1022
	pinned := make([]*Inode, 0, capacity)
	for index := 0; index < capacity; index++ {
		name := []byte(fmt.Sprintf("f%04d", index))
		file, err := fs.Create(work, name, ModeRegular|0o644, 0, 0)
		if err != nil {
			t.Fatalf("create %d: %v", index, err)
		}
		if _, err := fs.WriteFile(file, 0, []byte("x")); err != nil {
			t.Fatalf("write %d: %v", index, err)
		}
		if err := fs.Pin(file); err != nil {
			t.Fatalf("pin %d: %v", index, err)
		}
		if err := fs.Unlink(work, name); err != nil {
			t.Fatalf("unlink %d: %v", index, err)
		}
		pinned = append(pinned, file)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	state := qaOrphanStateAt(t, device.data)
	if len(state.blocks) != 1 || len(state.slots) != capacity {
		t.Fatalf("full orphan file state: %s", qaOrphanSlotSummary(state))
	}
	for index, slot := range state.slots {
		if slot.block != index/1022 || slot.index != index%1022 {
			t.Fatalf("slot %d filled non-deterministically at block=%d index=%d", index, slot.block, slot.index)
		}
	}
	_, incompat, ro, sbstate, last, inode := qaOrphanFeatureBits(device.data)
	if ro&qaOrphanROPresent == 0 || inode == 0 || incompat&0x4 == 0 || sbstate&0x1 != 0 || last != 0 {
		t.Fatalf("full orphan file mount state: incompat=%#x ro=%#x state=%#x last=%d", incompat, ro, sbstate, last)
	}

	overflow, err := fs.Create(work, []byte("overflow"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.WriteFile(overflow, 0, []byte("overflow")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Pin(overflow); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unlink(work, []byte("overflow")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, last, _ = qaOrphanFeatureBits(device.data)
	if last != overflow.Number {
		t.Fatalf("full orphan file fallback head=%d, want overflow inode %d", last, overflow.Number)
	}
	state = qaOrphanStateAt(t, device.data)
	if len(state.slots) != capacity {
		t.Fatalf("overflow changed orphan-slot count to %d", len(state.slots))
	}
	if _, ok := qaOrphanSlotFor(state.slots, overflow.Number); ok {
		t.Fatal("overflow inode was placed in a full orphan file")
	}
	mode, links, blocks, _ := qaRawInodeFacts(t, device.data, overflow.Number)
	if mode&0xF000 != 0x8000 || links != 0 || blocks == 0 {
		t.Fatalf("overflow inode facts: mode=%#o links=%d blocks=%d", mode, links, blocks)
	}

	freeInode := func(number uint32) {
		t.Helper()
		for _, file := range pinned {
			if file.Number == number {
				if err := fs.Unpin(file); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
		t.Fatalf("no pinned inode %d", number)
	}
	slotA, slotB := state.slots[5], state.slots[700]
	freeInode(slotA.inode)
	freeInode(slotB.inode)
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	state = qaOrphanStateAt(t, device.data)
	if len(state.slots) != capacity-2 {
		t.Fatalf("after releasing two pins slots=%d, want %d", len(state.slots), capacity-2)
	}
	reuse, err := fs.Create(work, []byte("reuse"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.WriteFile(reuse, 0, []byte("reuse")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Pin(reuse); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unlink(work, []byte("reuse")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	state = qaOrphanStateAt(t, device.data)
	if len(state.slots) != capacity-1 {
		t.Fatalf("after reuse slots=%d, want %d", len(state.slots), capacity-1)
	}
	gotSlot, ok := qaOrphanSlotFor(state.slots, reuse.Number)
	if !ok {
		t.Fatal("reused inode has no orphan slot")
	}
	if gotSlot.block != slotA.block || gotSlot.index != slotA.index {
		t.Fatalf("reuse chose block=%d index=%d, want lowest free slot block=%d index=%d", gotSlot.block, gotSlot.index, slotA.block, slotA.index)
	}
	_, _, _, _, last, _ = qaOrphanFeatureBits(device.data)
	if last != overflow.Number {
		t.Fatalf("slot reuse changed classic fallback head to %d, want %d", last, overflow.Number)
	}

	if err := fs.Unmount(); err != nil {
		t.Fatalf("unmount full/fallback orphan state: %v", err)
	}
	compat, incompat, ro, sbstate, last, inode := qaOrphanFeatureBits(device.data)
	if compat&qaOrphanCompatFile == 0 || inode == 0 || ro&qaOrphanROPresent != 0 ||
		incompat&0x4 != 0 || sbstate&0x1 == 0 || last != 0 {
		t.Fatalf("cleanup superblock: compat=%#x incompat=%#x ro=%#x state=%#x last=%d", compat, incompat, ro, sbstate, last)
	}
	state = qaOrphanStateAt(t, device.data)
	if len(state.blocks) != 1 || len(state.slots) != 0 {
		t.Fatalf("cleanup left orphan state: %s", qaOrphanSlotSummary(state))
	}
	checkVolume(t, device)
}

// TestQAOrphanFullStorageRecovery crashes with every orphan-file slot and
// the classic fallback both occupied. The next mount must finish both
// structures before it accepts requests, then leave a clean reusable volume.
func TestQAOrphanFullStorageRecovery(t *testing.T) {
	fs, device := scratch(t, "orphan-small")
	work, err := fs.Mkdir(root(t, fs), []byte("work"), 0o755, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	baselineBlocks := fs.Info().FreeBlocks
	baselineInodes := fs.Info().FreeInodes
	const capacity = 1022
	pinned := make([]*Inode, 0, capacity)
	for index := 0; index < capacity; index++ {
		name := []byte(fmt.Sprintf("f%04d", index))
		file, err := fs.Create(work, name, ModeRegular|0o644, 0, 0)
		if err != nil {
			t.Fatalf("create %d: %v", index, err)
		}
		if _, err := fs.WriteFile(file, 0, []byte("x")); err != nil {
			t.Fatalf("write %d: %v", index, err)
		}
		if err := fs.Pin(file); err != nil {
			t.Fatalf("pin %d: %v", index, err)
		}
		if err := fs.Unlink(work, name); err != nil {
			t.Fatalf("unlink %d: %v", index, err)
		}
		pinned = append(pinned, file)
	}
	overflow, err := fs.Create(work, []byte("overflow"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.WriteFile(overflow, 0, []byte("overflow")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Pin(overflow); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unlink(work, []byte("overflow")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	state := qaOrphanStateAt(t, device.data)
	if len(state.slots) != capacity {
		t.Fatalf("full-storage crash setup has %d slots, want %d", len(state.slots), capacity)
	}
	_, _, _, _, last, _ := qaOrphanFeatureBits(device.data)
	if last != overflow.Number {
		t.Fatalf("full-storage crash classic head=%d, want overflow inode %d", last, overflow.Number)
	}

	roDev := &scratchDevice{data: append([]byte(nil), device.data...)}
	_, err = Mount(roDev, Options{})
	wantKind(t, err, KindNeedsRecovery)
	qaMustNoWrites(t, roDev, "full orphan storage read-only refusal")

	crashed := &scratchDevice{data: append([]byte(nil), device.data...)}
	recovered, err := Mount(crashed, Options{Writable: true, Clock: testClock()})
	if err != nil {
		t.Fatalf("full orphan storage recovery: %v", err)
	}
	if replay := recovered.Recovery(); replay.Orphans != capacity+1 {
		t.Fatalf("full orphan storage recovery finished %d orphans, want %d", replay.Orphans, capacity+1)
	}
	if got := recovered.Info().FreeBlocks; got != baselineBlocks {
		t.Fatalf("full orphan storage recovery left free blocks %d, want %d", got, baselineBlocks)
	}
	if got := recovered.Info().FreeInodes; got != baselineInodes {
		t.Fatalf("full orphan storage recovery left free inodes %d, want %d", got, baselineInodes)
	}
	if _, err := recovered.HeldInode(pinned[0].Number); err == nil {
		t.Fatal("full orphan storage recovery left an unlinked pinned inode alive")
	}
	if err := recovered.Unmount(); err != nil {
		t.Fatalf("unmount after full orphan storage recovery: %v", err)
	}
	compat, incompat, ro, sbstate, last, inode := qaOrphanFeatureBits(crashed.data)
	if compat&qaOrphanCompatFile == 0 || inode == 0 || ro&qaOrphanROPresent != 0 ||
		incompat&0x4 != 0 || sbstate&0x1 == 0 || last != 0 {
		t.Fatalf("full orphan storage clean state: compat=%#x incompat=%#x ro=%#x state=%#x last=%d",
			compat, incompat, ro, sbstate, last)
	}
	if state := qaOrphanStateAt(t, crashed.data); len(state.slots) != 0 {
		t.Fatalf("full orphan storage recovery left %d occupied slots", len(state.slots))
	}
	for path, want := range map[string]string{
		"/keep.txt":        "linked sentinel\n",
		"/linux-clean.txt": "clean from linux\n",
	} {
		if got := string(qaRawReadPath(t, crashed.data, path)); got != want {
			t.Fatalf("full orphan storage recovery changed %s: %q", path, got)
		}
	}
	checkVolume(t, crashed)
	roAfter := &scratchDevice{data: append([]byte(nil), crashed.data...)}
	reread, err := Mount(roAfter, Options{})
	if err != nil {
		t.Fatalf("read-only mount after full orphan storage recovery: %v", err)
	}
	if err := reread.Unmount(); err != nil {
		t.Fatal(err)
	}
	qaMustNoWrites(t, roAfter, "read-only mount after full orphan storage recovery")
	again := &scratchDevice{data: append([]byte(nil), crashed.data...)}
	repeated, err := Mount(again, Options{Writable: true, Clock: testClock()})
	if err != nil {
		t.Fatalf("repeated full orphan storage recovery: %v", err)
	}
	if replay := repeated.Recovery(); replay.Orphans != 0 || replay.Transactions != 0 {
		t.Fatalf("repeated full orphan storage recovery repeated work: %+v", replay)
	}
	if err := repeated.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, again)
}
