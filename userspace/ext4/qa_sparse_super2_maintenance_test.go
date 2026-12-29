package ext4

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func qaSparseCheckSums(t *testing.T, data []byte) {
	t.Helper()
	image := qaSparseLoad(t, data)
	sbFree, sbInodes := qaSparsePrimaryFreeCounts(t, data)
	var blocks uint64
	var inodes uint32
	for _, desc := range image.Group {
		blocks += uint64(desc.FreeBlocks)
		inodes += desc.FreeInodes
	}
	if sbFree != blocks || sbInodes != inodes {
		t.Fatalf("primary superblock free counts %d/%d, descriptor sums %d/%d", sbFree, sbInodes, blocks, inodes)
	}
}

func TestQASparseSuper2CrossGroupLifecycle(t *testing.T) {
	for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
		name := name
		t.Run(name, func(t *testing.T) {
			original := fixture(t, name).data
			pre := qaSparseLoad(t, original)
			device := &scratchDevice{data: qaSparseCopy(original)}
			fs, err := mountScratch(device, testClock())
			if err != nil {
				t.Fatal(err)
			}
			baseline := qaSparseManifest("old")
			if got := volumeManifest(t, fs); got != baseline {
				t.Fatalf("fixture baseline changed:\n%s", got)
			}
			// Allocate a data block inside backup group 1's span goal and write
			// recognizable payload immediately after the reserved span. The
			// allocator must skip the span and ordinary data writes must not
			// disturb the backup copies.
			start, end, ok := qaSparseSpan(pre, 1)
			if !ok {
				t.Fatal("backup group 1 span does not fit")
			}
			var guardBlock uint64
			err = fs.mutate(func() error {
				var err error
				guardBlock, _, err = fs.allocBlocks(start+1, 1)
				if err != nil {
					return err
				}
				data, err := fs.stageData(guardBlock, false)
				if err != nil {
					return err
				}
				copy(data, []byte("guard payload\n"))
				return nil
			})
			if err != nil {
				t.Fatalf("allocate/write guard block: %v", err)
			}
			if guardBlock < end || guardBlock >= start+pre.groupBlocks(1) {
				t.Fatalf("guard block %d outside group 1 after span [%d,%d)", guardBlock, start, end)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			guardRaw := device.data[guardBlock*qaSparseBlockSize : (guardBlock+1)*qaSparseBlockSize]
			if !bytes.HasPrefix(guardRaw, []byte("guard payload\n")) {
				t.Fatal("guard payload was not written after the backup span")
			}
			qaSparseBackupsUnchanged(t, original, device.data)
			qaSparseChecksums(t, device.data)
			if err := fs.mutate(func() error { return fs.freeBlocks(guardBlock, 1) }); err != nil {
				t.Fatalf("free guard block: %v", err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			qaSparseBackupsUnchanged(t, original, device.data)

			dir, err := fs.Mkdir(root(t, fs), []byte("qa-maint"), 0o755, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			file, err := fs.Create(dir, []byte("alpha"), ModeRegular|0o644, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			payload := []byte("maintenance payload\n")
			if n, err := fs.WriteFile(file, 0, payload); err != nil || n != len(payload) {
				t.Fatalf("WriteFile = %d, %v", n, err)
			}
			file, err = fs.Inode(file.Number)
			if err != nil {
				t.Fatal(err)
			}
			xname := xattrMustName(t, "user.sparse2-maint")
			if err := fs.XattrSet(file, xname, []byte("xattr-value"), 0); err != nil {
				t.Fatal(err)
			}
			if err := fs.Rename(dir, []byte("alpha"), dir, []byte("beta")); err != nil {
				t.Fatal(err)
			}
			file = resolve(t, fs, "/qa-maint/beta")
			gamma, err := fs.Create(dir, []byte("gamma"), ModeRegular|0o644, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fs.WriteFile(gamma, 0, []byte("to be removed\n")); err != nil {
				t.Fatal(err)
			}
			big, err := fs.Create(root(t, fs), []byte("qa-big"), ModeRegular|0o644, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			bigData := bytes.Repeat([]byte("B"), 1<<20)
			if n, err := fs.WriteFile(big, 0, bigData); err != nil || n != len(bigData) {
				t.Fatalf("big WriteFile = %d, %v", n, err)
			}
			if err := fs.Truncate(gamma, 0); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unlink(dir, []byte("gamma")); err != nil {
				t.Fatal(err)
			}
			if err := fs.Truncate(file, 4); err != nil {
				t.Fatal(err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			file, err = fs.Inode(file.Number)
			if err != nil {
				t.Fatal(err)
			}
			if got := readAll(t, fs, file); string(got) != "main" {
				t.Fatalf("truncated file reads %q, want main", got)
			}
			if got, err := fs.XattrGet(file, xname); err != nil || !bytes.Equal(got, []byte("xattr-value")) {
				t.Fatalf("xattr after rename/truncate = %q, %v", got, err)
			}
			after := volumeManifest(t, fs)
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			if err := verifyVolume(device); err != nil {
				t.Fatalf("verify after clean unmount: %v", err)
			}
			qaSparseStateClean(t, device.data)
			qaSparseCheckSums(t, device.data)
			qaSparseBackupsUnchanged(t, original, device.data)
			if got := qaSparseLoad(t, device.data).BackupGroups; got != [2]uint32{1, 7} {
				t.Fatalf("ordinary writes changed backup slots to %v", got)
			}
			roDevice := &scratchDevice{data: qaSparseCopy(device.data)}
			roFS, err := Mount(roDevice, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if got := volumeManifest(t, roFS); got != after {
				t.Fatalf("clean remount manifest differs:\ngot:\n%swant:\n%s", got, after)
			}
			beta := resolve(t, roFS, "/qa-maint/beta")
			if got := readAll(t, roFS, beta); string(got) != "main" {
				t.Fatalf("remount truncated payload = %q", got)
			}
			if got, err := roFS.XattrGet(beta, xname); err != nil || !bytes.Equal(got, []byte("xattr-value")) {
				t.Fatalf("remount xattr = %q, %v", got, err)
			}
			if _, _, err := roFS.Lookup(root(t, roFS), []byte("qa-big")); err != nil {
				t.Fatalf("big file missing after remount: %v", err)
			}
			if err := roFS.Unmount(); err != nil {
				t.Fatal(err)
			}
			if roDevice.writes != 0 {
				t.Fatalf("clean remount wrote %d times", roDevice.writes)
			}
		})
	}
}

func TestQASparseSuper2ENOSPCAndRollback(t *testing.T) {
	for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
		name := name
		t.Run(name, func(t *testing.T) {
			original := fixture(t, name).data
			fs, device := scratch(t, name)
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
			qaSparseBackupsUnchanged(t, original, device.data)
			if err := fs.Unlink(dir, []byte("filler")); err != nil {
				t.Fatal(err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if _, err := fs.Create(dir, []byte("after-free"), ModeRegular|0o644, 0, 0); err != nil {
				t.Fatalf("create after freeing space: %v", err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
			qaSparseCheckSums(t, device.data)
			qaSparseBackupsUnchanged(t, original, device.data)
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestQASparseSuper2AbortFirstUseRollsBackStaging(t *testing.T) {
	for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
		name := name
		t.Run(name, func(t *testing.T) {
			original := fixture(t, name).data
			fs, device := scratch(t, name)
			if _, err := fs.Create(root(t, fs), []byte("qa-before-fail"), ModeRegular|0o644, 0, 0); err != nil {
				t.Fatalf("earlier pending create: %v", err)
			}
			if !fs.Pending() {
				t.Fatal("earlier create did not leave a pending transaction")
			}
			freeBlocks, freeInodes := fs.freeCounts()
			injected := fmt.Errorf("qa injected sparse_super2 first-use failure")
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
			group := int((number - 1) / fs.sb.InodesPerGroup)
			desc, err := fs.group(uint32(group))
			if err != nil {
				t.Fatal(err)
			}
			if desc.Flags&(groupBlockUninit|groupInodeUninit) != groupBlockUninit|groupInodeUninit {
				t.Fatalf("group %d lost first-use flags after abort: %s", group, descString(desc))
			}
			if allocated, err := fs.inodeAllocated(number); err != nil || allocated {
				t.Fatalf("aborted inode %d allocation: allocated=%v err=%v", number, allocated, err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			afterFail := qaSparseLoad(t, device.data)
			if afterFail.Group[group].Flags&(groupBlockUninit|groupInodeUninit) != desc.Flags&(groupBlockUninit|groupInodeUninit) {
				t.Fatalf("failed first use changed durable group flags: %+v", afterFail.Group[group])
			}
			fs, err = mountScratch(device, testClock())
			if err != nil {
				t.Fatalf("writable remount after aborted first use: %v", err)
			}
			retry, err := fs.Mkdir(root(t, fs), []byte("qa-retry-dir"), 0o755, 0, 0)
			if err != nil {
				t.Fatalf("retry after aborted first use: %v", err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			retryGroup := int((retry.Number - 1) / fs.sb.InodesPerGroup)
			if retryGroup != group {
				t.Fatalf("retry allocated inode %d in group %d, want original lazy group %d", retry.Number, retryGroup, group)
			}
			final := qaSparseLoad(t, device.data)
			finalGroup := final.Group[group]
			if finalGroup.Flags != 0 {
				t.Fatalf("retry left group %d lazy flags %#x, want 0", group, finalGroup.Flags)
			}
			if finalGroup.FreeBlocks != desc.FreeBlocks-1 || finalGroup.FreeInodes != desc.FreeInodes-1 ||
				finalGroup.UsedDirs != desc.UsedDirs+1 || finalGroup.ItableUnused != desc.ItableUnused-1 {
				t.Fatalf("retry group %d counts mismatch: %+v", group, finalGroup)
			}
			qaSparseStateClean(t, device.data)
			qaSparseChecksums(t, device.data)
			qaSparseBackupsUnchanged(t, original, device.data)
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
			ro, err := Mount(&scratchDevice{data: qaSparseCopy(device.data)}, Options{})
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
		})
	}
}

func TestQASparseSuper2CreditExhaustionRollsBackFirstUse(t *testing.T) {
	for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
		name := name
		t.Run(name, func(t *testing.T) {
			original := fixture(t, name).data
			fs, device := scratch(t, name)
			if _, err := fs.Create(root(t, fs), []byte("qa-credit-before"), ModeRegular|0o644, 0, 0); err != nil {
				t.Fatalf("earlier pending create: %v", err)
			}
			before := qaSparseLoad(t, device.data)
			group := -1
			for index, desc := range before.Group {
				if desc.Flags&(groupBlockUninit|groupInodeUninit) == groupBlockUninit|groupInodeUninit && desc.FreeBlocks > 0 && desc.FreeInodes > 0 {
					group = index
					break
				}
			}
			if group < 0 {
				t.Fatal("fixture has no group with both lazy flags set")
			}
			freeBlocks, freeInodes := fs.freeCounts()
			err := fs.mutate(func() error {
				if _, err := fs.reserve(creditsMkdir, 0); err != nil {
					return err
				}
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
			for index, originalDesc := range before.Group {
				if originalDesc.Flags&(groupBlockUninit|groupInodeUninit) == 0 {
					continue
				}
				desc, err := fs.group(uint32(index))
				if err != nil {
					t.Fatal(err)
				}
				if desc.Flags != originalDesc.Flags || desc.FreeBlocks != originalDesc.FreeBlocks || desc.FreeInodes != originalDesc.FreeInodes {
					t.Fatalf("credit abort changed group %d: %s", index, descString(desc))
				}
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			afterFail := qaSparseLoad(t, device.data)
			for index, originalDesc := range before.Group {
				if afterFail.Group[index].Flags != originalDesc.Flags {
					t.Fatalf("durable group %d flags changed after credit abort: %#x -> %#x", index, originalDesc.Flags, afterFail.Group[index].Flags)
				}
			}
			fs, err = mountScratch(device, testClock())
			if err != nil {
				t.Fatalf("writable remount after credit abort: %v", err)
			}
			retry, err := fs.Mkdir(root(t, fs), []byte("qa-credit-retry"), 0o755, 0, 0)
			if err != nil {
				t.Fatalf("retry after credit abort: %v", err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			retryGroup := int((retry.Number - 1) / fs.sb.InodesPerGroup)
			if retryGroup != group {
				t.Fatalf("credit retry allocated inode %d in group %d, want original lazy group %d", retry.Number, retryGroup, group)
			}
			final := qaSparseLoad(t, device.data)
			finalGroup := final.Group[group]
			if finalGroup.Flags != 0 {
				t.Fatalf("credit retry left group %d lazy flags %#x", group, finalGroup.Flags)
			}
			originalDesc := before.Group[group]
			if finalGroup.FreeBlocks != originalDesc.FreeBlocks-1 || finalGroup.FreeInodes != originalDesc.FreeInodes-1 ||
				finalGroup.UsedDirs != originalDesc.UsedDirs+1 || finalGroup.ItableUnused != originalDesc.ItableUnused-1 {
				t.Fatalf("credit retry group %d counts mismatch: %+v", group, finalGroup)
			}
			qaSparseStateClean(t, device.data)
			qaSparseChecksums(t, device.data)
			qaSparseBackupsUnchanged(t, original, device.data)
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
			ro, err := Mount(&scratchDevice{data: qaSparseCopy(device.data)}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := ro.Lookup(root(t, ro), []byte("qa-credit-before")); err != nil {
				t.Fatalf("earlier pending file lost: %v", err)
			}
			if _, _, err := ro.Lookup(root(t, ro), []byte("qa-credit-retry")); err != nil {
				t.Fatalf("credit retry directory missing: %v", err)
			}
			if err := ro.Unmount(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestQASparseSuper2OrphanFileCombination(t *testing.T) {
	original := fixture(t, "sparse2-orphan").data
	image := qaSparseLoad(t, original)
	if !qaSparseIsGDT("sparse2-orphan") || qaSparseHasMetadataCsum(image) || image.Compat&compatOrphanFile == 0 || image.Compat&compatSparseSuper2 == 0 {
		t.Fatalf("sparse2-orphan profile is not GDT_CSUM-only + orphan_file + sparse_super2: compat=%#x ro=%#x", image.Compat, image.ROCompat)
	}
	wantSlots, ok := qaSparseExpectedSlots(t, "sparse2-orphan", image.Groups)
	if !ok || image.BackupGroups != wantSlots {
		t.Fatalf("sparse2-orphan slots %v, want %v", image.BackupGroups, wantSlots)
	}
	device := &scratchDevice{data: qaSparseCopy(original)}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("mount sparse2-orphan: %v", err)
	}
	baseline := volumeManifest(t, fs)
	if fs.log.csum != 0 {
		t.Fatalf("GDT_CSUM-only orphan combo selected journal checksum v%d", fs.log.csum)
	}
	file, err := fs.Create(root(t, fs), []byte("qa-orphan-live"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.WriteFile(file, 0, []byte("orphan payload")); err != nil {
		t.Fatal(err)
	}
	file, err = fs.Inode(file.Number)
	if err != nil {
		t.Fatal(err)
	}
	xname := xattrMustName(t, "user.sparse2-orphan")
	if err := fs.XattrSet(file, xname, []byte("orphan xattr"), 0); err != nil {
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
	qaSparseStateClean(t, device.data)
	qaSparseChecksums(t, device.data)
	qaSparseBackupsUnchanged(t, original, device.data)
	if err := verifyVolume(device); err != nil {
		t.Fatal(err)
	}
	ro, err := Mount(&scratchDevice{data: qaSparseCopy(device.data)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := volumeManifest(t, ro); got != baseline {
		t.Fatalf("orphan cleanup did not restore the baseline tree:\n%s", got)
	}
	if err := ro.Unmount(); err != nil {
		t.Fatal(err)
	}
}

func qaSparseBackupSlotsString(image *qaSparseImage) string {
	return fmt.Sprintf("%d,%d", image.BackupGroups[0], image.BackupGroups[1])
}
