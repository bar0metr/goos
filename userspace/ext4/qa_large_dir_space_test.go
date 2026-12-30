package ext4

import (
	"bytes"
	"testing"
)

func qaLdUsableBlocks(fs *FS) uint64 {
	info := fs.Info()
	if info.FreeBlocks <= fs.sb.ReservedBlocks {
		return 0
	}
	return info.FreeBlocks - fs.sb.ReservedBlocks
}

// qaLdCredits mirrors FS.credits for tests: FS.credits dereferences
// fs.txn, which is nil between folded operations and after Sync.
func qaLdCredits(fs *FS) (meta, data, freed int) {
	if fs.txn != nil {
		meta += fs.txn.meta
		data += fs.txn.data
		freed += len(fs.txn.freed)
	}
	if fs.pending != nil {
		meta += fs.pending.meta
		data += fs.pending.data
		freed += len(fs.pending.freed)
	}
	return
}

// qaLdFillForNoSpace fills the volume except for an eight-block holes file
// created first. Truncating the holes file one block at a time then frees
// exactly one usable block per step, letting a test sweep the number of
// blocks available to a split.
func qaLdFillForNoSpace(t *testing.T, fs *FS) *Inode {
	t.Helper()
	holes, err := fs.Create(root(t, fs), []byte("qa-holes"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("create holes: %v", err)
	}
	if _, err := fs.WriteFile(holes, 0, bytes.Repeat([]byte{0x5a}, 8*int(fs.blockSize))); err != nil {
		t.Fatalf("fill holes: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("sync holes: %v", err)
	}
	filler, err := fs.Create(root(t, fs), []byte("qa-filler"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("create filler: %v", err)
	}
	chunk := make([]byte, 4<<20)
	offset := uint64(0)
	for pages := 0; ; pages++ {
		if pages > 1000 {
			t.Fatal("fill loop did not reach ENOSPC")
		}
		n, err := fs.WriteFile(ok(fs.Inode(filler.Number)), offset, chunk)
		offset += uint64(n)
		if err != nil {
			wantKind(t, err, KindNoSpace)
			break
		}
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("sync filled volume: %v", err)
	}
	if usable := qaLdUsableBlocks(fs); usable != 0 {
		t.Fatalf("volume still has %d usable blocks after fill", usable)
	}
	return holes
}

func qaLdNoSpaceSweep(t *testing.T, built *qaLdBuiltTree, needed int) {
	t.Helper()
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	holes := qaLdFillForNoSpace(t, fs)
	dirBefore := ok(fs.Inode(dir.Number))
	beforeFreeInodes := fs.Info().FreeInodes
	for available := 0; available < needed; available++ {
		if available > 0 {
			if err := fs.Truncate(ok(fs.Inode(holes.Number)), uint64(8-available)*uint64(fs.blockSize)); err != nil {
				t.Fatalf("free one block (%d available): %v", available, err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatalf("sync freed block: %v", err)
			}
		}
		if usable := qaLdUsableBlocks(fs); usable != uint64(available) {
			t.Fatalf("setup: usable blocks %d, want %d", usable, available)
		}
		rawBefore := append([]byte(nil), device.data...)
		writesBefore := device.writes
		freeInodes := fs.Info().FreeInodes
		_, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
		wantKind(t, err, KindNoSpace)
		if device.writes != writesBefore || !bytes.Equal(device.data, rawBefore) {
			t.Fatalf("available=%d: failed create wrote to the device", available)
		}
		if fs.State() != StateReadyRW {
			t.Fatalf("available=%d: state after ENOSPC: %v", available, fs.State())
		}
		if got := fs.Info().FreeInodes; got != freeInodes {
			t.Fatalf("available=%d: failed create leaked inodes: %d -> %d", available, freeInodes, got)
		}
		now := ok(fs.Inode(dir.Number))
		if now.Size != dirBefore.Size || now.Blocks512 != dirBefore.Blocks512 {
			t.Fatalf("available=%d: failed create grew directory: size %d->%d blocks %d->%d",
				available, dirBefore.Size, now.Size, dirBefore.Blocks512, now.Blocks512)
		}
		if _, _, err := fs.Lookup(dir, []byte(built.newName)); KindOf(err) != KindNotFound {
			t.Fatalf("available=%d: failed name is visible: %v", available, err)
		}
		qaLdLookupAll(t, fs, dir, built.names, nil)
	}
	if err := fs.Truncate(ok(fs.Inode(holes.Number)), uint64(8-needed)*uint64(fs.blockSize)); err != nil {
		t.Fatalf("free final blocks: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("sync final free: %v", err)
	}
	if usable := qaLdUsableBlocks(fs); usable != uint64(needed) {
		t.Fatalf("setup: final usable blocks %d, want %d", usable, needed)
	}
	created, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("retry after freeing %d blocks: %v", needed, err)
	}
	if created.Number == 0 {
		t.Fatal("retry returned zero inode")
	}
	dir = ok(fs.Inode(dir.Number))
	if got := fs.Info().FreeInodes; got != beforeFreeInodes-1 {
		t.Fatalf("retry free inodes %d, want %d", got, beforeFreeInodes-1)
	}
	after := ok(fs.Inode(dir.Number))
	if after.Size != dirBefore.Size+uint64(needed)*uint64(fs.blockSize) {
		t.Fatalf("after retry directory size %d, want %d", after.Size, dirBefore.Size+uint64(needed)*uint64(fs.blockSize))
	}
	if after.Blocks512 != dirBefore.Blocks512+uint64(needed)*uint64(fs.blockSize/512) {
		t.Fatalf("after retry directory blocks %d, want %d", after.Blocks512, dirBefore.Blocks512+uint64(needed)*uint64(fs.blockSize/512))
	}
	want := qaLdReadNames(t, fs, ok(fs.Inode(dir.Number)))
	if len(want) != len(built.names)+1 {
		t.Fatalf("after retry ReadDir %d names, want %d", len(want), len(built.names)+1)
	}
	if want[built.newName] != created.Number {
		t.Fatalf("retry name inode %d, readdir %d", created.Number, want[built.newName])
	}
	qaLdLookupAll(t, fs, ok(fs.Inode(dir.Number)), append(append([]string{}, built.names...), built.newName), want)
	syncCheck(t, fs, device)
	reread := mount(t, device)
	rdir := built.dir(t, reread)
	qaLdLookupAll(t, reread, rdir, append(append([]string{}, built.names...), built.newName), want)
	qaLdAssertNames(t, reread, rdir, want)
}

func TestQALargeDirNoSpaceSweepLeafSplit(t *testing.T) {
	built := qaLdBuilt(t, "split-leaf-d0", "many", false, qaLdLeafSplitPlan())
	qaLdNoSpaceSweep(t, built, 1)
}

func TestQALargeDirNoSpaceSweepNodeSplit(t *testing.T) {
	built := qaLdBuilt(t, "split-node-d1", "many", false, qaLdDepth1NodeSplitPlan(qaLdMetaNodeLimit))
	qaLdNoSpaceSweep(t, built, 2)
}

func TestQALargeDirNoSpaceSweepRootGrowthCascade(t *testing.T) {
	built := qaLdBuilt(t, "grow-depth1-root-full-large", "many", true, qaLdDepth1RootFullPlan(qaLdMetaRootLimit, qaLdMetaNodeLimit))
	qaLdNoSpaceSweep(t, built, 3)
}

func TestQALargeDirNoSpaceSweepDepth2Cascade(t *testing.T) {
	built := qaLdBuilt(t, "cascade-d2", "many", true, qaLdDepth2CascadePlan(qaLdMetaNodeLimit))
	qaLdNoSpaceSweep(t, built, 3)
}

// TestQALargeDirCreditsAndAtomicity checks that a worst-case cascade stays
// in one operation's transaction (no device write before Sync), charges no
// more metadata blocks than the reservation, and succeeds beside pending
// operations without returning an internal credit error.
func TestQALargeDirCreditsAndAtomicity(t *testing.T) {
	if creditsDirInsert < 112 {
		t.Fatalf("creditsDirInsert = %d, want at least the contract's 112", creditsDirInsert)
	}
	for name, credit := range map[string]int{
		"creditsDirInsert": creditsDirInsert,
		"creditsCreate":    creditsCreate,
		"creditsMkdir":     creditsMkdir,
		"creditsSymlink":   creditsSymlink,
		"creditsLink":      creditsLink,
		"creditsRename":    creditsRename,
	} {
		if credit > maxTxnCredits-txnHeadroom {
			t.Errorf("%s = %d exceeds maxTxnCredits-txnHeadroom = %d", name, credit, maxTxnCredits-txnHeadroom)
		}
	}
	if creditsCreate != creditsInodeAlloc+creditsDirInsert {
		t.Errorf("creditsCreate = %d, want creditsInodeAlloc+creditsDirInsert = %d", creditsCreate, creditsInodeAlloc+creditsDirInsert)
	}
	built := qaLdBuilt(t, "cascade-d2-credits", "many", true, qaLdDepth2CascadePlan(qaLdMetaNodeLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	if err := fs.Sync(); err != nil {
		t.Fatalf("sync clean baseline: %v", err)
	}
	if meta, _, _ := qaLdCredits(fs); meta != 0 {
		t.Fatalf("pending metadata after Sync = %d, want 0", meta)
	}
	writesBefore, flushesBefore := device.writes, device.flushes
	created, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("worst-case cascade create: %v", err)
	}
	dir = ok(fs.Inode(dir.Number))
	if device.writes != writesBefore || device.flushes != flushesBefore {
		t.Fatalf("cascade wrote before Sync: writes %d->%d flushes %d->%d",
			writesBefore, device.writes, flushesBefore, device.flushes)
	}
	meta, data, freed := qaLdCredits(fs)
	if meta <= 0 || meta > creditsDirInsert {
		t.Fatalf("cascade staged %d metadata blocks, reservation creditsDirInsert=%d (data=%d freed=%d)", meta, creditsDirInsert, data, freed)
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("sync cascade: %v", err)
	}
	if _, _, err := fs.Lookup(dir, []byte(built.newName)); err != nil {
		t.Fatalf("lookup cascade name: %v", err)
	}
	if created.Number == 0 {
		t.Fatal("zero inode from cascade")
	}
	// Build pending operations beside which another split must succeed.
	pendingDir := ok(fs.Mkdir(root(t, fs), []byte("qa-pending"), 0o755, 0, 0))
	var names []string
	for i := 0; i < 64; i++ {
		name := "p" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('0'+i%10))
		if _, err := fs.Mkdir(ok(fs.Inode(pendingDir.Number)), []byte(name), 0o755, 0, 0); err != nil {
			t.Fatalf("pending mkdir %d: %v", i, err)
		}
		names = append(names, name)
		if meta, _, _ := qaLdCredits(fs); meta >= 32 {
			break
		}
	}
	if meta, _, _ := qaLdCredits(fs); meta < 32 {
		t.Fatalf("did not build a pending batch: metadata=%d", meta)
	}
	second := "qa-cascade-2"
	if _, err := fs.Create(dir, []byte(second), ModeRegular|0o644, 0, 0); err != nil {
		t.Fatalf("split beside pending batch: %v", err)
	}
	dir = ok(fs.Inode(dir.Number))
	if _, _, err := fs.Lookup(dir, []byte(second)); err != nil {
		t.Fatalf("lookup second cascade: %v", err)
	}
	syncCheck(t, fs, device)
	reread := mount(t, device)
	rdir := built.dir(t, reread)
	for _, name := range append(names, second) {
		parent := rdir
		if name != second {
			parent = lookupInode(t, reread, root(t, reread), "qa-pending")
		}
		if _, _, err := reread.Lookup(parent, []byte(name)); err != nil {
			t.Fatalf("remount lookup %q: %v", name, err)
		}
	}
	if _, _, err := reread.Lookup(rdir, []byte(built.newName)); err != nil {
		t.Fatalf("remount lookup first cascade: %v", err)
	}
}

// TestQALargeDirReadFaultRollback injects read failures during split
// operations at each read boundary; every failure must be KindIO and leave
// a consistent volume that a fresh mount can check and continue using.
func TestQALargeDirReadFaultRollback(t *testing.T) {
	built := qaLdBuilt(t, "split-node-d1", "many", false, qaLdDepth1NodeSplitPlan(qaLdMetaNodeLimit))
	for fault := 1; ; fault++ {
		fs, device := built.open(t)
		dir := built.dir(t, fs)
		if err := fs.Sync(); err != nil {
			t.Fatalf("sync before fault %d: %v", fault, err)
		}
		before := append([]byte(nil), device.data...)
		device.failRead = device.reads + fault
		_, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
		device.failRead = 0
		if err == nil {
			dir = ok(fs.Inode(dir.Number))
			if _, _, err := fs.Lookup(dir, []byte(built.newName)); err != nil {
				t.Fatalf("fault %d succeeded but lookup failed: %v", fault, err)
			}
			syncCheck(t, fs, device)
			return
		}
		if KindOf(err) != KindIO {
			t.Fatalf("read fault %d: %v, want KindIO", fault, err)
		}
		// A failed read happens before commit; the device must be
		// unchanged and a fresh mount must still check and contain only
		// the old names.
		if !bytes.Equal(device.data, before) {
			t.Fatalf("read fault %d changed the device image", fault)
		}
		if fault > 500 {
			t.Fatal("split operation never completed across read faults")
		}
		checkVolume(t, device)
		fresh := built.mount(t)
		fdir := built.dir(t, fresh)
		if _, _, err := fresh.Lookup(fdir, []byte(built.newName)); KindOf(err) != KindNotFound {
			t.Fatalf("read fault %d: failed name visible after fresh mount: %v", fault, err)
		}
		qaLdLookupAll(t, fresh, fdir, built.names, nil)
		if err := fresh.Unmount(); err != nil {
			t.Fatalf("fresh unmount after fault %d: %v", fault, err)
		}
	}
}

// TestQALargeDirWriteFaultStopsMutation fails a commit write during a
// deep split: the operation reports KindIO, the mount becomes failed,
// further mutation is refused, and recovery from the preserved device
// yields either the old or the complete new tree.
func TestQALargeDirWriteFaultStopsMutation(t *testing.T) {
	built := qaLdBuilt(t, "split-node-d1", "many", false, qaLdDepth1NodeSplitPlan(qaLdMetaNodeLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	device.failWrite = device.writes + 1
	_, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	if err == nil {
		err = fs.Sync()
	}
	if KindOf(err) != KindIO {
		t.Fatalf("write fault during split: %v, want KindIO", err)
	}
	if fs.State() != StateFailed {
		t.Fatalf("state after commit write fault: %v, want failed", fs.State())
	}
	if _, err := fs.Create(dir, []byte("after-write-fault"), ModeRegular|0o644, 0, 0); KindOf(err) != KindReadOnly {
		t.Fatalf("mutation after failed commit: %v, want KindReadOnly", err)
	}
	// Recovery must produce either old or complete new state.
	recovered, err := mountScratch(&scratchDevice{data: append([]byte(nil), device.data...)}, testClock())
	if err != nil {
		t.Fatalf("recovery mount after write fault: %v", err)
	}
	rdir := built.dir(t, recovered)
	got := qaLdReadNames(t, recovered, rdir)
	if len(got) != len(built.names) && len(got) != len(built.names)+1 {
		t.Fatalf("recovery names=%d, want old %d or new %d", len(got), len(built.names), len(built.names)+1)
	}
	for _, name := range built.names {
		if _, _, err := recovered.Lookup(rdir, []byte(name)); err != nil {
			t.Fatalf("recovery lost old name %q: %v", name, err)
		}
	}
	if _, exists := got[built.newName]; exists {
		if _, _, err := recovered.Lookup(rdir, []byte(built.newName)); err != nil {
			t.Fatalf("recovery new name missing: %v", err)
		}
	}
}
