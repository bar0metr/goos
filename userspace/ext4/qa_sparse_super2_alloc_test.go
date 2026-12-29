package ext4

import (
	"fmt"
	"testing"
)

func qaSparseFirstFreeRel(bitmap []byte, from, count uint64) (uint64, bool) {
	for bit := from; bit < count; bit++ {
		if !qaSparseBit(bitmap, bit) {
			return bit, true
		}
	}
	return 0, false
}

func qaSparseAlloc(t *testing.T, fs *FS, goal, want uint64) (uint64, uint64, error) {
	t.Helper()
	var block, run uint64
	err := fs.mutate(func() error {
		var err error
		block, run, err = fs.allocBlocks(goal, want)
		return err
	})
	return block, run, err
}

func qaSparseFree(t *testing.T, fs *FS, block, run uint64) {
	t.Helper()
	if err := fs.mutate(func() error { return fs.freeBlocks(block, run) }); err != nil {
		t.Fatalf("freeBlocks(%d,%d): %v", block, run, err)
	}
}

func qaSparseMetadataBlocksInGroup(image *qaSparseImage, group int, first, last uint64) int {
	count := 0
	for block := first; block < last; block++ {
		if block >= image.groupStart(group) && block < image.groupStart(group)+image.groupBlocks(group) && qaSparseMetadataBlock(image, block) {
			count++
		}
	}
	return count
}

func qaSparseBackupGroupWithForeignMetadata(t testing.TB, image *qaSparseImage) int {
	t.Helper()
	for group := 1; group < image.Groups; group++ {
		if !qaSparseHasSuper(image, uint64(group)) {
			continue
		}
		for block := uint64(0); block < image.groupBlocks(group); block++ {
			physical := image.groupStart(group) + block
			if qaSparseMetadataBlock(image, physical) {
				return group
			}
		}
	}
	t.Fatal("fixture has no foreign flex metadata inside a backup group")
	return 0
}

