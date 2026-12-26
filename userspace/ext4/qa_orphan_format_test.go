package ext4

import (
	"bytes"
	"testing"
)

func qaOrphanReadExpected(t *testing.T, fs *FS, path, want string) {
	t.Helper()
	inode := resolve(t, fs, path)
	if got := string(readAll(t, fs, inode)); got != want {
		t.Fatalf("%s = %q, want %q", path, got, want)
	}
}

func TestQAOrphanFixtures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		clean bool
		small bool
	}{
		{"orphan-clean", true, false},
		{"orphan-small", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := fixture(t, tc.name).data
			compat, incompat, ro, state, last, inode := qaOrphanFeatureBits(data)
			if compat&qaOrphanCompatFile == 0 || inode == 0 {
				t.Fatalf("feature/inode missing: compat=%#x inode=%d", compat, inode)
			}
			if ro&qaOrphanROPresent != 0 || incompat&0x4 != 0 || state&0x1 == 0 || last != 0 {
				t.Fatalf("clean fixture state: ro=%#x incompat=%#x state=%#x last=%d", ro, incompat, state, last)
			}
			parsed := qaOrphanStateAt(t, data)
			wantBlocks := 4
			if tc.small {
				wantBlocks = 1
			}
			if len(parsed.blocks) != wantBlocks {
				t.Fatalf("orphan file blocks=%d, want %d", len(parsed.blocks), wantBlocks)
			}
			if len(parsed.slots) != 0 {
				t.Fatalf("clean orphan file has %d occupied slots", len(parsed.slots))
			}
			dev := &scratchDevice{data: append([]byte(nil), data...)}
			fs, err := Mount(dev, Options{})
			if err != nil {
				t.Fatalf("read-only mount: %v", err)
			}
			if !fs.Info().ReadOnly || fs.Status().State != StateReadyRO {
				t.Fatalf("clean orphan fixture did not mount read-only")
			}
			qaOrphanReadExpected(t, fs, "/keep.txt", "linked sentinel\n")
			qaOrphanReadExpected(t, fs, "/dir/child.txt", "child sentinel\n")
			qaOrphanReadExpected(t, fs, "/sibling.txt", "sibling payload 0123456789abcdef\n")
			qaOrphanReadExpected(t, fs, "/linux-clean.txt", "clean from linux\n")
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			qaMustNoWrites(t, dev, "read-only clean orphan mount")
		})
	}
	t.Run("dirty", func(t *testing.T) {
		data := fixture(t, "orphan-dirty").data
		compat, incompat, ro, state, last, inode := qaOrphanFeatureBits(data)
		if compat&qaOrphanCompatFile == 0 || inode == 0 {
			t.Fatalf("orphan_file missing: compat=%#x inode=%d", compat, inode)
		}
		if ro&qaOrphanROPresent == 0 {
			t.Fatal("dirty fixture lacks orphan_present")
		}
		if last != 0 || (incompat&0x4 == 0 && state&0x1 != 0) {
			t.Fatalf("dirty fixture is not recovery-required: last=%d incompat=%#x state=%#x", last, incompat, state)
		}
		parsed := qaOrphanStateAt(t, data)
		if len(parsed.blocks) != 4 || len(parsed.slots) == 0 {
			t.Fatalf("dirty fixture orphan state: %s", qaOrphanSlotSummary(parsed))
		}
		for _, slot := range parsed.slots {
			mode, links, blocks, _ := qaRawInodeFacts(t, data, slot.inode)
			if mode&0xF000 != 0x8000 || links != 0 || blocks == 0 {
				t.Fatalf("dirty swap slot inode %d: mode=%#o links=%d blocks=%d", slot.inode, mode, links, blocks)
			}
		}
		dev := &scratchDevice{data: append([]byte(nil), data...)}
		_, err := Mount(dev, Options{})
		wantKind(t, err, KindNeedsRecovery)
		qaMustNoWrites(t, dev, "read-only dirty orphan mount")
	})
	t.Run("classic", func(t *testing.T) {
		data := fixture(t, "orphan-classic").data
		compat, incompat, ro, state, last, inode := qaOrphanFeatureBits(data)
		if compat&qaOrphanCompatFile != 0 || ro&qaOrphanROPresent != 0 || inode != 0 {
			t.Fatalf("classic control has orphan_file state: compat=%#x ro=%#x inode=%d", compat, ro, inode)
		}
		if last == 0 || (incompat&0x4 == 0 && state&0x1 != 0) {
			t.Fatalf("classic control is not recovery-required: last=%d incompat=%#x state=%#x", last, incompat, state)
		}
		mode, links, blocks, _ := qaRawInodeFacts(t, data, last)
		if mode&0xF000 != 0x8000 || links != 0 || blocks == 0 {
			t.Fatalf("classic head %d: mode=%#o links=%d blocks=%d", last, mode, links, blocks)
		}
		dev := &scratchDevice{data: append([]byte(nil), data...)}
		_, err := Mount(dev, Options{})
		wantKind(t, err, KindNeedsRecovery)
		qaMustNoWrites(t, dev, "read-only classic dirty mount")
	})
}

