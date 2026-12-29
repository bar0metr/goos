package ext4

import (
	"bytes"
	"strings"
	"testing"
)

func TestQAUninitLegacyWritableMount(t *testing.T) {
	fs, device := scratch(t, "legacy")
	if fs.Status().Negotiation.Support != ReadWrite {
		t.Fatalf("legacy negotiation: %s", fs.Status().Negotiation.Reason)
	}
	if fs.log.csum != 0 {
		t.Fatalf("GDT_CSUM-only writer selected journal checksum v%d", fs.log.csum)
	}
	if fs.journal.Incompat&(jbd2IncompatCsumV2|jbd2IncompatCsumV3) != 0 {
		t.Fatalf("journal retained checksum bits %#x", fs.journal.Incompat)
	}
	if fs.journal.Incompat&jbd2IncompatRevoke == 0 {
		t.Fatal("journal revoke feature not enabled")
	}
	before := qaUninitLoad(t, device.data)
	beforeCsums := make([][2]uint32, len(before.Groups))
	for i, group := range before.Groups {
		beforeCsums[i] = [2]uint32{group.BlockBitmapCsum, group.InodeBitmapCsum}
	}
	dir, err := fs.Mkdir(root(t, fs), []byte("qa-uninit-dir"), 0o755, 12, 34)
	if err != nil {
		t.Fatalf("mkdir on GDT_CSUM-only volume: %v", err)
	}
	file, err := fs.Create(dir, []byte("payload"), ModeRegular|0o644, 56, 78)
	if err != nil {
		t.Fatalf("create on GDT_CSUM-only volume: %v", err)
	}
	if _, err := fs.WriteFile(file, 0, []byte("GDT_CSUM payload\n")); err != nil {
		t.Fatalf("write on GDT_CSUM-only volume: %v", err)
	}
	if err := fs.XattrSet(file, xattrMustName(t, "user.small"), []byte("inline-value"), 0); err != nil {
		t.Fatalf("GDT_CSUM inline xattr: %v", err)
	}
	if err := fs.XattrSet(file, xattrMustName(t, "user.large"),
		bytes.Repeat([]byte("x"), 600), 0); err != nil {
		t.Fatalf("GDT_CSUM external xattr: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	if err := qaUninitDescriptorValid(t, device.data); err != nil {
		t.Fatalf("descriptor checksums after GDT_CSUM mutation: %v", err)
	}
	after := qaUninitLoad(t, device.data)
	for i := range beforeCsums {
		if after.Groups[i].BlockBitmapCsum != beforeCsums[i][0] ||
			after.Groups[i].InodeBitmapCsum != beforeCsums[i][1] {
			t.Fatalf("group %d bitmap checksum fields changed on GDT_CSUM: %#x/%#x -> %#x/%#x",
				i, beforeCsums[i][0], beforeCsums[i][1],
				after.Groups[i].BlockBitmapCsum, after.Groups[i].InodeBitmapCsum)
		}
	}
	raw := qaRawInodeBytes(t, device.data, file.Number)
	if got := le16(raw, inodeChecksumLo); got != 0 {
		t.Fatalf("GDT_CSUM inode checksum low field was written as %#x", got)
	}
	if le16(raw, inodeChecksumHi) != 0 {
		t.Fatal("GDT_CSUM inode checksum high field was written")
	}
	fileACL := join64(le32(raw, 0x68), uint32(le16(raw, 0x76)))
	if fileACL == 0 {
		t.Fatal("large xattr did not allocate an external block")
	}
	if got := le32(device.data[fileACL*4096+0x10:], 0); got != 0 {
		t.Fatalf("GDT_CSUM external xattr block wrote checksum field %#x", got)
	}
	checkVolume(t, device)

	// RO reads the clean image without emitting any write.
	ro := &scratchDevice{data: qaUninitCopy(device.data)}
	roFS, err := Mount(ro, Options{})
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	if n, err := roFS.ReadFile(resolve(t, roFS, "/qa-uninit-dir/payload"), 0, buf); err != nil || string(buf[:n]) != "GDT_CSUM payload\n" {
		t.Fatalf("read-only payload read: got %q err %v", buf[:n], err)
	}
	if err := roFS.Unmount(); err != nil {
		t.Fatal(err)
	}
	if ro.writes != 0 {
		t.Fatalf("read-only mount wrote %d times", ro.writes)
	}
}

func TestQAUninitFeatureDecisionMounts(t *testing.T) {
	t.Run("both-bits-read-only", func(t *testing.T) {
		data := qaUninitCopy(fixture(t, "canonical").data)
		image := qaUninitLoad(t, data)
		qaUninitSetFeatures(data, ^uint32(0), ^uint32(0), image.SB.Features.ROCompat|roCompatGDTCsum)
		qaUninitExpectMount(t, data, true, KindReadOnly, "uninit_bg")
		ps := Negotiate(qaUninitLoad(t, data).SB.Features)
		if ps.Support != ReadOnly || !strings.Contains(ps.Reason, "metadata_csum") || !strings.Contains(ps.Reason, "uninit_bg") {
			t.Fatalf("both-bit negotiation = %+v", ps)
		}
		ro := &scratchDevice{data: qaUninitCopy(data)}
		fs, err := Mount(ro, Options{})
		if err != nil {
			t.Fatalf("both-bit RO: %v", err)
		}
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
		if ro.writes != 0 {
			t.Fatalf("both-bit RO wrote %d times", ro.writes)
		}
	})
	t.Run("seed-without-metadata-read-only", func(t *testing.T) {
		data := qaUninitCopy(fixture(t, "legacy").data)
		image := qaUninitLoad(t, data)
		qaUninitSetFeatures(data, ^uint32(0), image.SB.Features.Incompat|incompatCsumSeed, ^uint32(0))
		putLE32(data[superblockOffset+0x270:], 0x12345678)
		ps := Negotiate(qaUninitLoad(t, data).SB.Features)
		if ps.Support != ReadOnly || !strings.Contains(ps.Reason, "metadata_csum_seed") {
			t.Fatalf("seed+uninit_bg negotiation = %+v", ps)
		}
		qaUninitExpectMount(t, data, true, KindReadOnly, "metadata_csum_seed")
		ro := &scratchDevice{data: qaUninitCopy(data)}
		fs, err := Mount(ro, Options{})
		if err != nil {
			t.Fatalf("seed+uninit_bg RO: %v", err)
		}
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
		if ro.writes != 0 {
			t.Fatalf("seed+uninit_bg RO wrote %d times", ro.writes)
		}
	})
	t.Run("neither-profile-with-lazy-flags-corrupt", func(t *testing.T) {
		data := qaUninitCopy(fixture(t, "legacy").data)
		image := qaUninitLoad(t, data)
		qaUninitSetFeatures(data, ^uint32(0), ^uint32(0), image.SB.Features.ROCompat&^roCompatGDTCsum)
		ps := Negotiate(qaUninitLoad(t, data).SB.Features)
		if ps.Support != ReadOnly {
			t.Fatalf("neither negotiation = %+v", ps)
		}
		qaUninitExpectMount(t, data, false, KindCorrupt, "itable_unused without group checksums")
		qaUninitExpectMount(t, data, true, KindReadOnly, "read-write requires metadata_csum or uninit_bg")
	})
}

func TestQAUninitStoredSeedProfileWritable(t *testing.T) {
	fs, device := scratch(t, "uninit-seed")
	if fs.Status().Negotiation.Support != ReadWrite {
		t.Fatalf("metadata_csum_seed profile negotiation: %s", fs.Status().Negotiation.Reason)
	}
	if fs.log.csum != 3 {
		t.Fatalf("metadata_csum_seed profile selected journal checksum v%d, want v3", fs.log.csum)
	}
	if fs.seed != fs.sb.ChecksumSeed || fs.sb.ChecksumSeed == 0 {
		t.Fatalf("stored checksum seed was not used: fs=%#x sb=%#x", fs.seed, fs.sb.ChecksumSeed)
	}
	dir, err := fs.Mkdir(root(t, fs), []byte("qa-seed-dir"), 0o755, 0, 0)
	if err != nil {
		t.Fatalf("mkdir on stored-seed profile: %v", err)
	}
	file, err := fs.Create(dir, []byte("payload"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("create on stored-seed profile: %v", err)
	}
	if _, err := fs.WriteFile(file, 0, []byte("stored seed payload\n")); err != nil {
		t.Fatalf("write on stored-seed profile: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	if err := qaUninitDescriptorValid(t, device.data); err != nil {
		t.Fatalf("descriptor checksums with stored seed: %v", err)
	}
	checkVolume(t, device)
}

func TestQAUninitSparseSuper2WritableControls(t *testing.T) {
	for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
		t.Run(name, func(t *testing.T) {
			data := fixture(t, name).data
			image := qaUninitLoad(t, data)
			if image.SB.Features.Compat&compatSparseSuper2 == 0 {
				t.Fatal("fixture lacks sparse_super2")
			}
			if image.SB.BackupGroups != [2]uint32{1, 7} {
				t.Fatalf("backup groups = %v, want [1 7]", image.SB.BackupGroups)
			}
			// Groups 3..6 are BLOCK_UNINIT and hold no backup, while the
			// classic sparse_super rule would reserve metadata in 3 and 5.
			for _, group := range []int{3, 4, 5, 6} {
				if image.Groups[group].Flags&groupBlockUninit == 0 {
					t.Fatalf("group %d is not a BLOCK_UNINIT placement probe", group)
				}
			}
			device := &scratchDevice{data: qaUninitCopy(data)}
			fs, err := Mount(device, Options{})
			if err != nil {
				t.Fatalf("read-only sparse_super2 mount: %v", err)
			}
			if fs.Status().Negotiation.Support != ReadWrite {
				t.Fatalf("sparse_super2 negotiated %v, want ReadWrite", fs.Status().Negotiation.Support)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			if device.writes != 0 {
				t.Fatalf("read-only sparse_super2 mount wrote %d times", device.writes)
			}
			checkVolume(t, fixture(t, name))
			// The former blanket read-write refusal is replaced by a real
			// writable mount and mutation on both checksum profiles.
			rwDevice := &scratchDevice{data: qaUninitCopy(data)}
			rw, err := mountScratch(rwDevice, testClock())
			if err != nil {
				t.Fatalf("writable sparse_super2 mount: %v", err)
			}
			file, err := rw.Create(root(t, rw), []byte("qa-uninit-supplement"), ModeRegular|0o644, 0, 0)
			if err != nil {
				t.Fatalf("create on writable sparse_super2: %v", err)
			}
			if _, err := rw.WriteFile(file, 0, []byte("writable now\n")); err != nil {
				t.Fatal(err)
			}
			if err := rw.Sync(); err != nil {
				t.Fatal(err)
			}
			file, err = rw.Inode(file.Number)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(readAll(t, rw, file)); got != "writable now\n" {
				t.Fatalf("writable sparse_super2 read back %q", got)
			}
			if err := rw.Unmount(); err != nil {
				t.Fatal(err)
			}
			if err := verifyVolume(rwDevice); err != nil {
				t.Fatalf("sparse_super2 volume accounting: %v", err)
			}
		})
	}
}

func TestQAUninitNonFlexWritableControl(t *testing.T) {
	fs, device := scratch(t, "uninit-nonflex")
	before := qaUninitLoad(t, device.data)
	if before.SB.Features.Incompat&incompatFlexBG != 0 {
		t.Fatal("non-flex control fixture unexpectedly has flex_bg")
	}
	dir, err := fs.Mkdir(root(t, fs), []byte("qa-nonflex-dir"), 0o755, 0, 0)
	if err != nil {
		t.Fatalf("mkdir on non-flex GDT_CSUM volume: %v", err)
	}
	file, err := fs.Create(dir, []byte("payload"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.WriteFile(file, 0, []byte("non-flex GDT_CSUM payload\n")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	after := qaUninitLoad(t, device.data)
	cleared := false
	for group := range before.Groups {
		if before.Groups[group].Flags&(groupInodeUninit|groupBlockUninit) != 0 &&
			after.Groups[group].Flags&(groupInodeUninit|groupBlockUninit) == 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("non-flex writable control did not perform first use in a lazy group")
	}
	if err := qaUninitDescriptorValid(t, device.data); err != nil {
		t.Fatalf("non-flex descriptor checksums: %v", err)
	}
	checkVolume(t, device)
	// A non-flex descriptor cannot place metadata in another group.
	corrupt := qaUninitCopy(device.data)
	image := qaUninitLoad(t, corrupt)
	raw := image.descriptor(t, corrupt, 1)
	putLE32(raw[0:], uint32(image.Groups[0].BlockBitmap))
	qaUninitResealDescriptor(t, corrupt, 1)
	qaUninitExpectMount(t, corrupt, true, KindCorrupt, "outside its group without flex_bg")
}

func qaUninitExpectGroupCorrupt(t *testing.T, data []byte, what string) {
	t.Helper()
	qaUninitExpectMount(t, data, false, KindCorrupt, what)
	qaUninitExpectMount(t, data, true, KindCorrupt, what)
}

func TestQAUninitGroupFlagRules(t *testing.T) {
	base := fixture(t, "legacy").data
	edit := func(t *testing.T, change func(*qaUninitImage, []byte, int)) []byte {
		t.Helper()
		data := qaUninitCopy(base)
		image := qaUninitLoad(t, data)
		group := 0
		change(image, data, group)
		return data
	}
	setFlags := func(group int, flags uint16) func(*qaUninitImage, []byte, int) {
		return func(image *qaUninitImage, data []byte, _ int) {
			raw := image.descriptor(t, data, group)
			putLE16(raw[0x12:], flags)
			qaUninitResealDescriptor(t, data, group)
		}
	}
	for _, tc := range []struct {
		name   string
		data   []byte
		reason string
	}{
		{"group0-inode-uninit", edit(t, func(image *qaUninitImage, data []byte, _ int) {
			raw := image.descriptor(t, data, 0)
			putLE16(raw[0x12:], le16(raw, 0x12)|groupInodeUninit)
			qaUninitResealDescriptor(t, data, 0)
		}), "first block group marked uninitialized"},
		{"group0-block-uninit", edit(t, setFlags(0, 0x4|groupBlockUninit)), "first block group marked uninitialized"},
		{"last-group-block-uninit", edit(t, setFlags(len(qaUninitLoad(t, base).Groups)-1,
			le16(qaUninitLoad(t, base).descriptor(t, base, len(qaUninitLoad(t, base).Groups)-1), 0x12)|groupBlockUninit)), "last block group marked block uninitialized"},
		{"unknown-group-flag", edit(t, setFlags(2, 0x5|0x8)), "unknown block group flags"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			qaUninitExpectGroupCorrupt(t, tc.data, tc.reason)
		})
	}
	t.Run("block-uninit-free-count-mismatch", func(t *testing.T) {
		data := qaUninitCopy(base)
		image := qaUninitLoad(t, data)
		raw := image.descriptor(t, data, 2)
		putLE16(raw[0x12:], le16(raw, 0x12)|groupBlockUninit)
		qaUninitResealDescriptor(t, data, 2)
		qaUninitExpectGroupCorrupt(t, data, "uninitialized group free count disagrees with its metadata")
	})
	t.Run("inode-uninit-free-inodes-mismatch", func(t *testing.T) {
		data := qaUninitCopy(base)
		image := qaUninitLoad(t, data)
		raw := image.descriptor(t, data, 2)
		putLE16(raw[0xE:], uint16(image.SB.InodesPerGroup-1))
		qaUninitResealDescriptor(t, data, 2)
		qaUninitExpectGroupCorrupt(t, data, "uninitialized inode group with inodes in use")
	})
	t.Run("inode-uninit-used-dirs-nonzero", func(t *testing.T) {
		data := qaUninitCopy(base)
		image := qaUninitLoad(t, data)
		raw := image.descriptor(t, data, 2)
		putLE16(raw[0x10:], 1)
		qaUninitResealDescriptor(t, data, 2)
		qaUninitExpectGroupCorrupt(t, data, "uninitialized inode group with inodes in use")
	})
}

func TestQAUninitBitmapCountsAndPadding(t *testing.T) {
	base := fixture(t, "legacy").data
	t.Run("free-block-count-mismatch", func(t *testing.T) {
		data := qaUninitCopy(base)
		image := qaUninitLoad(t, data)
		raw := image.descriptor(t, data, 1)
		putLE16(raw[0xC:], le16(raw, 0xC)+1)
		qaUninitResealDescriptor(t, data, 1)
		qaUninitExpectMount(t, data, true, KindCorrupt, "group free block count disagrees with its bitmap")
	})
	t.Run("block-bitmap-padding-bit-clear", func(t *testing.T) {
		data := qaUninitCopy(base)
		image := qaUninitLoad(t, data)
		group := image.Groups[0]
		bitmap := qaUninitBitmapBits(t, data, image, group.BlockBitmap)
		if !testBit(bitmap, uint64(image.SB.BlocksPerGroup)) {
			t.Fatal("fixture padding bit already clear")
		}
		clearBitAt(bitmap, uint64(image.SB.BlocksPerGroup))
		qaUninitExpectMount(t, data, true, KindCorrupt, "padding")
	})
	t.Run("inode-in-unused-tail", func(t *testing.T) {
		data := qaUninitCopy(base)
		image := qaUninitLoad(t, data)
		group := image.Groups[1]
		if group.ItableUnused == 0 {
			t.Skip("fixture group 1 has no unused inode tail")
		}
		bitmap := qaUninitBitmapBits(t, data, image, group.InodeBitmap)
		index := uint64(image.SB.InodesPerGroup - group.ItableUnused)
		// Keep the free count and high-water mark unchanged: mark one tail
		// inode used and free one earlier allocated inode. Only the tail and
		// bitmap consistency checks can catch this contradiction.
		replacement := uint64(0)
		for replacement < index && !testBit(bitmap, replacement) {
			replacement++
		}
		if replacement >= index {
			t.Fatal("no allocated inode before the unused tail to balance")
		}
		clearBitAt(bitmap, replacement)
		setBitAt(bitmap, index)
		qaUninitExpectMount(t, data, true, KindCorrupt, "inode in use inside the unused table tail")
	})
}

func TestQAUninitGroupMetadataPlacement(t *testing.T) {
	base := fixture(t, "uninit-32").data
	edit := func(t *testing.T, change func(*qaUninitImage, []byte)) []byte {
		t.Helper()
		data := qaUninitCopy(base)
		image := qaUninitLoad(t, data)
		change(image, data)
		return data
	}
	t.Run("block-bitmaps-overlap-across-groups", func(t *testing.T) {
		data := edit(t, func(image *qaUninitImage, data []byte) {
			raw := image.descriptor(t, data, 1)
			putLE32(raw[0:], uint32(image.Groups[0].BlockBitmap))
			qaUninitResealDescriptor(t, data, 1)
		})
		qaUninitExpectMount(t, data, true, KindCorrupt, "overlap")
	})
	t.Run("bitmap-into-reserved-gdt", func(t *testing.T) {
		data := edit(t, func(image *qaUninitImage, data []byte) {
			raw := image.descriptor(t, data, 0)
			putLE32(raw[0:], 2)
			qaUninitResealDescriptor(t, data, 0)
		})
		qaUninitExpectMount(t, data, true, KindCorrupt, "group metadata overlaps a superblock, descriptor table or reserved GDT area")
	})
	t.Run("inode-table-outside-volume", func(t *testing.T) {
		data := edit(t, func(image *qaUninitImage, data []byte) {
			raw := image.descriptor(t, data, 1)
			putLE32(raw[0x8:], uint32(image.SB.BlocksCount))
			qaUninitResealDescriptor(t, data, 1)
		})
		qaUninitExpectMount(t, data, true, KindCorrupt, "group metadata outside the volume")
	})
}

func TestQAUninitProtectedMetadataBitmap(t *testing.T) {
	t.Run("backup-superblock-marked-free", func(t *testing.T) {
		data := qaUninitCopy(fixture(t, "legacy").data)
		image := qaUninitLoad(t, data)
		group := image.Groups[1]
		bitmap := qaUninitBitmapBits(t, data, image, group.BlockBitmap)
		// Group 1 starts with its backup superblock at relative bit 0.
		if !testBit(bitmap, 0) {
			t.Fatal("fixture backup superblock bit is not set")
		}
		// Preserve the descriptor free count by taking one ordinary free bit.
		replacement := uint64(image.groupBlocks(t, 1) - 1)
		for replacement > 0 && testBit(bitmap, replacement) {
			replacement--
		}
		if replacement == 0 {
			t.Fatal("no ordinary free block to balance the crafted bitmap")
		}
		clearBitAt(bitmap, 0)
		setBitAt(bitmap, replacement)
		qaUninitExpectMount(t, data, true, KindCorrupt, "protected metadata block marked free")
	})
	t.Run("reserved-inode-marked-free", func(t *testing.T) {
		data := qaUninitCopy(fixture(t, "uninit-32").data)
		image := qaUninitLoad(t, data)
		group := image.Groups[0]
		bitmap := qaUninitBitmapBits(t, data, image, group.InodeBitmap)
		if !testBit(bitmap, 0) {
			t.Fatal("fixture reserved inode bit is not set")
		}
		replacement := uint64(image.SB.InodesPerGroup - 1)
		for replacement >= uint64(image.SB.FirstInode-1) && testBit(bitmap, replacement) {
			replacement--
		}
		if replacement < uint64(image.SB.FirstInode-1) {
			t.Fatal("no non-reserved free inode to balance the crafted bitmap")
		}
		clearBitAt(bitmap, 0)
		setBitAt(bitmap, replacement)
		qaUninitExpectMount(t, data, true, KindCorrupt, "reserved inode marked free")
	})
	t.Run("reserved-gdt-block-marked-free", func(t *testing.T) {
		data := qaUninitCopy(fixture(t, "legacy").data)
		image := qaUninitLoad(t, data)
		group := image.Groups[0]
		bitmap := qaUninitBitmapBits(t, data, image, group.BlockBitmap)
		const reservedGDTBlock = uint64(2)
		if !testBit(bitmap, reservedGDTBlock) {
			t.Fatal("fixture reserved GDT bit is not set")
		}
		replacement := uint64(image.groupBlocks(t, 0) - 1)
		for replacement > reservedGDTBlock && testBit(bitmap, replacement) {
			replacement--
		}
		if replacement <= reservedGDTBlock {
			t.Fatal("no ordinary free block to balance reserved GDT bitmap")
		}
		clearBitAt(bitmap, reservedGDTBlock)
		setBitAt(bitmap, replacement)
		qaUninitExpectMount(t, data, true, KindCorrupt, "protected metadata block marked free")
	})
}

func TestQAUninitFlexCrossGroupMetadataBitmap(t *testing.T) {
	data := qaUninitCopy(fixture(t, "uninit-32").data)
	image := qaUninitLoad(t, data)
	found := false
groups:
	for target, desc := range image.Groups {
		start := image.groupStart(target)
		count := image.groupBlocks(t, target)
		for other, owner := range image.Groups {
			if other == target {
				continue
			}
			tableBlocks := uint64(image.SB.InodesPerGroup) * uint64(image.SB.InodeSize) / uint64(image.SB.BlockSize())
			for block := owner.InodeTable; block < owner.InodeTable+tableBlocks; block++ {
				if block < start || block >= start+count {
					continue
				}
				rel := block - start
				bitmap := qaUninitBitmapBits(t, data, image, desc.BlockBitmap)
				if !testBit(bitmap, rel) {
					continue
				}
				replacement := uint64(0)
				for replacement < count && testBit(bitmap, replacement) {
					replacement++
				}
				if replacement == count {
					t.Fatal("no free block to balance cross-group metadata bitmap")
				}
				clearBitAt(bitmap, rel)
				setBitAt(bitmap, replacement)
				found = true
				break groups
			}
		}
	}
	if !found {
		t.Fatal("uninit-32 fixture has no other-group inode table inside a target group (flex layout not exercised)")
	}
	qaUninitExpectMount(t, data, true, KindCorrupt, "protected metadata block marked free")
}

func qaUninitJournalImage(t *testing.T, mutate func(raw []byte)) []byte {
	t.Helper()
	base := fixture(t, "legacy").data
	log, blockSize := bootstrapLog(base)
	data := qaUninitCopy(base)
	raw := data[int(log.superBlock*blockSize):]
	mutate(raw[:jbd2SuperblockBytes])
	return data
}

func qaUninitJournalChecksum(raw []byte) {
	crc := crc32c(^uint32(0), raw[:0xFC])
	crc = crc32cZeros(crc, 4)
	crc = crc32c(crc, raw[0x100:jbd2SuperblockBytes])
	putBE32(raw[0xFC:], crc)
}

func TestQAUninitGDTJournalChecksumModesRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		bit  uint32
	}{
		{"csum-v2", jbd2IncompatCsumV2},
		{"csum-v3", jbd2IncompatCsumV3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := qaUninitJournalImage(t, func(raw []byte) {
				putBE32(raw[0x28:], be32(raw, 0x28)|tc.bit)
				raw[0x50] = jbd2ChecksumCRC32C
				qaUninitJournalChecksum(raw)
			})
			qaUninitExpectMount(t, data, true, KindUnsupported, "journal checksum requires metadata_csum")
			// Clean RO baseline remains readable.
			ro := &scratchDevice{data: qaUninitCopy(data)}
			fs, err := Mount(ro, Options{})
			if err != nil {
				t.Fatalf("clean RO with %s: %v", tc.name, err)
			}
			if fs.Status().Journal.Start != 0 {
				t.Fatal("RO journal not reported clean")
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			if ro.writes != 0 {
				t.Fatalf("RO mount wrote %d times", ro.writes)
			}
		})
	}
}

func TestQAUninitGDTUnsupportedJournalFeatures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		compat   uint32
		incompat uint32
	}{
		{"compat-crc32-v1", jbd2CompatChecksum, 0},
		{"async-commit", 0, jbd2IncompatAsyncCommt},
		{"fast-commit", 0, jbd2IncompatFastCommit},
		{"unknown-incompat", 0, 0x400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := qaUninitJournalImage(t, func(raw []byte) {
				if tc.compat != 0 {
					putBE32(raw[0x24:], be32(raw, 0x24)|tc.compat)
				}
				if tc.incompat != 0 {
					putBE32(raw[0x28:], be32(raw, 0x28)|tc.incompat)
				}
			})
			reason := "journal has async commits, fast commits or unknown features"
			if tc.compat != 0 {
				reason = "journal uses CRC32 commit checksums"
			}
			qaUninitExpectMount(t, data, true, KindUnsupported, reason)
			// Clean RO does not replay; it only reads/validates the header.
			ro := &scratchDevice{data: qaUninitCopy(data)}
			fs, err := Mount(ro, Options{})
			if err != nil {
				t.Fatalf("clean RO with %s: %v", tc.name, err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			if ro.writes != 0 {
				t.Fatalf("RO mount wrote %d times", ro.writes)
			}
		})
	}
}

func TestQAUninitJournalVersionAndBothChecksums(t *testing.T) {
	t.Run("journal-v2-without-checksum-is-allowed", func(t *testing.T) {
		data := qaUninitCopy(fixture(t, "legacy").data)
		log, blockSize := bootstrapLog(data)
		if be32(data[int(log.superBlock*blockSize):], 4) != jbd2SuperblockV2 {
			t.Fatal("fixture journal superblock is not v2")
		}
		device := &scratchDevice{data: data}
		fs, err := mountScratch(device, testClock())
		if err != nil {
			t.Fatalf("v2 no-checksum journal on GDT_CSUM: %v", err)
		}
		if fs.log.csum != 0 || fs.log.is64 {
			t.Fatalf("writer features csum=%d is64=%v", fs.log.csum, fs.log.is64)
		}
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("journal-v1-superblock-refused-rw", func(t *testing.T) {
		data := qaUninitJournalImage(t, func(raw []byte) {
			putBE32(raw[4:], jbd2SuperblockV1)
		})
		qaUninitExpectMount(t, data, true, KindUnsupported, "version 1 journal superblock")
	})
	t.Run("both-v2-v3-corrupt", func(t *testing.T) {
		data := qaUninitJournalImage(t, func(raw []byte) {
			putBE32(raw[0x28:], be32(raw, 0x28)|jbd2IncompatCsumV2|jbd2IncompatCsumV3)
			raw[0x50] = jbd2ChecksumCRC32C
			qaUninitJournalChecksum(raw)
		})
		qaUninitExpectMount(t, data, false, KindCorrupt, "journal claims checksum v2 and v3")
		qaUninitExpectMount(t, data, true, KindCorrupt, "journal claims checksum v2 and v3")
	})
}

func TestQAUninitJournalRawNoChecksumOnGDT(t *testing.T) {
	fs, device := scratch(t, "legacy")
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	log := fs.log
	bs := fs.blockSize
	raw := device.data[int(log.superBlock*uint64(bs)):]
	if be32(raw, 4) != jbd2SuperblockV2 {
		t.Fatalf("journal block type %d, want v2", be32(raw, 4))
	}
	if be32(raw, 0x24)&jbd2CompatChecksum != 0 {
		t.Fatal("compat CRC32 journal checksum set on GDT_CSUM-only writer")
	}
	if be32(raw, 0x28)&(jbd2IncompatCsumV2|jbd2IncompatCsumV3) != 0 {
		t.Fatal("v2/v3 journal checksum bit set on GDT_CSUM-only writer")
	}
}
