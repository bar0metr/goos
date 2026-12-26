package ext4

import (
	"fmt"
	"strings"
	"testing"
)

func TestQAUninitFirstBlockAllocationIntoBlockUninitGroup(t *testing.T) {
	fs, device := scratch(t, "uninit-32")
	before := qaUninitLoad(t, device.data)
	group := qaUninitFindGroup(t, before.Groups, func(g qaUninitGroup) bool {
		return g.Flags&groupBlockUninit != 0 && g.FreeBlocks > 0
	})
	desc := before.Groups[group]
	start := fs.groupStart(uint32(group))
	var allocated uint64
	if err := fs.mutate(func() error {
		block, run, err := fs.allocBlocks(start, 1)
		if err != nil {
			return err
		}
		if run != 1 {
			return fmt.Errorf("allocBlocks run=%d, want 1", run)
		}
		allocated = block
		return nil
	}); err != nil {
		t.Fatalf("first block allocation in lazy group %d: %v", group, err)
	}
	if allocated < start || allocated >= start+fs.groupBlocks(uint32(group)) {
		t.Fatalf("allocated block %d outside target group [%d,...)", allocated, start)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	after := qaUninitLoad(t, device.data).Groups[group]
	if after.Flags&groupBlockUninit != 0 {
		t.Fatalf("group %d still BLOCK_UNINIT after allocation: %s", group, after.summary())
	}
	if after.Flags&groupInodeUninit != desc.Flags&groupInodeUninit {
		t.Fatalf("block-only allocation changed INODE_UNINIT: before=%s after=%s", desc.summary(), after.summary())
	}
	if after.FreeBlocks != desc.FreeBlocks-1 {
		t.Fatalf("free blocks %d -> %d, want -1", desc.FreeBlocks, after.FreeBlocks)
	}
	if err := qaUninitDescriptorValid(t, device.data); err != nil {
		t.Fatal(err)
	}
	// Padding stays set and the initialized bitmap is self-consistent.
	image := qaUninitLoad(t, device.data)
	bitmap := qaUninitBitmapBits(t, device.data, image, after.BlockBitmap)
	for bit := fs.groupBlocks(uint32(group)); bit < uint64(fs.blockSize)*8; bit++ {
		if !testBit(bitmap, bit) {
			t.Fatalf("group %d block bitmap padding bit %d clear after init", group, bit)
		}
	}
	if !testBit(bitmap, allocated-start) {
		t.Fatalf("allocated block %d bit clear in new bitmap", allocated)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
}

func TestQAUninitFirstInodeAndBothFlags(t *testing.T) {
	fs, device := scratch(t, "uninit-32")
	before := qaUninitLoad(t, device.data)
	totalFree := uint32(0)
	for _, group := range before.Groups {
		totalFree += group.FreeInodes
	}
	_ = totalFree
	var chosen *Inode
	var group int
	var desc qaUninitGroup
	for attempt := 0; attempt < len(before.Groups); attempt++ {
		name := fmt.Sprintf("qa-inode-lazy-%d", attempt)
		dir, err := fs.Mkdir(root(t, fs), []byte(name), 0o755, 0, 0)
		if err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
		g := int((dir.Number - 1) / before.SB.InodesPerGroup)
		if before.Groups[g].Flags&groupInodeUninit != 0 {
			chosen, group, desc = dir, g, before.Groups[g]
			break
		}
	}
	if chosen == nil {
		t.Fatal("no directory allocation entered an INODE_UNINIT group")
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	after := qaUninitLoad(t, device.data).Groups[group]
	if after.Flags&groupInodeUninit != 0 {
		t.Fatalf("group %d still INODE_UNINIT after inode allocation: %s", group, after.summary())
	}
	if desc.Flags&groupBlockUninit != 0 && after.Flags&groupBlockUninit != 0 {
		t.Fatalf("group %d still BLOCK_UNINIT after a directory grew there: %s", group, after.summary())
	}
	if after.FreeInodes != desc.FreeInodes-1 {
		t.Fatalf("free inodes %d -> %d, want -1", desc.FreeInodes, after.FreeInodes)
	}
	if after.UsedDirs != desc.UsedDirs+1 {
		t.Fatalf("used dirs %d -> %d, want +1", desc.UsedDirs, after.UsedDirs)
	}
	index := uint32((chosen.Number - 1) % before.SB.InodesPerGroup)
	if want := before.SB.InodesPerGroup - index - 1; after.ItableUnused != want {
		t.Fatalf("itable_unused=%d, want %d (index %d)", after.ItableUnused, want, index)
	}
	if err := qaUninitDescriptorValid(t, device.data); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
}

func TestQAUninitStaleInodeDoesNotLeak(t *testing.T) {
	data := qaUninitCopy(fixture(t, "uninit-32").data)
	image := qaUninitLoad(t, data)
	patched := map[int]uint32{}
	for group, desc := range image.Groups {
		if desc.Flags&groupInodeUninit == 0 {
			continue
		}
		oldGeneration := uint32(0x11223344 + group)
		patched[group] = oldGeneration
		for index := 0; index < 2; index++ {
			offset := int(desc.InodeTable)*int(image.SB.BlockSize()) + index*int(image.SB.InodeSize)
			slot := data[offset : offset+int(image.SB.InodeSize)]
			for i := range slot {
				slot[i] = 0x5A
			}
			putLE16(slot[0:], ModeRegular|0o640)
			putLE16(slot[2:], 1234)
			putLE16(slot[0x18:], 5678)
			putLE32(slot[4:], 0x12345678)
			putLE16(slot[0x1A:], 1)
			putLE32(slot[0x64:], oldGeneration)
		}
	}
	if len(patched) == 0 {
		t.Fatal("fixture has no INODE_UNINIT group to prefill")
	}
	device := &scratchDevice{data: data}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("mount with prefilled lazy inode tables: %v", err)
	}
	var dir *Inode
	var group int
	var oldGeneration uint32
	for attempt := 0; attempt < len(image.Groups); attempt++ {
		name := fmt.Sprintf("qa-stale-inode-%d", attempt)
		candidate, err := fs.Mkdir(root(t, fs), []byte(name), 0o755, 12, 34)
		if err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
		g := int((candidate.Number - 1) / image.SB.InodesPerGroup)
		if generation, ok := patched[g]; ok {
			dir, group, oldGeneration = candidate, g, generation
			break
		}
	}
	if dir == nil {
		t.Fatal("no allocation entered a prefilled INODE_UNINIT group")
	}
	index := uint32((dir.Number - 1) % image.SB.InodesPerGroup)
	if index != 0 {
		t.Fatalf("first inode in group %d has index %d, want 0", group, index)
	}
	if dir.Generation != oldGeneration+1 {
		t.Fatalf("generation=%#x, want old generation %#x + 1", dir.Generation, oldGeneration)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	raw := qaRawInodeBytes(t, device.data, dir.Number)
	if le16(raw, 0) != ModeDir|0o755 {
		t.Fatalf("new inode mode %#o, want directory 0755", le16(raw, 0))
	}
	if le16(raw, 2) != 12 || le16(raw, 0x18) != 34 {
		t.Fatalf("new inode uid/gid %d/%d, want 12/34", le16(raw, 2), le16(raw, 0x18))
	}
	if le32(raw, 0x64) != oldGeneration+1 {
		t.Fatalf("raw generation %#x, want %#x", le32(raw, 0x64), oldGeneration+1)
	}
	attrs, err := fs.Xattrs(dir)
	if err != nil {
		t.Fatalf("new inode xattrs: %v", err)
	}
	if len(attrs) != 0 {
		t.Fatalf("new inode inherited %d old xattrs", len(attrs))
	}
	// If the implementation claims the whole inode table is zeroed, the
	// prefilled second slot must actually be zero.
	after := qaUninitLoad(t, device.data)
	if after.Groups[group].Flags&groupItableZeroed != 0 {
		desc := image.Groups[group]
		offset := int(desc.InodeTable)*int(image.SB.BlockSize()) + int(image.SB.InodeSize)
		second := device.data[offset : offset+int(image.SB.InodeSize)]
		if le32(second, 0x64) == oldGeneration {
			t.Fatalf("group %d marks INODE_ZEROED but the second prefilled slot still holds old generation", group)
		}
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
}

func TestQAUninitENOSPCAndRollback(t *testing.T) {
	fs, device := scratch(t, "uninit-32")
	dir, err := fs.Mkdir(root(t, fs), []byte("qa-fill-dir"), 0o755, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	file, err := fs.Create(dir, []byte("filler"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 4<<20)
	offset := uint64(0)
	for {
		n, err := fs.WriteFile(file, offset, chunk)
		offset += uint64(n)
		if err != nil {
			wantKind(t, err, KindNoSpace)
			break
		}
	}
	if _, err := fs.Mkdir(dir, []byte("no-space-dir"), 0o755, 0, 0); err == nil {
		t.Fatal("mkdir succeeded on a full volume")
	} else {
		wantKind(t, err, KindNoSpace)
	}
	if got := fs.Info().AvailableBytes; got != 0 {
		t.Fatalf("available bytes %d after ENOSPC", got)
	}
	if err := fs.Unlink(dir, []byte("filler")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Create(dir, []byte("after-free"), ModeRegular|0o644, 0, 0); err != nil {
		t.Fatalf("create after freeing space: %v", err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
}

func TestQAUninitFailedOperationKeepsPendingBatch(t *testing.T) {
	fs, device := scratch(t, "uninit-32")
	dir, err := fs.Mkdir(root(t, fs), []byte("qa-batch"), 0o755, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Create(dir, []byte("first"), ModeRegular|0o644, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Create(dir, []byte("first"), ModeRegular|0o644, 0, 0); err == nil {
		t.Fatal("duplicate create succeeded")
	} else {
		wantKind(t, err, KindExists)
	}
	if _, err := fs.Create(dir, []byte("last"), ModeRegular|0o644, 0, 0); err != nil {
		t.Fatalf("create after failed operation: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := qaUninitDescriptorValid(t, device.data); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	ro, err := Mount(&scratchDevice{data: qaUninitCopy(device.data)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	dir = resolve(t, ro, "/qa-batch")
	for _, name := range []string{"first", "last"} {
		if _, _, err := ro.Lookup(dir, []byte(name)); err != nil {
			t.Fatalf("pending file %q lost: %v", name, err)
		}
	}
	if err := ro.Unmount(); err != nil {
		t.Fatal(err)
	}
}

func TestQAUninitAbortFirstUseRollsBackStaging(t *testing.T) {
	fs, device := scratch(t, "uninit-32")
	if _, err := fs.Create(root(t, fs), []byte("qa-before-fail"), ModeRegular|0o644, 0, 0); err != nil {
		t.Fatalf("earlier pending create: %v", err)
	}
	if !fs.Pending() {
		t.Fatal("earlier create did not leave a pending transaction")
	}
	freeBlocks, freeInodes := fs.freeCounts()
	// Force a directory allocation into a real lazy group, then fail the
	// operation before commit. The first-use bitmap, flags, counters and
	// descriptor are already staged when the injected error fires.
	injected := fmt.Errorf("qa injected first-use failure")
	var number uint32
	err := fs.mutate(func() error {
		if _, err := fs.reserve(creditsMkdir, 0); err != nil {
			return err
		}
		var err error
		number, err = fs.allocInode(RootInode, true)
		if err != nil {
			return err
		}
		return injected
	})
	if err != injected {
		t.Fatalf("mutate returned %v, want injected sentinel", err)
	}
	if fs.txn != nil {
		t.Fatal("aborted first-use transaction stayed active")
	}
	if !fs.Pending() {
		t.Fatal("abort dropped the earlier pending transaction")
	}
	if gotBlocks, gotInodes := fs.freeCounts(); gotBlocks != freeBlocks || gotInodes != freeInodes {
		t.Fatalf("abort changed free counts: %d/%d -> %d/%d", freeBlocks, freeInodes, gotBlocks, gotInodes)
	}
	group := uint32((number - 1) / fs.sb.InodesPerGroup)
	desc, err := fs.group(group)
	if err != nil {
		t.Fatal(err)
	}
	if desc.Flags&groupBlockUninit == 0 || desc.Flags&groupInodeUninit == 0 {
		t.Fatalf("group %d lost first-use flags after abort: %s", group, descString(desc))
	}
	if allocated, err := fs.inodeAllocated(number); err != nil || allocated {
		t.Fatalf("aborted inode %d allocation: allocated=%v err=%v", number, allocated, err)
	}
	// Sync the surviving earlier operation and remount writable after the
	// failed first-use transaction. The formerly lazy group must still be
	// uninitialized and the next allocation must initialize it cleanly.
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	afterFail := qaUninitLoad(t, device.data)
	if afterFail.Groups[group].Flags&(groupBlockUninit|groupInodeUninit) !=
		desc.Flags&(groupBlockUninit|groupInodeUninit) {
		t.Fatalf("failed first use changed durable group flags: %s", afterFail.Groups[group].summary())
	}
	fs, err = mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("writable remount after aborted first use: %v", err)
	}
	dir, err := fs.Mkdir(root(t, fs), []byte("qa-retry-dir"), 0o755, 0, 0)
	if err != nil {
		t.Fatalf("retry after aborted first use: %v", err)
	}
	if dir.Number == 0 {
		t.Fatal("retry returned inode zero")
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	retryGroup := uint32((dir.Number - 1) / fs.sb.InodesPerGroup)
	if retryGroup != group {
		t.Fatalf("retry allocated inode %d in group %d, want the original lazy group %d", dir.Number, retryGroup, group)
	}
	final := qaUninitLoad(t, device.data)
	finalGroup := final.Groups[group]
	if finalGroup.Flags != 0 {
		t.Fatalf("retry left group %d lazy flags %#x, want both cleared: %s", group, finalGroup.Flags, finalGroup.summary())
	}
	if finalGroup.FreeBlocks != desc.FreeBlocks-1 || finalGroup.FreeInodes != desc.FreeInodes-1 ||
		finalGroup.UsedDirs != desc.UsedDirs+1 || finalGroup.ItableUnused != desc.ItableUnused-1 {
		t.Fatalf("retry group %d is %s, want freeBlocks=%d freeInodes=%d usedDirs=%d itableUnused=%d after the first allocation",
			group, finalGroup.summary(), desc.FreeBlocks-1, desc.FreeInodes-1, desc.UsedDirs+1, desc.ItableUnused-1)
	}
	if err := qaUninitDescriptorValid(t, device.data); err != nil {
		t.Fatalf("descriptor checksums after retry: %v", err)
	}
	checkVolume(t, device)
	ro, err := Mount(&scratchDevice{data: qaUninitCopy(device.data)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ro.Lookup(root(t, ro), []byte("qa-before-fail")); err != nil {
		t.Fatalf("earlier pending file lost: %v", err)
	}
	if _, _, err := ro.Lookup(root(t, ro), []byte("qa-retry-dir")); err != nil {
		t.Fatalf("retry directory missing: %v", err)
	}
	if err := ro.Unmount(); err != nil {
		t.Fatal(err)
	}
}

func descString(desc Group) string {
	return fmt.Sprintf("flags=%#x freeBlocks=%d freeInodes=%d", desc.Flags, desc.FreeBlocks, desc.FreeInodes)
}

func TestQAUninitCreditExhaustionRollsBackFirstUse(t *testing.T) {
	fs, device := scratch(t, "uninit-32")
	if _, err := fs.Create(root(t, fs), []byte("qa-credit-before"), ModeRegular|0o644, 0, 0); err != nil {
		t.Fatalf("earlier pending create: %v", err)
	}
	before := qaUninitLoad(t, device.data)
	group := uint32(qaUninitFindGroup(t, before.Groups, func(g qaUninitGroup) bool {
		return g.Flags&(groupBlockUninit|groupInodeUninit) == groupBlockUninit|groupInodeUninit && g.FreeBlocks > 0 && g.FreeInodes > 0
	}))
	freeBlocks, freeInodes := fs.freeCounts()
	err := fs.mutate(func() error {
		if _, err := fs.reserve(creditsMkdir, 0); err != nil {
			return err
		}
		// Force the first-use bitmap staging to exceed its declared step
		// credit. The production charge path must abort the whole layer.
		fs.txn.stepCost = 0
		_, err := fs.allocInode(RootInode, true)
		return err
	})
	if KindOf(err) != KindInternal || !strings.Contains(err.Error(), "credits") {
		t.Fatalf("credit exhaustion returned %v, want KindInternal credits error", err)
	}
	if fs.txn != nil || !fs.Pending() {
		t.Fatalf("after credit abort: txn=%v pending=%v", fs.txn != nil, fs.Pending())
	}
	if gotBlocks, gotInodes := fs.freeCounts(); gotBlocks != freeBlocks || gotInodes != freeInodes {
		t.Fatalf("credit abort changed free counts: %d/%d -> %d/%d", freeBlocks, freeInodes, gotBlocks, gotInodes)
	}
	for group, original := range before.Groups {
		if original.Flags&(groupBlockUninit|groupInodeUninit) == 0 {
			continue
		}
		desc, err := fs.group(uint32(group))
		if err != nil {
			t.Fatal(err)
		}
		if desc.Flags != original.Flags || desc.FreeBlocks != original.FreeBlocks || desc.FreeInodes != original.FreeInodes {
			t.Fatalf("credit abort changed group %d: %s, was %s", group, descString(desc), original.summary())
		}
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	afterFail := qaUninitLoad(t, device.data)
	for index, original := range before.Groups {
		if afterFail.Groups[index].Flags != original.Flags {
			t.Fatalf("durable group %d flags changed after the aborted credit first use: %#x -> %#x", index, original.Flags, afterFail.Groups[index].Flags)
		}
	}
	fs, err = mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("writable remount after credit abort: %v", err)
	}
	dir, err := fs.Mkdir(root(t, fs), []byte("qa-credit-retry"), 0o755, 0, 0)
	if err != nil {
		t.Fatalf("retry after credit abort: %v", err)
	}
	if dir.Number == 0 {
		t.Fatal("retry returned inode zero")
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	retryGroup := uint32((dir.Number - 1) / fs.sb.InodesPerGroup)
	if retryGroup != group {
		t.Fatalf("credit retry allocated inode %d in group %d, want the original lazy group %d", dir.Number, retryGroup, group)
	}
	final := qaUninitLoad(t, device.data)
	finalGroup := final.Groups[group]
	if finalGroup.Flags != 0 {
		t.Fatalf("credit retry left group %d lazy flags %#x, want both cleared: %s", group, finalGroup.Flags, finalGroup.summary())
	}
	original := before.Groups[group]
	if finalGroup.FreeBlocks != original.FreeBlocks-1 || finalGroup.FreeInodes != original.FreeInodes-1 ||
		finalGroup.UsedDirs != original.UsedDirs+1 || finalGroup.ItableUnused != original.ItableUnused-1 {
		t.Fatalf("credit retry group %d is %s, want freeBlocks=%d freeInodes=%d usedDirs=%d itableUnused=%d after the first allocation",
			group, finalGroup.summary(), original.FreeBlocks-1, original.FreeInodes-1, original.UsedDirs+1, original.ItableUnused-1)
	}
	if err := qaUninitDescriptorValid(t, device.data); err != nil {
		t.Fatalf("descriptor checksums after credit retry: %v", err)
	}
	checkVolume(t, device)
	ro, err := Mount(&scratchDevice{data: qaUninitCopy(device.data)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ro.Lookup(root(t, ro), []byte("qa-credit-before")); err != nil {
		t.Fatalf("earlier pending file lost after credit retry: %v", err)
	}
	if _, _, err := ro.Lookup(root(t, ro), []byte("qa-credit-retry")); err != nil {
		t.Fatalf("credit retry directory missing: %v", err)
	}
	if err := ro.Unmount(); err != nil {
		t.Fatal(err)
	}
}

func TestQAUninitLastPartialGroupAllocationAndReuse(t *testing.T) {
	fs, device := scratch(t, "uninit-32")
	before := qaUninitLoad(t, device.data)
	last := len(before.Groups) - 1
	original := before.Groups[last]
	if original.Flags&groupInodeUninit == 0 {
		t.Fatal("last partial group is not INODE_UNINIT")
	}
	if blocks := fs.groupBlocks(uint32(last)); blocks == 0 || blocks >= uint64(fs.sb.BlocksPerGroup) {
		t.Fatalf("last group is not partial: %d blocks", blocks)
	}
	parent := uint32(last)*fs.sb.InodesPerGroup + 1
	var first uint32
	allocateAndFree := func() (uint32, error) {
		var number uint32
		err := fs.mutate(func() error {
			if _, err := fs.reserve(creditsInodeAlloc, 0); err != nil {
				return err
			}
			var err error
			number, err = fs.allocInode(parent, false)
			if err != nil {
				return err
			}
			inode, err := fs.newInode(number, ModeRegular|0o644, 0, 0)
			if err != nil {
				return err
			}
			return fs.freeInode(inode)
		})
		return number, err
	}
	first, err := allocateAndFree()
	if err != nil {
		t.Fatalf("first allocation in partial last group: %v", err)
	}
	if first <= uint32(last)*fs.sb.InodesPerGroup || first > uint32(last+1)*fs.sb.InodesPerGroup {
		t.Fatalf("allocated inode %d outside last partial group %d", first, last)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	after := qaUninitLoad(t, device.data).Groups[last]
	if after.Flags&groupInodeUninit != 0 {
		t.Fatalf("last partial group still INODE_UNINIT after allocation: %s", after.summary())
	}
	if after.FreeInodes != original.FreeInodes || after.UsedDirs != 0 ||
		after.ItableUnused != fs.sb.InodesPerGroup-1 {
		t.Fatalf("last partial group counts after free: %s", after.summary())
	}
	image := qaUninitLoad(t, device.data)
	bitmap := qaUninitBitmapBits(t, device.data, image, after.InodeBitmap)
	if testBit(bitmap, 0) {
		t.Fatal("freed inode bit stayed set in last partial group")
	}
	for bit := uint64(fs.sb.InodesPerGroup); bit < uint64(fs.blockSize)*8; bit++ {
		if !testBit(bitmap, bit) {
			t.Fatalf("last partial group inode bitmap padding bit %d clear", bit)
		}
	}
	second, err := allocateAndFree()
	if err != nil {
		t.Fatalf("second allocation in partial last group: %v", err)
	}
	if second != first {
		t.Fatalf("reuse returned inode %d after freeing %d in partial last group", second, first)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	if err := qaUninitDescriptorValid(t, device.data); err != nil {
		t.Fatalf("last partial group descriptor checksum: %v", err)
	}
	checkVolume(t, device)
}

func TestQAUninitCombinedGDTAndOrphanFile(t *testing.T) {
	data := fixture(t, "uninit-orphan").data
	image := qaUninitLoad(t, data)
	if image.SB.HasMetadataCsum() || image.SB.Features.Compat&compatOrphanFile == 0 {
		t.Fatal("uninit-orphan fixture is not GDT_CSUM-only + orphan_file")
	}
	device := &scratchDevice{data: qaUninitCopy(data)}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("mount GDT_CSUM + orphan_file: %v", err)
	}
	if fs.log.csum != 0 {
		t.Fatalf("GDT_CSUM + orphan_file selected journal checksum v%d", fs.log.csum)
	}
	file, err := fs.Create(root(t, fs), []byte("qa-orphan-live"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.WriteFile(file, 0, []byte("orphan payload")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Pin(file); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unlink(root(t, fs), []byte("qa-orphan-live")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if fs.orphanFile == nil || len(fs.orphanFile.blocks) == 0 {
		t.Fatal("fixture has no orphan file blocks")
	}
	for _, block := range fs.orphanFile.blocks {
		raw := device.data[int(block)*int(fs.blockSize):]
		if le32(raw, int(fs.blockSize)-8) != orphanBlockMagic {
			t.Fatalf("orphan file block %d lost tail magic", block)
		}
		if got := le32(raw, int(fs.blockSize)-4); got != 0 {
			t.Fatalf("GDT_CSUM orphan file block %d wrote CRC32C field %#x", block, got)
		}
	}
	if err := fs.Unpin(file); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	if err := qaUninitDescriptorValid(t, device.data); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
}
