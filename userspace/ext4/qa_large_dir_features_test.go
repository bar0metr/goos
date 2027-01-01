package ext4

import (
	"strings"
	"testing"
)

func TestQALargeDirNegotiationTable(t *testing.T) {
	base := qaSparseBaseFeatures()
	withG := base
	withG.ROCompat |= roCompatGDTCsum
	withM := base
	withM.ROCompat |= roCompatMetadataCsum
	withSeed := withM
	withSeed.Incompat |= incompatCsumSeed
	withSparse2 := withM
	withSparse2.Compat |= compatSparseSuper2
	withOrphan := withM
	withOrphan.Compat |= compatOrphanFile
	withBoth := withM
	withBoth.ROCompat |= roCompatGDTCsum
	gdtSeed := withG
	gdtSeed.Incompat |= incompatCsumSeed
	withLarge := func(set FeatureSet) FeatureSet {
		set.Incompat |= incompatLargeDir
		return set
	}
	cases := []struct {
		name  string
		set   FeatureSet
		want  Support
		exact string
	}{
		{"metadata+large_dir", withLarge(withM), ReadWrite, ""},
		{"gdt+large_dir", withLarge(withG), ReadWrite, ""},
		{"metadata+seed+large_dir", withLarge(withSeed), ReadWrite, ""},
		{"sparse2+metadata+large_dir", withLarge(withSparse2), ReadWrite, ""},
		{"orphan+metadata+large_dir", withLarge(withOrphan), ReadWrite, ""},
		{"metadata+large_dir_absent", withM, ReadWrite, ""},
		{"gdt+large_dir_absent", withG, ReadWrite, ""},
		{"both-checksum+large_dir", withLarge(withBoth), ReadOnly, "metadata_csum"},
		{"no-checksum+large_dir", withLarge(base), ReadOnly, ""},
		{"gdt+seed+large_dir", withLarge(gdtSeed), ReadOnly, "metadata_csum_seed"},
		{"mmp+large_dir", func() FeatureSet {
			set := withLarge(withM)
			set.Incompat |= incompatMMP
			return set
		}(), Reject, "mmp"},
		{"unknown+large_dir", func() FeatureSet {
			set := withLarge(withM)
			set.Incompat |= 0x80000000
			return set
		}(), Reject, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Negotiate(tc.set)
			if got.Support != tc.want {
				t.Fatalf("Negotiate = %v (%s), want %v", got.Support, got.Reason, tc.want)
			}
			if tc.exact != "" && !strings.Contains(got.Reason, tc.exact) {
				t.Fatalf("reason %q does not name %q", got.Reason, tc.exact)
			}
			if tc.want != ReadWrite && got.Reason == "" {
				t.Fatal("non-writable decision has no reason")
			}
			if tc.want == ReadWrite && strings.Contains(got.Reason, "large_dir") {
				t.Fatalf("writable volume still names large_dir as limiting: %q", got.Reason)
			}
		})
	}
	// The feature matrix row itself is promoted, with a description that
	// states the bit is required/never auto-enabled and the <4 GiB cap.
	found := false
	for _, feature := range Features {
		if feature.Name != "large_dir" {
			continue
		}
		found = true
		if feature.Support != ReadWrite {
			t.Fatalf("Features large_dir support = %v, want ReadWrite", feature.Support)
		}
		note := strings.ToLower(feature.Note)
		if !strings.Contains(note, "large_dir") && !strings.Contains(note, "auto") && !strings.Contains(note, "required") {
			t.Fatalf("Features large_dir note lacks enable/required statement: %q", feature.Note)
		}
		if !strings.Contains(note, "4") && !strings.Contains(note, "gib") && !strings.Contains(note, "cap") {
			t.Fatalf("Features large_dir note lacks the <4 GiB cap statement: %q", feature.Note)
		}
	}
	if !found {
		t.Fatal("Features has no large_dir row")
	}
}

func TestQALargeDirDoesNotEnableFeature(t *testing.T) {
	fs, device := scratch(t, "canonical")
	sb := func() uint32 { return le32(device.data[superblockOffset+0x60:], 0) }
	if sb()&incompatLargeDir != 0 {
		t.Fatal("canonical unexpectedly has large_dir")
	}
	dir := ok(fs.Mkdir(root(t, fs), []byte("qa-large"), 0o755, 0, 0))
	for i := 0; i < 700; i++ {
		if _, err := fs.Create(ok(fs.Inode(dir.Number)), []byte(qaLdName(i)), ModeRegular|0o644, 0, 0); err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		got := ok(fs.Inode(dir.Number))
		if !fs.isIndexed(got) && i >= 600 {
			t.Fatalf("directory is still linear after %d names", i+1)
		}
	}
	syncCheck(t, fs, device)
	if sb()&incompatLargeDir != 0 {
		t.Fatal("writer set large_dir on a volume that did not have it")
	}
	// Rejecting the ordinary depth limit must not upgrade the feature
	// either; the synthetic depth-1 root-full case is covered separately,
	// and a raw superblock check here catches whole-volume side effects.
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	if sb()&incompatLargeDir != 0 {
		t.Fatal("clean unmount set large_dir")
	}
}

