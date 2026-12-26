package ext4

import (
	"bytes"
	"strings"
	"testing"
)

func qaSparseBaseFeatures() FeatureSet {
	return FeatureSet{
		Compat:   compatHasJournal | compatExtAttr | compatResizeInode | compatDirIndex,
		Incompat: incompatFiletype | incompatExtents | incompatFlexBG,
		ROCompat: roCompatSparseSuper | roCompatLargeFile | roCompatHugeFile | roCompatDirNlink | roCompatExtraIsize,
	}
}

// TestQASparseSuper2FixtureManifest checks every committed M8c fixture
// against the independent raw oracle: feature profile, slots, placement,
// spans, backup copies, guard bits and checksums.
func TestQASparseSuper2FixtureManifest(t *testing.T) {
	for _, name := range qaSparseFixtureNames {
		name := name
		t.Run(name, func(t *testing.T) {
			data := fixture(t, name).data
			image := qaSparseLoad(t, data)
			gdt := qaSparseIsGDT(name)
			if gdt {
				if qaSparseHasGDTCsum(image) == false || qaSparseHasMetadataCsum(image) {
					t.Fatalf("expected the GDT_CSUM-only profile, ro_compat=%#x", image.ROCompat)
				}
				if image.ROCompat&roCompatGDTCsum == 0 {
					t.Fatal("uninit_bg bit is missing")
				}
			} else {
				if qaSparseHasMetadataCsum(image) == false || qaSparseHasGDTCsum(image) {
					t.Fatalf("expected the CRC32C metadata_csum profile, ro_compat=%#x", image.ROCompat)
				}
			}
			if image.FeaturesMissingRequired() {
				t.Fatalf("fixture lacks has_journal/extent/filetype: compat=%#x incompat=%#x", image.Compat, image.Incompat)
			}
			sparse2 := image.Compat&compatSparseSuper2 != 0
			switch {
			case strings.HasPrefix(name, "nonsparse"):
				if sparse2 || image.ROCompat&roCompatSparseSuper != 0 {
					t.Fatalf("nonsparse control has a sparse bit: compat=%#x ro_compat=%#x", image.Compat, image.ROCompat)
				}
			case strings.HasPrefix(name, "sparse"):
				if !sparse2 {
					t.Fatal("sparse_super2 bit is missing")
				}
			}
			if name == "sparse2-both" || name == "sparse2-both-gdt" {
				if image.ROCompat&roCompatSparseSuper == 0 {
					t.Fatal("sparse2-both fixture lacks the classic sparse_super bit")
				}
				if image.Compat&compatResizeInode != 0 && image.ReservedGDT == 0 {
					t.Fatal("sparse2-both has resize_inode but ReservedGDTBlocks is zero")
				}
			}
			if name == "sparse2-orphan" && image.Compat&compatOrphanFile == 0 {
				t.Fatal("sparse2-orphan lacks orphan_file")
			}
			if sparse2 {
				want, ok := qaSparseExpectedSlots(t, name, image.Groups)
				if !ok {
					t.Fatal("sparse2 fixture without expected slots")
				}
				if image.BackupGroups != want {
					t.Fatalf("raw s_backup_bgs = %v, want %v (groups=%d)", image.BackupGroups, want, image.Groups)
				}
			}
			// Independent placement decision for every group.
			superGroups := 0
			for group := 0; group < image.Groups; group++ {
				has := qaSparseHasSuper(image, uint64(group))
				switch {
				case sparse2 && group > 0:
					want := uint64(image.BackupGroups[0]) == uint64(group) || uint64(image.BackupGroups[1]) == uint64(group)
					if has != want {
						t.Fatalf("group %d: placement=%v, sparse_super2 slots say %v", group, has, want)
					}
				case !sparse2:
					if !has {
						t.Fatalf("nonsparse group %d does not carry the every-group copy", group)
					}
				}
				if !has {
					start := image.groupStart(group)
					raw, err := image.blockBytes(data, start)
					if err != nil {
						t.Fatal(err)
					}
					if qaSparseU16(raw, 0x38) == superMagic {
						t.Fatalf("group %d has no copy by the explicit slots but carries ext4 superblock magic at block %d", group, start)
					}
					continue
				}
				superGroups++
				start, end, ok := qaSparseSpan(image, group)
				if !ok {
					t.Fatalf("group %d reserved span does not fit (groups=%d desc=%d descBlocks=%d rgdt=%d)", group, image.Groups, image.DescriptorSize, image.DescBlocks, image.ReservedGDT)
				}
				if start != image.groupStart(group) {
					t.Fatalf("group %d span starts at %d, want %d", group, start, image.groupStart(group))
				}
				for block := start; block < end; block++ {
					if qaSparseMetadataBlock(image, block) {
						t.Fatalf("group %d metadata block %d overlaps its reserved span [%d,%d)", group, block, start, end)
					}
				}
				if group > 0 {
					raw, err := image.blockBytes(data, start)
					if err != nil {
						t.Fatal(err)
					}
					sb := raw[:superblockSize]
					if qaSparseU16(sb, 0x38) != superMagic {
						t.Fatalf("group %d expected backup superblock at block %d has no ext4 magic", group, start)
					}
					if got := qaSparseU16(sb, 0x5A); got != uint16(group) {
						t.Fatalf("group %d backup superblock s_block_group_nr=%d", group, got)
					}
					if got := [2]uint32{qaSparseU32(sb, 0x24C), qaSparseU32(sb, 0x250)}; got != image.BackupGroups {
						t.Fatalf("group %d backup superblock slots=%v, primary says %v", group, got, image.BackupGroups)
					}
					if !bytes.Equal(sb[0x68:0x78], data[superblockOffset+0x68:superblockOffset+0x78]) {
						t.Fatalf("group %d backup superblock UUID differs from primary", group)
					}
					primaryGDT := data[image.GDTStart*image.BlockSize : (image.GDTStart+image.DescBlocks)*image.BlockSize]
					backupGDT := data[(start+1)*image.BlockSize : (start+1+image.DescBlocks)*image.BlockSize]
					if !bytes.Equal(primaryGDT, backupGDT) {
						t.Fatalf("group %d backup descriptor copy at block %d differs from the mkfs primary GDT", group, start+1)
					}
				}
				desc := image.Group[group]
				if desc.Flags&groupBlockUninit == 0 {
					bitmap := qaSparseBitmap(t, data, image, group)
					for bit := uint64(0); bit < end-start; bit++ {
						if !qaSparseBit(bitmap, bit) {
							t.Fatalf("group %d reserved block %d bitmap bit is clear", group, start+bit)
						}
					}
					count := image.groupBlocks(group)
					for bit := count; bit < image.BlockSize*8; bit++ {
						if !qaSparseBit(bitmap, bit) {
							t.Fatalf("group %d block bitmap padding bit %d is clear", group, bit)
						}
					}
				}
			}
			if !sparse2 && superGroups != image.Groups {
				t.Fatalf("nonsparse copies in %d groups, want all %d", superGroups, image.Groups)
			}
			if name == "sparse2-two-diff" || name == "sparse2-two-diff-gdt" {
				last := image.Groups - 1
				if !qaSparseHasSuper(image, uint64(last)) {
					t.Fatalf("last group %d is not the explicit terminal backup", last)
				}
				if qaSparseClassicSuper(uint64(last)) {
					t.Fatalf("last group %d is in the classic sparse set; fixture does not differ from classic", last)
				}
				if blocks := image.groupBlocks(last); blocks == 0 || blocks >= image.BlocksPerGroup {
					t.Fatalf("terminal backup group is not partial: %d blocks", blocks)
				}
				if _, _, ok := qaSparseSpan(image, last); !ok {
					t.Fatal("terminal partial backup span does not fit")
				}
			}
			if name == "sparse2-flex" {
				found := false
				for group := 1; group < image.Groups && !found; group++ {
					if !qaSparseHasSuper(image, uint64(group)) {
						continue
					}
					first, last, ok := qaSparseSpan(image, group)
					if !ok {
						t.Fatalf("flex backup group %d span does not fit", group)
					}
					for block := uint64(0); block < image.groupBlocks(group); block++ {
						physical := image.groupStart(group) + block
						if physical >= first && physical < last {
							continue
						}
						if qaSparseMetadataBlock(image, physical) {
							bitmap := qaSparseBitmap(t, data, image, group)
							if image.Group[group].Flags&groupBlockUninit == 0 && !qaSparseBit(bitmap, block) {
								t.Fatalf("flex backup group %d foreign metadata block %d is marked free in its bitmap", group, physical)
							}
							found = true
							break
						}
					}
				}
				if !found {
					t.Fatal("sparse2-flex has no foreign flex metadata inside a backup group")
				}
			}
			qaSparseChecksums(t, data)
		})
	}
}

