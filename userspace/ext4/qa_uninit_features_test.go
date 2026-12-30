package ext4

import (
	"strings"
	"testing"
)

func qaUninitBaseFeatures() FeatureSet {
	return FeatureSet{
		Compat:   compatHasJournal | compatExtAttr | compatResizeInode | compatDirIndex,
		Incompat: incompatFiletype | incompatExtents | incompatFlexBG,
		ROCompat: roCompatSparseSuper | roCompatLargeFile | roCompatHugeFile | roCompatDirNlink | roCompatExtraIsize,
	}
}

func TestQAUninitNegotiationTable(t *testing.T) {
	base := qaUninitBaseFeatures()
	withG := base
	withG.ROCompat |= roCompatGDTCsum
	withM := base
	withM.ROCompat |= roCompatMetadataCsum
	withBoth := withM
	withBoth.ROCompat |= roCompatGDTCsum
	withSeed := withM
	withSeed.Incompat |= incompatCsumSeed
	gdtSeed := withG
	gdtSeed.Incompat |= incompatCsumSeed

	cases := []struct {
		name  string
		set   FeatureSet
		want  Support
		exact string
	}{
		{"gdt-only", withG, ReadWrite, ""},
		{"metadata-only", withM, ReadWrite, ""},
		{"metadata-and-stored-seed", withSeed, ReadWrite, ""},
		{"both-checksum-bits", withBoth, ReadOnly, "metadata_csum"},
		{"gdt-plus-seed", gdtSeed, ReadOnly, "metadata_csum_seed"},
		{"seed-without-checksum-profile", baseWith(base, incompatCsumSeed, 0, 0), ReadOnly, ""},
		{"neither-checksum-bit", base, ReadOnly, ""},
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
			if tc.want == ReadOnly && got.Reason == "" {
				t.Fatal("read-only decision has no reason")
			}
		})
	}

	// Required features remain required on both writable checksum profiles.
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
			edit func(*FeatureSet)
		}{
			{"gdt", func(s *FeatureSet) { s.ROCompat |= roCompatGDTCsum }},
			{"metadata", func(s *FeatureSet) { s.ROCompat |= roCompatMetadataCsum }},
		} {
			set := base
			profile.edit(&set)
			drop.edit(&set)
			if got := Negotiate(set); got.Support != ReadOnly {
				t.Errorf("%s/%s: %+v, want ReadOnly", profile.name, drop.name, got)
			}
		}
	}

	// M8d promotes large_dir on both writable checksum profiles; the other
	// restrictions are not broadened by admitting uninit_bg.
	for _, feature := range []struct {
		name string
		edit func(*FeatureSet)
		want Support
	}{
		{"large_dir", func(s *FeatureSet) { s.Incompat |= incompatLargeDir }, ReadWrite},
		{"quota", func(s *FeatureSet) { s.ROCompat |= roCompatQuota }, ReadOnly},
		{"fast_commit", func(s *FeatureSet) { s.Compat |= compatFastCommit }, ReadOnly},
		{"mmp", func(s *FeatureSet) { s.Incompat |= incompatMMP }, Reject},
		{"meta_bg", func(s *FeatureSet) { s.Incompat |= incompatMetaBG }, Reject},
		{"encrypt", func(s *FeatureSet) { s.Incompat |= incompatEncrypt }, Reject},
	} {
		set := withG
		feature.edit(&set)
		if got := Negotiate(set); got.Support != feature.want {
			t.Errorf("%s: Negotiate = %v (%s), want %v", feature.name, got.Support, got.Reason, feature.want)
		}
	}
	set := withG
	set.Incompat |= 0x80000000
	if got := Negotiate(set); got.Support != Reject {
		t.Fatalf("unknown incompat bit: %+v", got)
	}
	set = withBoth
	set.Incompat |= incompatEncrypt
	if got := Negotiate(set); got.Support != Reject {
		t.Fatalf("reject must dominate both-bit read-only: %+v", got)
	}

	// sparse_super2 is writable on both checksum profiles, with and without
	// the classic sparse_super bit; the remaining restrictions still win.
	for _, tc := range []struct {
		name string
		edit func(*FeatureSet)
	}{
		{"metadata+sparse2+both-sparse-bits", func(s *FeatureSet) {
			s.ROCompat |= roCompatMetadataCsum
			s.Compat |= compatSparseSuper2
		}},
		{"metadata+sparse2-only", func(s *FeatureSet) {
			s.ROCompat |= roCompatMetadataCsum
			s.ROCompat &^= roCompatSparseSuper
			s.Compat |= compatSparseSuper2
		}},
		{"gdt+sparse2+both-sparse-bits", func(s *FeatureSet) {
			s.ROCompat |= roCompatGDTCsum
			s.Compat |= compatSparseSuper2
		}},
		{"gdt+sparse2-only", func(s *FeatureSet) {
			s.ROCompat |= roCompatGDTCsum
			s.ROCompat &^= roCompatSparseSuper
			s.Compat |= compatSparseSuper2
		}},
	} {
		set := base
		tc.edit(&set)
		if got := Negotiate(set); got.Support != ReadWrite {
			t.Errorf("%s: Negotiate = %v (%s), want ReadWrite", tc.name, got.Support, got.Reason)
		}
	}
	withSparse2 := withG
	withSparse2.Compat |= compatSparseSuper2
	for _, feature := range []struct {
		name string
		edit func(*FeatureSet)
		want Support
	}{
		{"large_dir", func(s *FeatureSet) { s.Incompat |= incompatLargeDir }, ReadWrite},
		{"quota", func(s *FeatureSet) { s.ROCompat |= roCompatQuota }, ReadOnly},
		{"fast_commit", func(s *FeatureSet) { s.Compat |= compatFastCommit }, ReadOnly},
		{"mmp", func(s *FeatureSet) { s.Incompat |= incompatMMP }, Reject},
		{"meta_bg", func(s *FeatureSet) { s.Incompat |= incompatMetaBG }, Reject},
		{"encrypt", func(s *FeatureSet) { s.Incompat |= incompatEncrypt }, Reject},
	} {
		set := withSparse2
		feature.edit(&set)
		if got := Negotiate(set); got.Support != feature.want {
			t.Errorf("gdt+sparse2+%s: Negotiate = %v (%s), want %v", feature.name, got.Support, got.Reason, feature.want)
		}
	}
	noChecksum := withoutSparseBits(base)
	noChecksum.Compat |= compatSparseSuper2
	if got := Negotiate(noChecksum); got.Support != ReadOnly {
		t.Fatalf("sparse_super2 without a checksum profile: %+v, want ReadOnly", got)
	}
	bothCsum := withSparse2
	bothCsum.ROCompat |= roCompatMetadataCsum
	if got := Negotiate(bothCsum); got.Support != ReadOnly {
		t.Fatalf("sparse_super2 with both checksum bits: %+v, want ReadOnly", got)
	}
}