func qaLdName(i int) string {
	return "name-" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('a'+(i/676)%26))
}

func TestQALargeDirMaxDirBlocksCap(t *testing.T) {
	base := fixture(t, "canonical")
	fs, err := mountScratch(&scratchDevice{data: append([]byte(nil), base.data...)}, testClock())
	if err != nil {
		t.Fatalf("ordinary mount: %v", err)
	}
	if got, want := fs.maxDirBlocks(), (uint64(1)<<31)/uint64(fs.blockSize)-1; got != want {
		t.Fatalf("ordinary maxDirBlocks = %d, want %d", got, want)
	}
	raw := append([]byte(nil), base.data...)
	qaLdSetSuperblockFields(raw, incompatLargeDir, nil, false)
	fsLarge, err := mountScratch(&scratchDevice{data: raw}, testClock())
	if err != nil {
		t.Fatalf("large_dir mount: %v", err)
	}
	if got, want := fsLarge.maxDirBlocks(), (uint64(1)<<32)/uint64(fsLarge.blockSize)-1; got != want {
		t.Fatalf("large_dir maxDirBlocks = %d, want %d", got, want)
	}
	if fsLarge.maxDirBlocks() <= fs.maxDirBlocks() {
		t.Fatalf("large_dir cap %d did not grow beyond ordinary cap %d", fsLarge.maxDirBlocks(), fs.maxDirBlocks())
	}
}

// TestQALargeDirGrowDirMaxBlocksBoundary drives production growDir with an
// inode copy already at the largest supported directory size. The size gate
// must return KindNoSpace before resolving an extent goal, allocating a
// block, staging zeroes or touching counters, on both checksum profiles and
// on both ordinary and large_dir limits, without constructing huge images.
func TestQALargeDirGrowDirMaxBlocksBoundary(t *testing.T) {
	for _, tc := range []struct {
		name     string
		base     string
		largeDir bool
		ceiling  uint64
	}{
		{"ordinary-metadata_csum", "canonical", false, uint64(1) << 31},
		{"ordinary-crc16", "legacy", false, uint64(1) << 31},
		{"large_dir-metadata_csum", "canonical", true, uint64(1) << 32},
		{"large_dir-crc16", "legacy", true, uint64(1) << 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := append([]byte(nil), fixture(t, tc.base).data...)
			if tc.largeDir {
				qaLdSetSuperblockFields(raw, incompatLargeDir, nil, false)
			}
			device := &scratchDevice{data: raw}
			fs, err := mountScratch(device, testClock())
			if err != nil {
				t.Fatalf("mount %s: %v", tc.name, err)
			}
			blockSize := uint64(fs.blockSize)
			wantBlocks := tc.ceiling/blockSize - 1
			if got := fs.maxDirBlocks(); got != wantBlocks {
				t.Fatalf("%s: maxDirBlocks=%d, want %d", tc.name, got, wantBlocks)
			}
			if got := fs.sb.Features.Incompat&incompatLargeDir != 0; got != tc.largeDir {
				t.Fatalf("%s: large_dir feature=%v, want %v", tc.name, got, tc.largeDir)
			}
			dir := root(t, fs)
			original := *dir
			blocked := *dir
			blocked.Size = wantBlocks * blockSize
			blocked.Blocks512 = wantBlocks * (blockSize / 512)
			writesBefore := device.writes
			infoBefore := fs.Info()
			stateBefore := fs.State()
			got, data, err := fs.growDir(&blocked)
			wantKind(t, err, KindNoSpace)
			if got != 0 || data != nil {
				t.Fatalf("%s: growDir returned logical=%d data=%v with %v", tc.name, got, data, err)
			}
			if blocked.Size != wantBlocks*blockSize || blocked.Blocks512 != wantBlocks*(blockSize/512) {
				t.Fatalf("%s: refused growDir changed copied inode size=%d blocks512=%d",
					tc.name, blocked.Size, blocked.Blocks512)
			}
			if dir.Size != original.Size || dir.Blocks512 != original.Blocks512 {
				t.Fatalf("%s: refused growDir changed the mounted inode", tc.name)
			}
			if device.writes != writesBefore {
				t.Fatalf("%s: refused growDir performed %d device writes", tc.name, device.writes-writesBefore)
			}
			if fs.State() != stateBefore || fs.State() != StateReadyRW {
				t.Fatalf("%s: refused growDir changed state %v -> %v", tc.name, stateBefore, fs.State())
			}
			infoAfter := fs.Info()
			if infoAfter.FreeBlocks != infoBefore.FreeBlocks || infoAfter.FreeInodes != infoBefore.FreeInodes {
				t.Fatalf("%s: refused growDir changed free blocks/inodes %d/%d -> %d/%d",
					tc.name, infoBefore.FreeBlocks, infoBefore.FreeInodes, infoAfter.FreeBlocks, infoAfter.FreeInodes)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatalf("%s: unmount after boundary refusal: %v", tc.name, err)
			}
		})
	}
}