func (image *qaSparseImage) FeaturesMissingRequired() bool {
	return image.Compat&compatHasJournal == 0 ||
		image.Incompat&incompatExtents == 0 ||
		image.Incompat&incompatFiletype == 0
}

func TestQASparseSuper2NegotiationTable(t *testing.T) {
	base := qaSparseBaseFeatures()
	withoutSparseSuper := base
	withoutSparseSuper.ROCompat &^= roCompatSparseSuper
	withG := base
	withG.ROCompat |= roCompatGDTCsum
	withM := base
	withM.ROCompat |= roCompatMetadataCsum
	withBothCsum := withM
	withBothCsum.ROCompat |= roCompatGDTCsum

	type testCase struct {
		name  string
		set   FeatureSet
		want  Support
		exact string
	}
	addSparse2 := func(set FeatureSet) FeatureSet {
		set.Compat |= compatSparseSuper2
		return set
	}
	cases := []testCase{
		{"metadata+sparse2", addSparse2(withM), ReadWrite, ""},
		{"gdt+sparse2", addSparse2(withG), ReadWrite, ""},
		{"metadata+seed+sparse2", addSparse2(func() FeatureSet {
			set := withM
			set.Incompat |= incompatCsumSeed
			return set
		}()), ReadWrite, ""},
		{"both-sparse-bits-metadata", addSparse2(withM), ReadWrite, ""},
		{"both-sparse-bits-gdt", addSparse2(withG), ReadWrite, ""},
		{"sparse2-only-metadata", addSparse2(withoutSparseSuperWith(withM)), ReadWrite, ""},
		{"sparse2-only-gdt", addSparse2(withoutSparseSuperWith(withG)), ReadWrite, ""},
		{"no-sparse-bits-metadata", withM, ReadWrite, ""},
		{"no-sparse-bits-gdt", withG, ReadWrite, ""},
		{"sparse2-no-checksum", addSparse2(withoutSparseSuperWith(withoutSparseSuper)), ReadOnly, ""},
		{"sparse2-both-checksum-bits", addSparse2(withBothCsum), ReadOnly, "metadata_csum"},
		{"sparse2-seed-without-metadata", addSparse2(func() FeatureSet {
			set := withG
			set.Incompat |= incompatCsumSeed
			return set
		}()), ReadOnly, "metadata_csum_seed"},
		{"sparse2-large-dir", addSparse2(func() FeatureSet {
			set := withM
			set.Incompat |= incompatLargeDir
			return set
		}()), ReadOnly, "large_dir"},
		{"sparse2-quota", addSparse2(func() FeatureSet {
			set := withM
			set.ROCompat |= roCompatQuota
			return set
		}()), ReadOnly, "quota"},
		{"sparse2-fast-commit", addSparse2(func() FeatureSet {
			set := withM
			set.Compat |= compatFastCommit
			return set
		}()), ReadOnly, "fast_commit"},
		{"sparse2-mmp", addSparse2(func() FeatureSet {
			set := withM
			set.Incompat |= incompatMMP
			return set
		}()), Reject, "mmp"},
		{"sparse2-meta-bg", addSparse2(func() FeatureSet {
			set := withM
			set.Incompat |= incompatMetaBG
			return set
		}()), Reject, "meta_bg"},
		{"sparse2-encrypt", addSparse2(func() FeatureSet {
			set := withM
			set.Incompat |= incompatEncrypt
			return set
		}()), Reject, "encrypt"},
		{"sparse2-bigalloc", addSparse2(func() FeatureSet {
			set := withM
			set.ROCompat |= roCompatBigalloc
			return set
		}()), Reject, "bigalloc"},
	}
	for _, drop := range []struct {
		name string
		edit func(*FeatureSet)
	}{
		{"no-journal", func(s *FeatureSet) { s.Compat &^= compatHasJournal }},
		{"no-extent", func(s *FeatureSet) { s.Incompat &^= incompatExtents }},
		{"no-filetype", func(s *FeatureSet) { s.Incompat &^= incompatFiletype }},
	} {
		for _, profile := range []struct {
			name string
			set  FeatureSet
		}{{"gdt", withG}, {"metadata", withM}} {
			set := profile.set
			drop.edit(&set)
			cases = append(cases, testCase{"sparse2-" + profile.name + "-" + drop.name, addSparse2(set), ReadOnly, ""})
		}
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
		})
	}
	unknown := addSparse2(withM)
	unknown.Incompat |= 0x80000000
	if got := Negotiate(unknown); got.Support != Reject {
		t.Fatalf("sparse2 with unknown incompat bit = %v (%s), want reject", got.Support, got.Reason)
	}
}