func TestQASparseSuper2AllocationSkipsReservedSpans(t *testing.T) {
	type target struct{ name string }
	targets := []target{{"sparse-super2"}, {"sparse-super2-gdt"}, {"sparse2-two-diff"}, {"sparse2-two-diff-gdt"}, {"sparse2-flex"}}
	for _, tc := range targets {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			original := fixture(t, tc.name).data
			pre := qaSparseLoad(t, original)
			fs, device := scratch(t, tc.name)
			groups := []int{1, pre.Groups - 1}
			if tc.name == "sparse2-two-diff" || tc.name == "sparse2-two-diff-gdt" {
				groups = []int{1, int(pre.BackupGroups[1])}
			}
			if tc.name == "sparse2-flex" {
				groups = []int{qaSparseBackupGroupWithForeignMetadata(t, pre)}
			}
			for _, group := range groups {
				if !qaSparseHasSuper(pre, uint64(group)) {
					t.Fatalf("group %d is not a backup group", group)
				}
				start, end, ok := qaSparseSpan(pre, group)
				if !ok {
					t.Fatalf("group %d span does not fit", group)
				}
				spanLen := end - start
				bitmap := qaSparseBitmapBits(t, original, pre, group)
				wantRel, found := qaSparseFirstFreeRel(bitmap, 1, pre.groupBlocks(group))
				if !found {
					t.Fatalf("backup group %d has no free block after its span", group)
				}
				if wantRel < spanLen {
					t.Fatalf("oracle found free bit %d inside reserved span length %d", wantRel, spanLen)
				}
				block, run, err := qaSparseAlloc(t, fs, start+1, 1)
				if err != nil {
					t.Fatalf("allocate with goal inside group %d span: %v", group, err)
				}
				if run != 1 || block != start+wantRel {
					t.Fatalf("goal inside span allocated block=%d run=%d, want block %d run 1", block, run, start+wantRel)
				}
				if block >= start && block < end {
					t.Fatalf("allocated block %d inside reserved span [%d,%d)", block, start, end)
				}
				if qaSparseMetadataBlock(pre, block) {
					t.Fatalf("allocated block %d is another group's metadata", block)
				}
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				afterImage := qaSparseLoad(t, device.data)
				after := afterImage.Group[group]
				if after.FreeBlocks != pre.Group[group].FreeBlocks-1 {
					t.Fatalf("group %d free blocks %d -> %d, want -1", group, pre.Group[group].FreeBlocks, after.FreeBlocks)
				}
				afterBitmap := qaSparseBitmap(t, device.data, afterImage, group)
				if !qaSparseBit(afterBitmap, block-start) {
					t.Fatalf("allocated block %d bit clear after Sync", block)
				}
				for bit := uint64(0); bit < spanLen; bit++ {
					if !qaSparseBit(afterBitmap, bit) {
						t.Fatalf("group %d reserved bit %d cleared by data allocation", group, bit)
					}
				}
				if qaSparseHasMetadataCsum(pre) {
					// Independent checksums cover the updated bitmap/descriptor.
					qaSparseChecksums(t, device.data)
				} else {
					qaSparseChecksums(t, device.data)
				}
				qaSparseBackupsUnchanged(t, original, device.data)
				qaSparseFree(t, fs, block, 1)
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				freedImage := qaSparseLoad(t, device.data)
				if freedImage.Group[group].FreeBlocks != pre.Group[group].FreeBlocks {
					t.Fatalf("group %d free blocks not restored after free", group)
				}
				if got := qaSparseBitmap(t, device.data, freedImage, group); qaSparseBit(got, block-start) {
					t.Fatalf("freed block %d bit stayed set", block)
				}
				again, againRun, err := qaSparseAlloc(t, fs, start+1, 1)
				if err != nil || again != block || againRun != 1 {
					t.Fatalf("reuse after free = (%d,%d,%v), want (%d,1,nil)", again, againRun, err, block)
				}
				qaSparseFree(t, fs, again, 1)
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestQASparseSuper2NonBackupGroupsAllocateAtStart(t *testing.T) {
	for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
		name := name
		t.Run(name, func(t *testing.T) {
			original := fixture(t, name).data
			pre := qaSparseLoad(t, original)
			fs, device := scratch(t, name)
			var classicOnly []int
			for group := 1; group < pre.Groups; group++ {
				if qaSparseClassicSuper(uint64(group)) && !qaSparseHasSuper(pre, uint64(group)) {
					classicOnly = append(classicOnly, group)
				}
			}
			if len(classicOnly) == 0 {
				t.Fatal("fixture has no classic-reserved group that sparse_super2 leaves unreserved")
			}
			for _, group := range classicOnly {
				if group != 3 && group != 5 {
					continue
				}
				start := pre.groupStart(group)
				desc := pre.Group[group]
				if desc.FreeBlocks != uint32(pre.groupBlocks(group)) {
					t.Fatalf("group %d free blocks %d, want full %d", group, desc.FreeBlocks, pre.groupBlocks(group))
				}
				block, run, err := qaSparseAlloc(t, fs, start, 1)
				if err != nil || run != 1 || block != start {
					t.Fatalf("group %d classic-only allocation = (%d,%d,%v), want (%d,1,nil) at group start", group, block, run, err, start)
				}
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				after := qaSparseLoad(t, device.data)
				got := after.Group[group]
				if got.Flags&groupBlockUninit != 0 {
					t.Fatalf("group %d still BLOCK_UNINIT after first allocation", group)
				}
				if got.FreeBlocks != desc.FreeBlocks-1 {
					t.Fatalf("group %d free blocks %d -> %d, want -1", group, desc.FreeBlocks, got.FreeBlocks)
				}
				bitmap := qaSparseBitmap(t, device.data, after, group)
				if !qaSparseBit(bitmap, 0) {
					t.Fatalf("group %d block at its start was not marked allocated", group)
				}
				for bit := pre.groupBlocks(group); bit < pre.BlockSize*8; bit++ {
					if !qaSparseBit(bitmap, bit) {
						t.Fatalf("group %d bitmap padding bit %d clear", group, bit)
					}
				}
				qaSparseChecksums(t, device.data)
				qaSparseBackupsUnchanged(t, original, device.data)
				qaSparseFree(t, fs, block, 1)
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				again, _, err := qaSparseAlloc(t, fs, start, 1)
				if err != nil || again != start {
					t.Fatalf("group %d reuse = (%d,%v), want start %d", group, again, err, start)
				}
				qaSparseFree(t, fs, again, 1)
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestQASparseSuper2ZeroAndOneBackupAllocation(t *testing.T) {
	for _, name := range []string{"sparse2-zero", "sparse2-zero-gdt"} {
		name := name
		t.Run(name, func(t *testing.T) {
			original := fixture(t, name).data
			pre := qaSparseLoad(t, original)
			if pre.Groups < 2 {
				t.Fatal("zero-backup fixture needs at least two groups")
			}
			if !qaSparseClassicSuper(1) || qaSparseHasSuper(pre, 1) {
				t.Fatal("group 1 must be classic-reserved but unreserved with {0,0}")
			}
			fs, device := scratch(t, name)
			start := pre.groupStart(1)
			block, run, err := qaSparseAlloc(t, fs, start, 1)
			if err != nil || run != 1 || block != start {
				t.Fatalf("zero-backup group 1 first allocation = (%d,%d,%v), want (%d,1,nil)", block, run, err, start)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			after := qaSparseLoad(t, device.data)
			if after.Group[1].Flags&groupBlockUninit != 0 {
				t.Fatal("group 1 still BLOCK_UNINIT after first use")
			}
			if after.Group[1].FreeBlocks != pre.Group[1].FreeBlocks-1 {
				t.Fatalf("group 1 free blocks %d -> %d", pre.Group[1].FreeBlocks, after.Group[1].FreeBlocks)
			}
			qaSparseChecksums(t, device.data)
			qaSparseBackupsUnchanged(t, original, device.data)
			qaSparseFree(t, fs, block, 1)
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
		})
	}
	for _, name := range []string{"sparse2-one", "sparse2-one-gdt"} {
		name := name
		t.Run(name, func(t *testing.T) {
			original := fixture(t, name).data
			pre := qaSparseLoad(t, original)
			last := pre.Groups - 1
			if last < 2 || qaSparseHasSuper(pre, uint64(last)) {
				t.Fatalf("last group %d must be a non-backup group for {0,1}", last)
			}
			if pre.groupBlocks(last) >= pre.BlocksPerGroup {
				t.Fatalf("last group %d is not partial", last)
			}
			fs, device := scratch(t, name)
			start := pre.groupStart(last)
			block, run, err := qaSparseAlloc(t, fs, start, 1)
			if err != nil || run != 1 || block != start {
				t.Fatalf("last partial non-backup allocation = (%d,%d,%v), want (%d,1,nil)", block, run, err, start)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			after := qaSparseLoad(t, device.data)
			if after.Group[last].FreeBlocks != pre.Group[last].FreeBlocks-1 {
				t.Fatalf("last group free blocks %d -> %d", pre.Group[last].FreeBlocks, after.Group[last].FreeBlocks)
			}
			bitmap := qaSparseBitmap(t, device.data, after, last)
			if !qaSparseBit(bitmap, 0) {
				t.Fatal("last group block 0 bit not allocated")
			}
			for bit := pre.groupBlocks(last); bit < pre.BlockSize*8; bit++ {
				if !qaSparseBit(bitmap, bit) {
					t.Fatalf("last group padding bit %d clear", bit)
				}
			}
			qaSparseChecksums(t, device.data)
			qaSparseBackupsUnchanged(t, original, device.data)
			qaSparseFree(t, fs, block, 1)
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			again, _, err := qaSparseAlloc(t, fs, start, 1)
			if err != nil || again != start {
				t.Fatalf("last group reuse = (%d,%v), want %d", again, err, start)
			}
			qaSparseFree(t, fs, again, 1)
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestQASparseSuper2NonSparseReservesEveryGroup(t *testing.T) {
	for _, name := range []string{"nonsparse", "nonsparse-gdt"} {
		name := name
		t.Run(name, func(t *testing.T) {
			original := fixture(t, name).data
			pre := qaSparseLoad(t, original)
			fs, device := scratch(t, name)
			for group := 1; group < pre.Groups; group++ {
				if !qaSparseHasSuper(pre, uint64(group)) {
					t.Fatalf("nonsparse group %d has no super", group)
				}
				start, end, ok := qaSparseSpan(pre, group)
				if !ok {
					t.Fatalf("nonsparse group %d span does not fit", group)
				}
				bitmap := qaSparseBitmapBits(t, original, pre, group)
				wantRel, found := qaSparseFirstFreeRel(bitmap, 0, pre.groupBlocks(group))
				if !found {
					t.Fatalf("nonsparse group %d has no free block", group)
				}
				if wantRel < end-start {
					t.Fatalf("nonsparse group %d first free bit %d lies inside its span [%d,%d)", group, wantRel, start, end)
				}
				block, run, err := qaSparseAlloc(t, fs, start, 1)
				if err != nil || run != 1 || block != start+wantRel {
					t.Fatalf("nonsparse group %d allocation from start = (%d,%d,%v), want (%d,1,nil)", group, block, run, err, start+wantRel)
				}
				qaSparseFree(t, fs, block, 1)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
			qaSparseBackupsUnchanged(t, original, device.data)
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestQASparseSuper2LazyFirstUse4096(t *testing.T) {
	for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
		name := name
		t.Run(name, func(t *testing.T) {
			original := fixture(t, name).data
			pre := qaSparseLoad(t, original)
			group := -1
			for index, desc := range pre.Group {
				if desc.Flags&groupBlockUninit != 0 && desc.FreeBlocks == 4096 {
					group = index
					break
				}
			}
			if group < 0 {
				t.Fatal("fixture has no lazy 4096-block BLOCK_UNINIT group")
			}
			fs, device := scratch(t, name)
			start := pre.groupStart(group)
			block, run, err := qaSparseAlloc(t, fs, start, 1)
			if err != nil || run != 1 || block != start {
				t.Fatalf("first allocation in lazy group %d = (%d,%d,%v), want (%d,1,nil)", group, block, run, err, start)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			after := qaSparseLoad(t, device.data)
			got := after.Group[group]
			if got.Flags&groupBlockUninit != 0 {
				t.Fatalf("group %d still BLOCK_UNINIT after first allocation", group)
			}
			if got.FreeBlocks != 4095 {
				t.Fatalf("group %d free blocks %d, want 4095", group, got.FreeBlocks)
			}
			bitmap := qaSparseBitmap(t, device.data, after, group)
			if !qaSparseBit(bitmap, 0) {
				t.Fatal("first data block bit not set in lazy group bitmap")
			}
			for bit := uint64(4096); bit < pre.BlockSize*8; bit++ {
				if !qaSparseBit(bitmap, bit) {
					t.Fatalf("lazy group padding bit %d clear", bit)
				}
			}
			for index, originalDesc := range pre.Group {
				if index == group || originalDesc.Flags&groupBlockUninit == 0 {
					continue
				}
				if after.Group[index].Flags != originalDesc.Flags || after.Group[index].FreeBlocks != originalDesc.FreeBlocks {
					t.Fatalf("unrelated lazy group %d changed: %+v -> %+v", index, originalDesc, after.Group[index])
				}
			}
			qaSparseChecksums(t, device.data)
			qaSparseBackupsUnchanged(t, original, device.data)
			qaSparseFree(t, fs, block, 1)
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			again, _, err := qaSparseAlloc(t, fs, start, 1)
			if err != nil || again != start {
				t.Fatalf("lazy group reuse = (%d,%v), want %d", again, err, start)
			}
			qaSparseFree(t, fs, again, 1)
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestQASparseSuper2SyntheticBlockUninitBackupGroup(t *testing.T) {
	for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
		name := name
		t.Run(name, func(t *testing.T) {
			data := qaSparseCopy(fixture(t, name).data)
			image := qaSparseLoad(t, data)
			group := 1
			desc := image.Group[group]
			if !qaSparseHasSuper(image, uint64(group)) {
				t.Fatal("group 1 is not a backup group")
			}
			start, end, ok := qaSparseSpan(image, group)
			if !ok {
				t.Fatal("group 1 span does not fit")
			}
			spanLen := end - start
			foreign := qaSparseMetadataBlocksInGroup(image, group, start, start+image.groupBlocks(group))
			wantFree := image.groupBlocks(group) - spanLen - uint64(foreign)
			raw, err := image.descriptorRaw(data, group)
			if err != nil {
				t.Fatal(err)
			}
			qaSparsePutU16(raw, 0x12, desc.Flags|groupBlockUninit)
			qaSparsePutU16(raw, 0xC, uint16(wantFree))
			if image.DescriptorSize >= 64 {
				qaSparsePutU16(raw, 0x2C, uint16(wantFree>>16))
			}
			qaSparseResealDescriptor(t, data, group)
			device := &scratchDevice{data: data}
			fs, err := mountScratch(device, testClock())
			if err != nil {
				t.Fatalf("synthetic BLOCK_UNINIT backup group mount: %v", err)
			}
			block, run, err := qaSparseAlloc(t, fs, start+1, 1)
			if err != nil {
				t.Fatalf("first allocation initializing backup group %d: %v", group, err)
			}
			if run != 1 || block < end {
				t.Fatalf("initializing backup group allocated block=%d run=%d, want block >= span end %d", block, run, end)
			}
			if qaSparseMetadataBlock(image, block) {
				t.Fatalf("initialized backup group returned metadata block %d", block)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			after := qaSparseLoad(t, device.data)
			got := after.Group[group]
			if got.Flags&groupBlockUninit != 0 {
				t.Fatalf("backup group %d still BLOCK_UNINIT after init", group)
			}
			if got.FreeBlocks != uint32(wantFree-1) {
				t.Fatalf("backup group %d free blocks %d, want %d", group, got.FreeBlocks, wantFree-1)
			}
			bitmap := qaSparseBitmap(t, device.data, after, group)
			for bit := uint64(0); bit < spanLen; bit++ {
				if !qaSparseBit(bitmap, bit) {
					t.Fatalf("initialized backup group bit %d for reserved span is clear", bit)
				}
			}
			if !qaSparseBit(bitmap, block-start) {
				t.Fatalf("allocated block %d bit clear after init", block)
			}
			qaSparseChecksums(t, device.data)
			qaSparseBackupsUnchanged(t, fixture(t, name).data, device.data)
			qaSparseFree(t, fs, block, 1)
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestQASparseSuper2AllocationPressureBackupGroups(t *testing.T) {
	type target struct {
		name  string
		group func(t *testing.T, image *qaSparseImage) int
	}
	lastBackup := func(t *testing.T, image *qaSparseImage) int { return int(image.BackupGroups[1]) }
	targets := []target{
		{"sparse-super2", func(*testing.T, *qaSparseImage) int { return 1 }},
		{"sparse-super2", func(*testing.T, *qaSparseImage) int { return 7 }},
		{"sparse-super2-gdt", func(*testing.T, *qaSparseImage) int { return 1 }},
		{"sparse2-two-diff", lastBackup},
		{"sparse2-two-diff-gdt", lastBackup},
		{"sparse2-flex", func(t *testing.T, image *qaSparseImage) int { return qaSparseBackupGroupWithForeignMetadata(t, image) }},
	}
	for _, tc := range targets {
		tc := tc
		t.Run(fmt.Sprintf("%s/group-selector", tc.name), func(t *testing.T) {
			original := fixture(t, tc.name).data
			pre := qaSparseLoad(t, original)
			group := tc.group(t, pre)
			start, end, ok := qaSparseSpan(pre, group)
			if !ok {
				t.Fatalf("group %d span does not fit", group)
			}
			spanLen := end - start
			fs, device := scratch(t, tc.name)
			block, run, err := qaSparseAlloc(t, fs, start+1, pre.BlocksPerGroup)
			if err != nil || run == 0 {
				t.Fatalf("pressure allocation in backup group %d: block=%d run=%d err=%v", group, block, run, err)
			}
			if block < end || block >= start+pre.groupBlocks(group) {
				t.Fatalf("allocated %d outside group %d after its span [%d,%d)", block, group, start, end)
			}
			if block+run > start+pre.groupBlocks(group) {
				t.Fatalf("run [%d,%d) crosses group %d end", block, block+run, group)
			}
			for at := block; at < block+run; at++ {
				if at >= start && at < end {
					t.Fatalf("pressure run allocated reserved span block %d", at)
				}
				if qaSparseMetadataBlock(pre, at) {
					t.Fatalf("pressure run allocated metadata block %d", at)
				}
			}
			bitmap := qaSparseBitmapBits(t, original, pre, group)
			rel := block - start
			for bit := rel; bit < rel+run; bit++ {
				if qaSparseBit(bitmap, bit) {
					t.Fatalf("pressure run bit %d was already allocated before allocation", bit)
				}
			}
			if rel > spanLen {
				for bit := spanLen; bit < rel; bit++ {
					if !qaSparseBit(bitmap, bit) {
						t.Fatalf("pressure run skipped unallocated bit %d before returned block", bit)
					}
				}
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			after := qaSparseLoad(t, device.data)
			if after.Group[group].FreeBlocks != pre.Group[group].FreeBlocks-uint32(run) {
				t.Fatalf("group %d free blocks %d -> %d, want -%d", group, pre.Group[group].FreeBlocks, after.Group[group].FreeBlocks, run)
			}
			qaSparseChecksums(t, device.data)
			qaSparseBackupsUnchanged(t, original, device.data)
			qaSparseFree(t, fs, block, run)
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			restored := qaSparseLoad(t, device.data)
			if restored.Group[group].FreeBlocks != pre.Group[group].FreeBlocks {
				t.Fatalf("group %d free blocks not restored after pressure free", group)
			}
			again, againRun, err := qaSparseAlloc(t, fs, start+1, pre.BlocksPerGroup)
			if err != nil || again != block || againRun != run {
				t.Fatalf("pressure reuse = (%d,%d,%v), want (%d,%d,nil)", again, againRun, err, block, run)
			}
			qaSparseFree(t, fs, again, againRun)
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestQASparseSuper2FlexForeignMetadataProtected(t *testing.T) {
	original := fixture(t, "sparse2-flex").data
	image := qaSparseLoad(t, original)
	group := qaSparseBackupGroupWithForeignMetadata(t, image)
	start, end, ok := qaSparseSpan(image, group)
	if !ok {
		t.Fatal("flex backup group span does not fit")
	}
	var foreignBlock uint64
	for block := uint64(0); block < image.groupBlocks(group); block++ {
		physical := start + block
		if physical >= end && qaSparseMetadataBlock(image, physical) {
			foreignBlock = block
			break
		}
	}
	if foreignBlock == 0 {
		t.Fatal("no foreign metadata block outside the flex backup span")
	}
	bitmap := qaSparseBitmapBits(t, original, image, group)
	replacement, found := qaSparseFirstFreeRel(bitmap, end-start, image.groupBlocks(group))
	if !found {
		t.Fatal("no free block to balance the crafted foreign-metadata bitmap")
	}
	data := qaSparseCopy(original)
	qaSparseSwapBlockBitmapBits(t, data, group, foreignBlock, replacement)
	qaSparseExpectWritableRefusal(t, data, "protected metadata block marked free")
}

func TestQASparseSuper2BothBitsAndReservedGDTAllocation(t *testing.T) {
	for _, name := range []string{"sparse2-both", "sparse2-both-gdt"} {
		name := name
		t.Run(name, func(t *testing.T) {
			original := fixture(t, name).data
			pre := qaSparseLoad(t, original)
			if pre.Compat&compatSparseSuper2 == 0 || pre.ROCompat&roCompatSparseSuper == 0 {
				t.Fatal("fixture does not carry both sparse bits")
			}
			if pre.ReservedGDT == 0 {
				t.Fatal("sparse2-both must exercise nonzero ReservedGDTBlocks")
			}
			for _, group := range []int{1, pre.Groups - 1} {
				if !qaSparseHasSuper(pre, uint64(group)) {
					t.Fatalf("expected backup group %d missing", group)
				}
				start, end, ok := qaSparseSpan(pre, group)
				if !ok {
					t.Fatalf("group %d span does not fit", group)
				}
				spanLen := end - start
				if spanLen != 1+pre.DescBlocks+pre.ReservedGDT {
					t.Fatalf("group %d span length %d != 1+%d+%d", group, spanLen, pre.DescBlocks, pre.ReservedGDT)
				}
				bitmap := qaSparseBitmapBits(t, original, pre, group)
				wantRel, found := qaSparseFirstFreeRel(bitmap, 1, pre.groupBlocks(group))
				if !found {
					t.Fatalf("group %d has no free block after full span", group)
				}
				if wantRel < spanLen {
					t.Fatalf("group %d free bit %d inside span length %d", group, wantRel, spanLen)
				}
				fs, device := scratch(t, name)
				block, run, err := qaSparseAlloc(t, fs, start+1, 1)
				if err != nil || run != 1 || block != start+wantRel {
					t.Fatalf("group %d allocation inside span = (%d,%d,%v), want (%d,1,nil)", group, block, run, err, start+wantRel)
				}
				if block < end {
					t.Fatalf("group %d allocated reserved GDT block %d", group, block)
				}
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				qaSparseChecksums(t, device.data)
				qaSparseBackupsUnchanged(t, original, device.data)
				qaSparseFree(t, fs, block, 1)
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				if err := fs.Unmount(); err != nil {
					t.Fatal(err)
				}
				qaSparseStateClean(t, device.data)
			}
			// Classic-only groups stay unreserved under sparse_super2 precedence.
			foundClassicOnly := false
			for group := 1; group < pre.Groups; group++ {
				if !qaSparseClassicSuper(uint64(group)) || qaSparseHasSuper(pre, uint64(group)) {
					continue
				}
				foundClassicOnly = true
			}
			if !foundClassicOnly {
				t.Fatal("both-bits fixture has no classic-reserved group that sparse_super2 leaves unreserved")
			}
		})
	}
}