func withoutSparseBits(base FeatureSet) FeatureSet {
	base.ROCompat &^= roCompatSparseSuper
	return base
}

func baseWith(base FeatureSet, incompat, compat, ro uint32) FeatureSet {
	base.Incompat |= incompat
	base.Compat |= compat
	base.ROCompat |= ro
	return base
}

// qaUninitVectorDescriptor is a fixed byte pattern shared with the
// independent reference values below. The checksum field already contains a
// nonzero value to prove the reference formula ignores it.
func qaUninitVectorDescriptor(size int) []byte {
	raw := make([]byte, size)
	for index := range raw {
		raw[index] = byte(index*7 + 3)
	}
	putLE16(raw[0x1E:], 0xA55A)
	return raw
}

func qaUninitVectorFS(features FeatureSet, uuid []byte, seed uint32) *FS {
	sb := &Superblock{Features: features, ChecksumSeed: seed}
	copy(sb.UUID[:], uuid)
	return &FS{sb: sb, seed: seed}
}

func TestQAUninitDescriptorFixedVectors(t *testing.T) {
	uuid := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	const group = uint32(3)
	const uuidSeed = uint32(0x2636f714)
	const storedSeed = uint32(0x12345678)

	gdtFeatures := FeatureSet{ROCompat: roCompatGDTCsum}
	metaFeatures := FeatureSet{ROCompat: roCompatMetadataCsum}
	bothFeatures := FeatureSet{ROCompat: roCompatGDTCsum | roCompatMetadataCsum}

	gdt := qaUninitVectorFS(gdtFeatures, uuid, 0)
	meta := qaUninitVectorFS(metaFeatures, uuid, uuidSeed)
	stored := qaUninitVectorFS(metaFeatures, uuid, storedSeed)
	both := qaUninitVectorFS(bothFeatures, uuid, uuidSeed)
	none := qaUninitVectorFS(FeatureSet{}, uuid, 0)

	// Independent values: CRC16 reflected 0xA001 and raw CRC32C reflected
	// 0x82F63B78 over the explicit byte patterns in the plan.
	for _, tc := range []struct {
		name string
		fs   *FS
		size int
		want uint16
	}{
		{"crc16-32", gdt, 32, 0x79fd},
		{"crc16-64", gdt, 64, 0x2a3b},
		{"crc16-128", gdt, 128, 0x6fff},
		{"crc16-256", gdt, 256, 0x2ad0},
		{"crc16-512", gdt, 512, 0x8f58},
		{"crc16-1024", gdt, 1024, 0xdd9c},
		{"crc32c-32", meta, 32, 0x68c4},
		{"crc32c-64", meta, 64, 0xf420},
		{"crc32c-128", meta, 128, 0x13d6},
		{"crc32c-256", meta, 256, 0xecba},
		{"crc32c-512", meta, 512, 0x730c},
		{"crc32c-1024", meta, 1024, 0xebd9},
		{"crc32c-stored-seed-64", stored, 64, 0xafd0},
		{"both-bits-use-crc32c-64", both, 64, 0xf420},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := qaUninitVectorDescriptor(tc.size)
			got, checked := tc.fs.descriptorChecksum(group, raw)
			if !checked || got != tc.want {
				t.Fatalf("descriptorChecksum = %#04x checked=%v, want %#04x", got, checked, tc.want)
			}
		})
	}
	if got, checked := none.descriptorChecksum(group, qaUninitVectorDescriptor(64)); checked || got != 0 {
		t.Fatalf("no checksum policy = %#x checked=%v", got, checked)
	}
}