func withoutSparseSuperWith(set FeatureSet) FeatureSet {
	set.ROCompat &^= roCompatSparseSuper
	return set
}

func TestQASparseSuper2ReadOnlyNoWrites(t *testing.T) {
	for _, name := range qaSparseFixtureNames {
		name := name
		t.Run(name, func(t *testing.T) {
			data := fixture(t, name).data
			device := &scratchDevice{data: qaSparseCopy(data)}
			fs, err := Mount(device, Options{})
			if err != nil {
				t.Fatalf("read-only mount: %v", err)
			}
			if got := fs.Status().Negotiation.Support; got != ReadWrite {
				t.Fatalf("feature negotiation = %v, want ReadWrite", got)
			}
			if got := volumeManifest(t, fs); name == "sparse-super2" || name == "sparse-super2-gdt" {
				if got != qaSparseManifest("old") {
					t.Fatalf("fixture manifest differs from the pinned baseline:\ngot:\n%swant:\n%s", got, qaSparseManifest("old"))
				}
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			if device.writes != 0 {
				t.Fatalf("read-only mount wrote %d times", device.writes)
			}
			if !bytes.Equal(device.data, data) {
				t.Fatal("read-only mount changed image bytes")
			}
		})
	}
}

func TestQASparseSuper2WritableMounts(t *testing.T) {
	for _, name := range qaSparseFixtureNames {
		name := name
		t.Run(name, func(t *testing.T) {
			data := fixture(t, name).data
			device := &scratchDevice{data: qaSparseCopy(data)}
			fs, err := mountScratch(device, testClock())
			if err != nil {
				t.Fatalf("writable mount: %v", err)
			}
			baseline := volumeManifest(t, fs)
			dir, err := fs.Mkdir(root(t, fs), []byte("qa-write-mount"), 0o755, 0, 0)
			if err != nil {
				t.Fatalf("Mkdir: %v", err)
			}
			file, err := fs.Create(dir, []byte(qaSparsePayloadName), ModeRegular|0o644, 0, 0)
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			payload := []byte("sparse_super2 writable mount payload\n")
			if n, err := fs.WriteFile(file, 0, payload); err != nil || n != len(payload) {
				t.Fatalf("WriteFile = %d, %v; want %d", n, err, len(payload))
			}
			file, err = fs.Inode(file.Number)
			if err != nil {
				t.Fatal(err)
			}
			namex := xattrMustName(t, "user.sparse2")
			if err := fs.XattrSet(file, namex, []byte("sparse2-value"), 0); err != nil {
				t.Fatalf("XattrSet: %v", err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatalf("Sync: %v", err)
			}
			file, err = fs.Inode(file.Number)
			if err != nil {
				t.Fatal(err)
			}
			if got := readAll(t, fs, file); !bytes.Equal(got, payload) {
				t.Fatalf("read back %q, want %q", got, payload)
			}
			if got, err := fs.XattrGet(file, namex); err != nil || !bytes.Equal(got, []byte("sparse2-value")) {
				t.Fatalf("xattr read back = %q, %v", got, err)
			}
			after := volumeManifest(t, fs)
			if after == baseline {
				t.Fatal("mutations did not change the manifest")
			}
			if err := fs.Unmount(); err != nil {
				t.Fatalf("Unmount: %v", err)
			}
			if err := verifyVolume(device); err != nil {
				t.Fatalf("volume accounting after clean unmount: %v", err)
			}
			qaSparseStateClean(t, device.data)
			qaSparseBackupsUnchanged(t, data, device.data)
			roDevice := &scratchDevice{data: qaSparseCopy(device.data)}
			roFS, err := Mount(roDevice, Options{})
			if err != nil {
				t.Fatalf("read-only remount: %v", err)
			}
			if got := volumeManifest(t, roFS); got != after {
				t.Fatalf("read-only remount manifest differs:\ngot:\n%swant:\n%s", got, after)
			}
			remade := resolve(t, roFS, "/qa-write-mount/"+qaSparsePayloadName)
			if got := readAll(t, roFS, remade); !bytes.Equal(got, payload) {
				t.Fatalf("remount payload %q, want %q", got, payload)
			}
			if got, err := roFS.XattrGet(remade, namex); err != nil || !bytes.Equal(got, []byte("sparse2-value")) {
				t.Fatalf("remount xattr %q, %v", got, err)
			}
			if err := roFS.Unmount(); err != nil {
				t.Fatal(err)
			}
			if roDevice.writes != 0 {
				t.Fatalf("read-only remount wrote %d times", roDevice.writes)
			}
		})
	}
}

func TestQASparseSuper2BackupSlotPolicy(t *testing.T) {
	t.Run("reversed-csum", func(t *testing.T) {
		data := qaSparseCopy(fixture(t, "sparse-super2").data)
		qaSparseSetSlots(t, data, [2]uint32{7, 1})
		before := qaSparseCopy(data)
		device := &scratchDevice{data: data}
		fs, err := mountScratch(device, testClock())
		if err != nil {
			t.Fatalf("reversed slots must be accepted: %v", err)
		}
		if got := volumeManifest(t, fs); got != qaSparseManifest("old") {
			t.Fatal("reversed-slot mount tree differs from baseline")
		}
		file, err := fs.Create(root(t, fs), []byte("qa-reversed"), ModeRegular|0o644, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fs.WriteFile(file, 0, []byte("reversed payload\n")); err != nil {
			t.Fatal(err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
		after := qaSparseLoad(t, device.data)
		if after.BackupGroups != [2]uint32{7, 1} {
			t.Fatalf("mount rewrote reversed slots to %v; must preserve raw order", after.BackupGroups)
		}
		qaSparseStateClean(t, device.data)
		qaSparseBackupsUnchanged(t, before, device.data)
		if err := verifyVolume(device); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("reversed-one-backup", func(t *testing.T) {
		for _, name := range []string{"sparse2-one", "sparse2-one-gdt"} {
			t.Run(name, func(t *testing.T) {
				data := qaSparseCopy(fixture(t, name).data)
				image := qaSparseLoad(t, data)
				if image.BackupGroups != [2]uint32{0, 1} {
					t.Fatalf("fixture slots %v, want canonical {0,1}", image.BackupGroups)
				}
				qaSparseSetSlots(t, data, [2]uint32{1, 0})
				before := qaSparseCopy(data)
				device := &scratchDevice{data: data}
				fs, err := mountScratch(device, testClock())
				if err != nil {
					t.Fatalf("reversed one-backup slots must be accepted: %v", err)
				}
				if _, err := fs.Create(root(t, fs), []byte("qa-rev-one"), ModeRegular|0o644, 0, 0); err != nil {
					t.Fatal(err)
				}
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				if err := fs.Unmount(); err != nil {
					t.Fatal(err)
				}
				if got := qaSparseLoad(t, device.data).BackupGroups; got != [2]uint32{1, 0} {
					t.Fatalf("reversed one-backup slots rewritten to %v", got)
				}
				qaSparseStateClean(t, device.data)
				qaSparseBackupsUnchanged(t, before, device.data)
				if err := verifyVolume(device); err != nil {
					t.Fatal(err)
				}
			})
		}
	})
	t.Run("reversed-gdt", func(t *testing.T) {
		data := qaSparseCopy(fixture(t, "sparse-super2-gdt").data)
		qaSparseSetSlots(t, data, [2]uint32{7, 1})
		before := qaSparseCopy(data)
		device := &scratchDevice{data: data}
		fs, err := mountScratch(device, testClock())
		if err != nil {
			t.Fatalf("reversed GDT slots must be accepted: %v", err)
		}
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
		if got := qaSparseLoad(t, device.data).BackupGroups; got != [2]uint32{7, 1} {
			t.Fatalf("reversed GDT slots rewritten to %v", got)
		}
		qaSparseStateClean(t, device.data)
		qaSparseBackupsUnchanged(t, before, device.data)
	})
	t.Run("ignored-without-feature", func(t *testing.T) {
		for _, name := range []string{"uninit-control", "uninit-nonflex"} {
			t.Run(name, func(t *testing.T) {
				data := qaSparseCopy(fixture(t, name).data)
				image := qaSparseLoad(t, data)
				if image.Compat&compatSparseSuper2 != 0 {
					t.Fatal("classic control unexpectedly carries sparse_super2")
				}
				qaSparseSetSlots(t, data, [2]uint32{1, 1})
				before := qaSparseCopy(data)
				device := &scratchDevice{data: data}
				fs, err := mountScratch(device, testClock())
				if err != nil {
					t.Fatalf("stale slots without sparse_super2 must be ignored: %v", err)
				}
				if _, err := fs.Create(root(t, fs), []byte("qa-classic"), ModeRegular|0o644, 0, 0); err != nil {
					t.Fatal(err)
				}
				if err := fs.Sync(); err != nil {
					t.Fatal(err)
				}
				if err := fs.Unmount(); err != nil {
					t.Fatal(err)
				}
				if got := qaSparseLoad(t, device.data).BackupGroups; got != [2]uint32{1, 1} {
					t.Fatalf("stale slots without sparse_super2 were rewritten to %v", got)
				}
				qaSparseStateClean(t, device.data)
				qaSparseBackupsUnchanged(t, before, device.data)
				if err := verifyVolume(device); err != nil {
					t.Fatal(err)
				}
			})
		}
	})
}

func qaSparseSetDescriptorU32(t testing.TB, data []byte, group int, offset int, lo, hi uint32) {
	t.Helper()
	image := qaSparseLoad(t, data)
	raw, err := image.descriptorRaw(data, group)
	if err != nil {
		t.Fatal(err)
	}
	qaSparsePutU32(raw, offset, lo)
	if image.DescriptorSize >= 64 && offset == 0 {
		qaSparsePutU32(raw, 0x20, hi)
	}
	qaSparsePutU16(raw, 0x1E, qaSparseDescriptorChecksum(image, group, raw))
}

func TestQASparseSuper2CorruptGeometryRefused(t *testing.T) {
	t.Run("slot-policy", func(t *testing.T) {
		for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
			t.Run(name, func(t *testing.T) {
				base := fixture(t, name).data
				image := qaSparseLoad(t, base)
				groups := uint32(image.Groups)
				cases := []struct {
					name   string
					slots  [2]uint32
					reason string
				}{
					{"out-of-range-second", [2]uint32{1, groups}, "sparse_super2 backup group out of range"},
					{"out-of-range-first", [2]uint32{groups, 0}, "sparse_super2 backup group out of range"},
					{"sentinel", [2]uint32{1, 0xFFFFFFFF}, "sparse_super2 backup group out of range"},
					{"duplicate-nonzero", [2]uint32{1, 1}, "sparse_super2 backup groups are duplicated"},
					{"duplicate-last", [2]uint32{groups - 1, groups - 1}, "sparse_super2 backup groups are duplicated"},
				}
				for _, tc := range cases {
					t.Run(tc.name, func(t *testing.T) {
						data := qaSparseCopy(base)
						qaSparseSetSlots(t, data, tc.slots)
						qaSparseExpectCleanRefusal(t, data, tc.reason)
					})
				}
			})
		}
	})
	t.Run("truncated-final-partial-span", func(t *testing.T) {
		for _, name := range []string{"sparse-super2", "sparse-super2-gdt", "sparse2-both", "sparse2-both-gdt"} {
			t.Run(name, func(t *testing.T) {
				data := qaSparseCopy(fixture(t, name).data)
				image := qaSparseLoad(t, data)
				last := image.Groups - 1
				if !qaSparseHasSuper(image, uint64(last)) {
					t.Fatalf("last group %d is not a backup group", last)
				}
				start, end, ok := qaSparseSpan(image, last)
				if !ok || end-start < 2 {
					t.Fatalf("last group span invalid [%d,%d) ok=%v", start, end, ok)
				}
				spanLen := end - start
				newBlocks := image.groupStart(last) + spanLen - 1
				qaSparseSetPrimarySBFields(t, data, func(sb []byte) {
					qaSparsePutU32(sb, 0x4, uint32(newBlocks))
					if image.Incompat&incompat64Bit != 0 {
						qaSparsePutU32(sb, 0x150, uint32(newBlocks>>32))
					}
				})
				image = qaSparseLoad(t, data)
				if image.Groups != len(image.Group) || image.Groups != last+1 {
					t.Fatalf("shrink changed group count to %d, want %d", image.Groups, last+1)
				}
				raw, err := image.descriptorRaw(data, last)
				if err != nil {
					t.Fatal(err)
				}
				qaSparsePutU16(raw, 0xC, 0)
				if image.DescriptorSize >= 64 {
					qaSparsePutU16(raw, 0x2C, 0)
				}
				qaSparseResealDescriptor(t, data, last)
				qaSparseExpectCleanRefusal(t, data, "backup superblock or descriptor table outside its group")
			})
		}
	})
	t.Run("reserved-gdt-overflow", func(t *testing.T) {
		for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
			t.Run(name, func(t *testing.T) {
				data := qaSparseCopy(fixture(t, name).data)
				qaSparseSetPrimarySBFields(t, data, func(sb []byte) {
					qaSparsePutU16(sb, 0xCE, 0xFFFF)
				})
				qaSparseExpectCleanRefusal(t, data, "backup superblock or descriptor table outside its group")
			})
		}
	})
	t.Run("metadata-overlaps-backup-span", func(t *testing.T) {
		for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
			t.Run(name, func(t *testing.T) {
				data := qaSparseCopy(fixture(t, name).data)
				image := qaSparseLoad(t, data)
				start, _, ok := qaSparseSpan(image, 1)
				if !ok {
					t.Fatal("group 1 span does not fit")
				}
				// Move group 1's block bitmap into the backup GDT block.
				raw, err := image.descriptorRaw(data, 1)
				if err != nil {
					t.Fatal(err)
				}
				qaSparsePutU32(raw, 0, uint32(start+1))
				if image.DescriptorSize >= 64 {
					qaSparsePutU32(raw, 0x20, uint32((start+1)>>32))
				}
				qaSparsePutU16(raw, 0x1E, qaSparseDescriptorChecksum(image, 1, raw))
				qaSparseExpectCleanRefusal(t, data, "group metadata overlaps a superblock, descriptor table or reserved GDT area")
			})
		}
	})
	t.Run("protected-backup-superblock-bit-clear", func(t *testing.T) {
		for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
			t.Run(name, func(t *testing.T) {
				data := qaSparseCopy(fixture(t, name).data)
				image := qaSparseLoad(t, data)
				lastBit := image.groupBlocks(1) - 1
				// Balance the free count by allocating another block.
				qaSparseSwapBlockBitmapBits(t, data, 1, 0, lastBit)
				qaSparseExpectWritableRefusal(t, data, "protected metadata block marked free")
			})
		}
	})
	t.Run("protected-backup-gdt-bit-clear", func(t *testing.T) {
		for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
			t.Run(name, func(t *testing.T) {
				data := qaSparseCopy(fixture(t, name).data)
				image := qaSparseLoad(t, data)
				lastBit := image.groupBlocks(1) - 1
				qaSparseSwapBlockBitmapBits(t, data, 1, 1, lastBit)
				qaSparseExpectWritableRefusal(t, data, "protected metadata block marked free")
			})
		}
	})
	t.Run("reserved-gdt-bit-clear", func(t *testing.T) {
		for _, name := range []string{"sparse2-both", "sparse2-both-gdt"} {
			t.Run(name, func(t *testing.T) {
				data := qaSparseCopy(fixture(t, name).data)
				image := qaSparseLoad(t, data)
				start, end, ok := qaSparseSpan(image, 1)
				if !ok {
					t.Fatal("group 1 span does not fit")
				}
				spanLen := end - start
				if spanLen <= 2 || image.ReservedGDT == 0 {
					t.Fatal("fixture does not exercise reserved GDT blocks")
				}
				bitmap := qaSparseBitmapBits(t, data, image, 1)
				replacement, found := qaSparseFirstFreeRel(bitmap, spanLen, image.groupBlocks(1))
				if !found {
					t.Fatal("no free block to balance the reserved GDT bitmap test")
				}
				// The last block of the span is a reserved GDT block.
				qaSparseSwapBlockBitmapBits(t, data, 1, spanLen-1, replacement)
				qaSparseExpectWritableRefusal(t, data, "protected metadata block marked free")
			})
		}
	})
	t.Run("block-uninit-free-count-mismatch", func(t *testing.T) {
		for _, name := range []string{"sparse-super2", "sparse-super2-gdt"} {
			t.Run(name, func(t *testing.T) {
				data := qaSparseCopy(fixture(t, name).data)
				image := qaSparseLoad(t, data)
				group := -1
				for index, desc := range image.Group {
					if desc.Flags&groupBlockUninit != 0 && desc.FreeBlocks > 0 {
						group = index
						break
					}
				}
				if group < 0 {
					t.Fatal("fixture has no BLOCK_UNINIT group after group 0 and last")
				}
				raw, err := image.descriptorRaw(data, group)
				if err != nil {
					t.Fatal(err)
				}
				desc := image.Group[group]
				qaSparsePutU16(raw, 0xC, uint16(desc.FreeBlocks-1))
				if image.DescriptorSize >= 64 {
					qaSparsePutU16(raw, 0x2C, 0)
				}
				qaSparseResealDescriptor(t, data, group)
				qaSparseExpectCleanRefusal(t, data, "uninitialized group free count disagrees with its metadata")
			})
		}
	})
}