func TestQAOrphanMountTransitions(t *testing.T) {
	device := &scratchDevice{data: fixture(t, "orphan-clean").data}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("writable mount: %v", err)
	}
	compat, incompat, ro, state, last, inode := qaOrphanFeatureBits(device.data)
	if compat&qaOrphanCompatFile == 0 || inode == 0 || ro&qaOrphanROPresent == 0 || incompat&0x4 == 0 || state&0x1 != 0 {
		t.Fatalf("mounted superblock state: compat=%#x incompat=%#x ro=%#x state=%#x", compat, incompat, ro, state)
	}
	if last != 0 {
		t.Fatalf("orphan_file mount also set classic head %d", last)
	}
	file, err := fs.Create(root(t, fs), []byte("held"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("held payload 0123456789\n"), 256)
	if _, err := fs.WriteFile(file, 0, payload); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	before := fs.Info().FreeBlocks
	if err := fs.Pin(file); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unlink(root(t, fs), []byte("held")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if got := fs.Info().FreeBlocks; got != before {
		t.Fatalf("pinned unlink freed blocks: %d -> %d", before, got)
	}
	_, _, ro, _, last, _ = qaOrphanFeatureBits(device.data)
	if ro&qaOrphanROPresent == 0 || last != 0 {
		t.Fatalf("after orphan add: ro=%#x last=%d", ro, last)
	}
	parsed := qaOrphanStateAt(t, device.data)
	if _, ok := qaOrphanSlotFor(parsed.slots, file.Number); !ok {
		t.Fatalf("unlinked pinned inode %d has no orphan slot: %s", file.Number, qaOrphanSlotSummary(parsed))
	}
	if err := fs.Unpin(file); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	parsed = qaOrphanStateAt(t, device.data)
	if len(parsed.slots) != 0 {
		t.Fatalf("last close left %d orphan slots", len(parsed.slots))
	}
	_, _, ro, _, _, _ = qaOrphanFeatureBits(device.data)
	if ro&qaOrphanROPresent == 0 {
		t.Fatal("mounted idle volume lost orphan_present before unmount")
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	compat, incompat, ro, state, last, inode = qaOrphanFeatureBits(device.data)
	if compat&qaOrphanCompatFile == 0 || inode == 0 || ro&qaOrphanROPresent != 0 ||
		incompat&0x4 != 0 || state&0x1 == 0 || last != 0 {
		t.Fatalf("clean unmount state: compat=%#x incompat=%#x ro=%#x state=%#x last=%d", compat, incompat, ro, state, last)
	}
	parsed = qaOrphanStateAt(t, device.data)
	if len(parsed.slots) != 0 || len(parsed.blocks) != 4 {
		t.Fatalf("clean unmount orphan state: %s", qaOrphanSlotSummary(parsed))
	}
	roDev := &scratchDevice{data: append([]byte(nil), device.data...)}
	reread, err := Mount(roDev, Options{})
	if err != nil {
		t.Fatalf("read-only mount after clean unmount: %v", err)
	}
	if reread.Status().State != StateReadyRO {
		t.Fatalf("read-only state %v", reread.Status().State)
	}
	if _, _, err := reread.Lookup(root(t, reread), []byte("held")); KindOf(err) != KindNotFound {
		t.Fatalf("unlinked name survived: %v", err)
	}
	if err := reread.Unmount(); err != nil {
		t.Fatal(err)
	}
	qaMustNoWrites(t, roDev, "read-only mount after clean unmount")

	t.Run("refused-read-only-states", func(t *testing.T) {
		base := fixture(t, "orphan-clean").data
		for _, tc := range []struct {
			name string
			edit func([]byte)
		}{
			{"orphan_present", func(data []byte) {
				sb := data[superblockOffset : superblockOffset+superblockSize]
				putLE32(sb[0x64:], le32(sb, 0x64)|qaOrphanROPresent)
			}},
			{"needs_recovery", func(data []byte) {
				sb := data[superblockOffset : superblockOffset+superblockSize]
				putLE32(sb[0x60:], le32(sb, 0x60)|0x4)
			}},
			{"not_clean", func(data []byte) {
				sb := data[superblockOffset : superblockOffset+superblockSize]
				putLE16(sb[0x3A:], le16(sb, 0x3A)&^0x1)
			}},
			{"classic_head", func(data []byte) {
				sb := data[superblockOffset : superblockOffset+superblockSize]
				putLE32(sb[0xE8:], 12)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				data := append([]byte(nil), base...)
				tc.edit(data)
				qaResealSuperblockData(data)
				dev := &scratchDevice{data: data}
				_, err := Mount(dev, Options{})
				wantKind(t, err, KindNeedsRecovery)
				qaMustNoWrites(t, dev, tc.name+" read-only refusal")
			})
		}
	})
}

func TestQAOrphanGateCombinations(t *testing.T) {
	base := fixture(t, "orphan-clean").data
	parsed, err := ParseSuperblock(base[superblockOffset:superblockOffset+superblockSize], uint64(len(base)))
	if err != nil {
		t.Fatal(err)
	}
	if got := Negotiate(parsed.Features); got.Support != ReadWrite {
		t.Fatalf("orphan_file+metadata_csum negotiated %v (%s), want read-write", got.Support, got.Reason)
	}
	for _, tc := range []struct {
		name string
		edit func(*FeatureSet)
		want Support
	}{
		{"uninit_bg", func(set *FeatureSet) { set.ROCompat |= roCompatGDTCsum }, ReadOnly},
		{"sparse_super2", func(set *FeatureSet) { set.Compat |= compatSparseSuper2 }, ReadWrite},
		{"quota", func(set *FeatureSet) { set.ROCompat |= roCompatQuota }, ReadOnly},
		{"no_metadata_csum", func(set *FeatureSet) { set.ROCompat &^= roCompatMetadataCsum }, ReadOnly},
		{"mmp", func(set *FeatureSet) { set.Incompat |= incompatMMP }, Reject},
		{"bigalloc", func(set *FeatureSet) { set.ROCompat |= roCompatBigalloc }, Reject},
	} {
		t.Run("negotiate-"+tc.name, func(t *testing.T) {
			set := parsed.Features
			tc.edit(&set)
			if got := Negotiate(set); got.Support != tc.want {
				t.Fatalf("%s: negotiated %v (%s), want %v", tc.name, got.Support, got.Reason, tc.want)
			}
		})
	}
	t.Run("orphan_present_without_orphan_file", func(t *testing.T) {
		data := append([]byte(nil), base...)
		sb := data[superblockOffset : superblockOffset+superblockSize]
		putLE32(sb[0x5C:], le32(sb, 0x5C)&^qaOrphanCompatFile)
		putLE32(sb[0x64:], le32(sb, 0x64)|qaOrphanROPresent)
		qaResealSuperblockData(data)
		for _, writable := range []bool{false, true} {
			dev := &scratchDevice{data: append([]byte(nil), data...)}
			_, err := Mount(dev, Options{Writable: writable, Clock: testClock()})
			if err == nil {
				t.Fatalf("writable=%v accepted orphan_present without orphan_file", writable)
			}
			if kind := KindOf(err); kind != KindUnsupported && kind != KindCorrupt {
				t.Fatalf("writable=%v: kind %v, want unsupported/corrupt", writable, kind)
			}
			if writable {
				qaMustNoWrites(t, dev, "orphan_present without orphan_file")
			} else {
				qaMustNoWrites(t, dev, "orphan_present without orphan_file RO")
			}
		}
	})
	t.Run("metadata_csum_absent_ro_magic", func(t *testing.T) {
		data := append([]byte(nil), base...)
		sb := data[superblockOffset : superblockOffset+superblockSize]
		putLE32(sb[0x64:], le32(sb, 0x64)&^roCompatMetadataCsum)
		// The fixture was built with lazy initialization disabled, so once
		// metadata_csum is removed the primary descriptors must not keep the
		// uninit flags that require a group checksum policy.
		blockSize, _, _, descSize, _ := qaGeometry(t, data)
		blocks := uint64(le32(sb, 0x4))
		perGroup := uint64(le32(sb, 0x20))
		groups := int((blocks + perGroup - 1) / perGroup)
		first := int(le32(sb, 0x14))
		for group := 0; group < groups; group++ {
			gd := (first+1)*blockSize + group*descSize
			putLE16(data[gd+0x12:], le16(data, gd+0x12)&^0x3)
			putLE16(data[gd+0x1C:], 0)
			if descSize >= 64 {
				putLE16(data[gd+0x32:], 0)
			}
		}
		qaResealSuperblockData(data)
		dev := &scratchDevice{data: append([]byte(nil), data...)}
		fs, err := Mount(dev, Options{})
		if err != nil {
			t.Fatalf("RO without metadata_csum: %v", err)
		}
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
		qaMustNoWrites(t, dev, "RO metadata_csum-absent mount")

		wdev := &scratchDevice{data: append([]byte(nil), data...)}
		_, err = mountScratch(wdev, testClock())
		wantKind(t, err, KindReadOnly)

		state := qaOrphanStateAt(t, data)
		corrupt := append([]byte(nil), data...)
		block := corrupt[int(state.blocks[0])*4096 : (int(state.blocks[0])+1)*4096]
		putLE32(block[4088:], qaOrphanBlockMagic^0xFFFF)
		corruptDev := &scratchDevice{data: corrupt}
		_, err = Mount(corruptDev, Options{})
		wantKind(t, err, KindCorrupt)
		qaMustNoWrites(t, corruptDev, "RO without metadata_csum bad orphan magic")
	})
}

func TestQAOrphanCorruptRefusals(t *testing.T) {
	clean := fixture(t, "orphan-clean").data
	baseInum := le32(clean[superblockOffset:superblockOffset+superblockSize], 0x280)
	freeInode := uint32(4095)
	if mode, _, _, _ := qaRawInodeFacts(t, clean, freeInode); mode != 0 {
		t.Fatalf("chosen free inode %d has mode %#o", freeInode, mode)
	}
	cleanState := qaOrphanStateAt(t, clean)
	if len(cleanState.blocks) < 2 {
		t.Fatalf("orphan fixture has only %d blocks", len(cleanState.blocks))
	}
	tailBlock := cleanState.blocks[len(cleanState.blocks)-1]
	tests := []struct {
		name string
		edit func(t *testing.T, base, data []byte)
	}{
		{"inode_zero", func(t *testing.T, base, data []byte) {
			sb := data[superblockOffset : superblockOffset+superblockSize]
			putLE32(sb[0x280:], 0)
			qaResealSuperblockData(data)
		}},
		{"inode_out_of_range", func(t *testing.T, base, data []byte) {
			sb := data[superblockOffset : superblockOffset+superblockSize]
			putLE32(sb[0x280:], le32(sb, 0)+1)
			qaResealSuperblockData(data)
		}},
		{"inode_directory", func(t *testing.T, base, data []byte) {
			sb := data[superblockOffset : superblockOffset+superblockSize]
			putLE32(sb[0x280:], 2)
			qaResealSuperblockData(data)
		}},
		{"inode_free", func(t *testing.T, base, data []byte) {
			sb := data[superblockOffset : superblockOffset+superblockSize]
			putLE32(sb[0x280:], freeInode)
			qaResealSuperblockData(data)
		}},
		{"inode_checksum", func(t *testing.T, base, data []byte) {
			raw := qaRawInodeBytes(t, data, baseInum)
			raw[inodeChecksumLo] ^= 0xFF
		}},
		{"extent_magic", func(t *testing.T, base, data []byte) {
			raw := qaRawInodeBytes(t, data, baseInum)
			putLE16(raw[0x28:], 0)
			qaResealOrphanInode(t, base, data)
		}},
		{"extent_out_of_range", func(t *testing.T, base, data []byte) {
			raw := qaRawInodeBytes(t, data, baseInum)
			putLE16(raw[0x28+12+6:], 0)
			putLE32(raw[0x28+12+8:], le32(data[superblockOffset:], 0x4)+1)
			qaResealOrphanInode(t, base, data)
		}},
		{"size_not_aligned", func(t *testing.T, base, data []byte) {
			raw := qaRawInodeBytes(t, data, baseInum)
			putLE32(raw[0x4:], 4097)
			putLE32(raw[0x6C:], 0)
			qaResealOrphanInode(t, base, data)
		}},
		{"size_above_bound", func(t *testing.T, base, data []byte) {
			raw := qaRawInodeBytes(t, data, baseInum)
			putLE32(raw[0x4:], (qaOrphanMaxBlocks+1)*4096)
			putLE32(raw[0x6C:], 0)
			qaResealOrphanInode(t, base, data)
		}},
		{"tail_magic_first", func(t *testing.T, base, data []byte) {
			phys := cleanState.blocks[0]
			putLE32(data[int(phys)*4096+4088:], qaOrphanBlockMagic^0xFFFF)
		}},
		{"tail_magic_last", func(t *testing.T, base, data []byte) {
			putLE32(data[int(tailBlock)*4096+4088:], qaOrphanBlockMagic^0xFFFF)
		}},
		{"block_checksum", func(t *testing.T, base, data []byte) {
			phys := cleanState.blocks[0]
			block := data[int(phys)*4096 : (int(phys)+1)*4096]
			putLE32(block[4092:], le32(block, 4092)^0x80000000)
		}},
	}
	sentinels := map[string]string{
		"/keep.txt":        "linked sentinel\n",
		"/dir/child.txt":   "child sentinel\n",
		"/sibling.txt":     "sibling payload 0123456789abcdef\n",
		"/linux-clean.txt": "clean from linux\n",
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			data := append([]byte(nil), clean...)
			tc.edit(t, clean, data)
			roDev := &scratchDevice{data: append([]byte(nil), data...)}
			_, err := Mount(roDev, Options{})
			wantKind(t, err, KindCorrupt)
			qaMustNoWrites(t, roDev, tc.name+" RO")
			if !bytes.Equal(roDev.data, data) {
				t.Fatal("rejected read-only mount changed device bytes")
			}
			rwDev := &scratchDevice{data: append([]byte(nil), data...)}
			_, err = mountScratch(rwDev, testClock())
			wantKind(t, err, KindCorrupt)
			for path, want := range sentinels {
				if got := string(qaRawReadPath(t, rwDev.data, path)); got != want {
					t.Fatalf("unaffected %s = %q, want %q after rejection", path, got, want)
				}
			}
		})
	}
}