func TestQAUninitDescriptorFieldCoverage(t *testing.T) {
	uuid := []byte("0123456789abcdef")
	gdt := qaUninitVectorFS(FeatureSet{ROCompat: roCompatGDTCsum}, uuid, 0)
	meta := qaUninitVectorFS(FeatureSet{ROCompat: roCompatMetadataCsum}, uuid, crc32c(^uint32(0), uuid))

	for _, tc := range []struct {
		name string
		fs   *FS
	}{
		{"crc16", gdt},
		{"crc32c", meta},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, size := range []int{32, 64, 128, 256, 512, 1024} {
				base := qaUninitVectorDescriptor(size)
				want, _ := tc.fs.descriptorChecksum(7, base)
				// The stored checksum field is ignored by both formulas.
				changedField := qaUninitCopy(base)
				putLE16(changedField[0x1E:], 0x1234)
				if got, _ := tc.fs.descriptorChecksum(7, changedField); got != want {
					t.Errorf("size %d: checksum field value affected %s: %#04x != %#04x", size, tc.name, got, want)
				}
				// Bytes after the field affect both formulas when present.
				if size > 32 {
					trailer := qaUninitCopy(base)
					trailer[size-1] ^= 0x80
					if got, _ := tc.fs.descriptorChecksum(7, trailer); got == want {
						t.Errorf("size %d: trailing byte not covered by %s", size, tc.name)
					}
					high := qaUninitCopy(base)
					if size >= 0x40 {
						high[0x20] ^= 0x01 // block bitmap high half
					} else {
						high[0x38] ^= 0x01 // bitmap checksum high half
					}
					if got, _ := tc.fs.descriptorChecksum(7, high); got == want {
						t.Errorf("size %d: high/trailer byte not covered by %s", size, tc.name)
					}
				}
				sb := *tc.fs.sb
				copy(sb.UUID[:], uuid)
				sb.UUID[0] ^= 0x01
				uuidChanged := &FS{sb: &sb, seed: crc32c(^uint32(0), sb.UUID[:])}
				if got, _ := uuidChanged.descriptorChecksum(7, base); got == want {
					t.Errorf("size %d: UUID not covered by %s", size, tc.name)
				}
				if got, _ := tc.fs.descriptorChecksum(8, base); got == want {
					t.Errorf("size %d: group number not covered by %s", size, tc.name)
				}
			}
		})
	}
}

func TestQAUninitDescriptorSizeBounds(t *testing.T) {
	base := fixture(t, "canonical")
	for _, size := range []uint16{64, 128, 256, 512, 1024} {
		data := qaUninitCopy(base.data)
		sb := data[superblockOffset : superblockOffset+superblockSize]
		putLE16(sb[0xFE:], size)
		qaResealSuperblockData(data)
		if _, err := ParseSuperblock(data[superblockOffset:superblockOffset+superblockSize], uint64(len(data))); err != nil {
			t.Errorf("pinned-supported descriptor size %d refused: %v", size, err)
		}
	}
	for _, size := range []uint16{0, 32, 63, 96, 2048, 4096} {
		data := qaUninitCopy(base.data)
		sb := data[superblockOffset : superblockOffset+superblockSize]
		putLE16(sb[0xFE:], size)
		qaResealSuperblockData(data)
		if _, err := ParseSuperblock(data[superblockOffset:superblockOffset+superblockSize], uint64(len(data))); KindOf(err) != KindCorrupt {
			t.Errorf("descriptor size %d under 64bit: err=%v, want KindCorrupt", size, err)
		}
	}
	// Without 64bit the raw field is ignored and the effective size is 32.
	legacy := qaUninitCopy(fixture(t, "legacy").data)
	putLE16(legacy[superblockOffset+0xFE:], 128)
	sb, err := ParseSuperblock(legacy[superblockOffset:superblockOffset+superblockSize], uint64(len(legacy)))
	if err != nil {
		t.Fatal(err)
	}
	if sb.DescriptorSize != 32 {
		t.Fatalf("non-64bit descriptor size = %d, want 32", sb.DescriptorSize)
	}
}

func TestQAUninitFixtureProfiles(t *testing.T) {
	for _, tc := range []struct {
		name       string
		wantM      bool
		wantG      bool
		wantDesc   uint16
		wantOrphan bool
	}{
		{"uninit-32", false, true, 32, false},
		{"uninit-wide", false, true, 128, false},
		{"uninit-control", true, false, 128, false},
		{"uninit-orphan", false, true, 64, true},
		{"uninit-seed", true, false, 64, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := fixture(t, tc.name).data
			image := qaUninitLoad(t, data)
			if image.SB.HasMetadataCsum() != tc.wantM {
				t.Fatalf("metadata_csum=%v want %v", image.SB.HasMetadataCsum(), tc.wantM)
			}
			if (image.SB.Features.ROCompat&roCompatGDTCsum != 0) != tc.wantG {
				t.Fatalf("uninit_bg=%v want %v", image.SB.Features.ROCompat&roCompatGDTCsum != 0, tc.wantG)
			}
			if image.SB.DescriptorSize != tc.wantDesc {
				t.Fatalf("descriptor size %d, want %d", image.SB.DescriptorSize, tc.wantDesc)
			}
			if (image.SB.Features.Compat&compatOrphanFile != 0) != tc.wantOrphan {
				t.Fatalf("orphan_file=%v want %v", image.SB.Features.Compat&compatOrphanFile != 0, tc.wantOrphan)
			}
			if tc.name == "uninit-seed" && image.SB.Features.Incompat&incompatCsumSeed == 0 {
				t.Fatal("metadata_csum_seed feature missing")
			}
			if len(image.Groups) < 8 {
				t.Fatalf("fixture has %d groups, want multi-group lazy geometry", len(image.Groups))
			}
			if last := len(image.Groups) - 1; image.groupBlocks(t, last) >= uint64(image.SB.BlocksPerGroup) {
				t.Fatalf("last group is not partial: %d blocks", image.groupBlocks(t, last))
			}
		})
	}
}

func TestQAUninitFixtureLazyFlags(t *testing.T) {
	for _, name := range []string{"uninit-32", "uninit-wide", "uninit-control"} {
		t.Run(name, func(t *testing.T) {
			image := qaUninitLoad(t, fixture(t, name).data)
			var blockUninit, inodeUninit, inodeZeroed, mixed bool
			for group, desc := range image.Groups {
				if desc.Flags&^uint16(0x7) != 0 {
					t.Fatalf("group %d has illegal flags %#x", group, desc.Flags)
				}
				if desc.Flags&groupBlockUninit != 0 {
					blockUninit = true
					if group == 0 || group == len(image.Groups)-1 {
						t.Fatalf("fixture has forbidden BLOCK_UNINIT on group %d", group)
					}
				}
				if desc.Flags&groupInodeUninit != 0 {
					inodeUninit = true
					if desc.Flags&groupItableZeroed == 0 {
						mixed = true
					}
				}
				if desc.Flags&groupItableZeroed != 0 {
					inodeZeroed = true
				}
			}
			if !blockUninit {
				t.Fatal("fixture has no real BLOCK_UNINIT group")
			}
			if !inodeUninit {
				t.Fatal("fixture has no INODE_UNINIT group")
			}
			if name != "uninit-control" && !mixed {
				t.Log("fixture has no INODE_UNINIT group with INODE_ZEROED clear; stale-inode table case will use a raw prefilled slot")
			}
			if name == "uninit-control" && !inodeZeroed {
				t.Log("metadata control has no INODE_ZEROED group")
			}
		})
	}
}