// qaOrphanReferenceSetup creates a clean snapshot with one ordinary linked
// victim and one unlinked pinned inode, and returns the free-block count
// with the victim present and before the held inode existed.
func qaOrphanReferenceSetup(t *testing.T) (*FS, *scratchDevice, uint64, *Inode, *Inode) {
	t.Helper()
	fs, device := scratch(t, "orphan-clean")
	victim, err := fs.Create(root(t, fs), []byte("victim"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.WriteFile(victim, 0, []byte("unrelated victim payload\n")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	victimFree := fs.Info().FreeBlocks
	held, err := fs.Create(root(t, fs), []byte("held"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.WriteFile(held, 0, []byte("held payload\n")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Pin(held); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unlink(root(t, fs), []byte("held")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	return fs, device, victimFree, victim, held
}

func TestQAOrphanInvalidReferences(t *testing.T) {
	cleanSetup := func(t *testing.T) (base []byte, victim *Inode, victimFree uint64) {
		t.Helper()
		fs, device, free, victim, _ := qaOrphanReferenceSetup(t)
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
		return append([]byte(nil), device.data...), victim, free
	}

	reject := []struct {
		name  string
		craft func(t *testing.T, base, snapshot []byte, victim *Inode)
	}{
		{"out_of_range", func(t *testing.T, base, snapshot []byte, victim *Inode) {
			state := qaOrphanStateAt(t, snapshot)
			block, index := qaOrphanEmptySlot(t, state)
			qaOrphanWriteSlot(t, snapshot, block, index, le32(snapshot[superblockOffset:], 0)+1)
		}},
		{"free_inode", func(t *testing.T, base, snapshot []byte, victim *Inode) {
			if mode, _, _, _ := qaRawInodeFacts(t, snapshot, 4095); mode != 0 {
				t.Fatalf("precondition: inode 4095 is allocated with mode %#o", mode)
			}
			state := qaOrphanStateAt(t, snapshot)
			block, index := qaOrphanEmptySlot(t, state)
			qaOrphanWriteSlot(t, snapshot, block, index, 4095)
		}},
		{"duplicate_orphan_file", func(t *testing.T, base, snapshot []byte, victim *Inode) {
			state := qaOrphanStateAt(t, snapshot)
			block, index := qaOrphanEmptySlot(t, state)
			qaOrphanWriteSlot(t, snapshot, block, index, victim.Number)
			state = qaOrphanStateAt(t, snapshot)
			block, index = qaOrphanEmptySlot(t, state)
			qaOrphanWriteSlot(t, snapshot, block, index, victim.Number)
		}},
		{"classic_and_orphan_file_duplicate", func(t *testing.T, base, snapshot []byte, victim *Inode) {
			state := qaOrphanStateAt(t, snapshot)
			block, index := qaOrphanEmptySlot(t, state)
			qaOrphanWriteSlot(t, snapshot, block, index, victim.Number)
			qaReviewClassicHead(t, base, snapshot, victim.Number, 0)
		}},
	}
	for _, tc := range reject {
		t.Run(tc.name, func(t *testing.T) {
			base, victim, _ := cleanSetup(t)
			snapshot := append([]byte(nil), base...)
			victimBefore := append([]byte(nil), qaRawReadPath(t, snapshot, "/victim")...)
			vm, vl, vb, vs := qaRawInodeFacts(t, snapshot, victim.Number)
			tc.craft(t, base, snapshot, victim)
			qaReviewExpectCleanCorrupt(t, snapshot, "corrupt "+tc.name+" reference")

			vm2, vl2, vb2, vs2 := qaRawInodeFacts(t, snapshot, victim.Number)
			if vm2 != vm || vl2 != vl || vb2 != vb || vs2 != vs {
				t.Fatal("rejected corrupt reference changed the linked victim inode")
			}
			if got := qaRawReadPath(t, snapshot, "/victim"); !bytes.Equal(got, victimBefore) {
				t.Fatalf("rejected corrupt reference changed victim content: %q", got)
			}
			for path, want := range map[string]string{
				"/keep.txt":        "linked sentinel\n",
				"/dir/child.txt":   "child sentinel\n",
				"/linux-clean.txt": "clean from linux\n",
			} {
				if got := string(qaRawReadPath(t, snapshot, path)); got != want {
					t.Fatalf("rejected corrupt reference changed %s", path)
				}
			}
		})
	}

	t.Run("linked_stale_interrupted_truncate", func(t *testing.T) {
		base, victim, victimFree := cleanSetup(t)
		snapshot := append([]byte(nil), base...)
		victimBefore := append([]byte(nil), qaRawReadPath(t, snapshot, "/victim")...)
		vm, vl, vb, vs := qaRawInodeFacts(t, snapshot, victim.Number)
		state := qaOrphanStateAt(t, snapshot)
		block, index := qaOrphanEmptySlot(t, state)
		qaOrphanWriteSlot(t, snapshot, block, index, victim.Number)
		snapFree := qaRawFreeBlocks(t, snapshot)
		if snapFree != victimFree {
			t.Fatalf("snapshot free blocks %d, want %d", snapFree, victimFree)
		}

		rwDev := &scratchDevice{data: append([]byte(nil), snapshot...)}
		recovered, err := mountScratch(rwDev, testClock())
		if err != nil {
			t.Fatalf("linked regular orphan must recover: %v", err)
		}
		if replay := recovered.Recovery(); replay.Orphans != 1 {
			t.Fatalf("linked regular recovery finished %d orphans, want 1", replay.Orphans)
		}
		victimNow := resolve(t, recovered, "/victim")
		if victimNow.Number != victim.Number || victimNow.Links != 1 {
			t.Fatalf("linked victim changed after recovery: inode=%d links=%d", victimNow.Number, victimNow.Links)
		}
		if got := string(readAll(t, recovered, victimNow)); got != string(victimBefore) {
			t.Fatalf("linked victim content changed: %q", got)
		}
		if vm2, vl2, vb2, vs2 := qaRawInodeFacts(t, rwDev.data, victim.Number); vm2 != vm || vl2 != vl || vb2 != vb || vs2 != vs {
			t.Fatal("linked victim inode changed after interrupted-truncate cleanup")
		}
		if err := recovered.Unmount(); err != nil {
			t.Fatal(err)
		}
		if clean := qaRawFreeBlocks(t, rwDev.data); clean != victimFree {
			t.Fatalf("linked cleanup left free blocks %d, want %d", clean, victimFree)
		}
		compat, incompat, ro, sbstate, last, inodeNumber := qaOrphanFeatureBits(rwDev.data)
		if compat&qaOrphanCompatFile == 0 || inodeNumber == 0 || ro&qaOrphanROPresent != 0 ||
			incompat&0x4 != 0 || sbstate&0x1 == 0 || last != 0 {
			t.Fatalf("linked cleanup left non-clean superblock: compat=%#x incompat=%#x ro=%#x state=%#x last=%d", compat, incompat, ro, sbstate, last)
		}
		if final := qaOrphanStateAt(t, rwDev.data); len(final.slots) != 0 {
			t.Fatalf("linked cleanup left %d orphan slots", len(final.slots))
		}
		if err := verifyVolume(rwDev); err != nil {
			t.Fatalf("linked cleanup volume check: %v", err)
		}
	})
}
