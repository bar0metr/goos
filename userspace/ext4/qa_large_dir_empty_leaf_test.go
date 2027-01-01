package ext4

import (
	"bytes"
	"reflect"
	"testing"
)

type qaLdEmptyLeafEntry struct {
	name     string
	inode    uint32
	fileType uint8
	offset   uint64
}

func qaLdEmptyLeafEntries(t *testing.T, fs *FS, dir *Inode) []qaLdEmptyLeafEntry {
	t.Helper()
	var entries []qaLdEmptyLeafEntry
	if _, err := fs.ReadDir(dir, 0, func(entry *DirEntry) bool {
		entries = append(entries, qaLdEmptyLeafEntry{
			name: string(entry.Name()), inode: entry.Inode, fileType: entry.Type, offset: entry.Offset,
		})
		return true
	}); err != nil {
		t.Fatalf("empty-leaf fixture ReadDir: %v", err)
	}
	return entries
}

// qaLdEmptyLeafBlock is the exact all-unused leaf Linux 6.12 leaves behind
// after deleting the names of a one-entry CRC16 leaf in reverse order.
func qaLdEmptyLeafBlock(blockSize int) []byte {
	block := make([]byte, blockSize)
	putLE16(block[4:], uint16(blockSize))
	return block
}

func qaLdEmptyLeafOverwrite(t *testing.T, built *qaLdBuiltTree, fs *FS, dir *Inode, logical uint64, block []byte) ([]byte, uint64) {
	t.Helper()
	physical, err := fs.dirPhysical(dir, logical)
	if err != nil {
		t.Fatalf("%s: map directory block %d: %v", built.key, logical, err)
	}
	raw := append([]byte(nil), built.data...)
	blockSize := int(fs.blockSize)
	off := int(physical) * blockSize
	if off < 0 || off+blockSize > len(raw) || len(block) != blockSize {
		t.Fatalf("%s: directory block %d physical %d outside image", built.key, logical, physical)
	}
	copy(raw[off:off+blockSize], block)
	return raw, physical
}

func qaLdEmptyLeafNames(entries []qaLdEmptyLeafEntry) []string {
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.name
	}
	return names
}

func qaLdEmptyLeafAssertLookupAll(t *testing.T, fs *FS, dir *Inode, entries []qaLdEmptyLeafEntry, want map[string]uint32) {
	t.Helper()
	for _, entry := range entries {
		number, fileType, err := fs.Lookup(dir, []byte(entry.name))
		if err != nil {
			t.Fatalf("lookup %q: %v", entry.name, err)
		}
		if number != entry.inode || fileType != entry.fileType {
			t.Fatalf("lookup %q = inode %d type %d, want inode %d type %d",
				entry.name, number, fileType, entry.inode, entry.fileType)
		}
		if want != nil && number != want[entry.name] {
			t.Fatalf("lookup %q = inode %d, want map %d", entry.name, number, want[entry.name])
		}
	}
}

func qaLdEmptyLeafAssertLists(t *testing.T, fs *FS, dir *Inode, wantSeq []string, want map[string]uint32, what string) {
	t.Helper()
	if got := qaLdReadSequence(t, fs, dir); !reflect.DeepEqual(got, wantSeq) {
		t.Fatalf("%s: ReadDir order differs\ngot  %q\nwant %q", what, got, wantSeq)
	}
	if got := qaLdPrefetchSequence(t, fs, dir); !reflect.DeepEqual(got, wantSeq) {
		t.Fatalf("%s: PrefetchDir order differs\ngot  %q\nwant %q", what, got, wantSeq)
	}
	for _, limit := range []int{1, 7, 64, MaxReaddirPrefetchEntries} {
		if got := qaLdReadPaged(t, fs, dir, limit); !reflect.DeepEqual(got, wantSeq) {
			t.Fatalf("%s: paged ReadDir limit=%d order differs\ngot  %q\nwant %q", what, limit, got, wantSeq)
		}
	}
	qaLdAssertSameNames(t, what, wantSeq, want)
}

// TestQALargeDirCRC16CanonicalEmptyLeaf accepts the Linux-produced empty
// CRC16 leaf at a leaf position. It must read as an empty leaf (missing
// lookup KindNotFound, lists skip it) and a production Create hashing into
// its range must reuse that slot, preserve the root key mapping and survive
// Sync, volume verification and a clean remount.
func TestQALargeDirCRC16CanonicalEmptyLeaf(t *testing.T) {
	built := qaLdBuilt(t, "empty-leaf-crc16", "legacy", false, qaLdLeafSplitPlan())
	probe, probeDevice := built.open(t)
	probeDir := built.dir(t, probe)
	if probe.sb.HasMetadataCsum() || !probe.isIndexed(probeDir) {
		t.Fatal("empty-leaf fixture is not the indexed CRC16/GDT_CSUM profile")
	}
	blockSize := int(probe.blockSize)
	root, err := probe.dirBlock(probeDir, 0)
	if err != nil {
		t.Fatalf("candidate fixture root: %v", err)
	}
	emptyLogical := uint64(le32(root, dxRootEntries+8+4))
	if emptyLogical != 2 {
		t.Fatalf("candidate fixture leaf1 logical block %d, want 2", emptyLogical)
	}
	lower := uint64(le32(root, dxRootEntries+8))
	upper := uint64(le32(root, dxRootEntries+16))
	candidate := built.newName
	hash, supported := dirHash([]byte(candidate), qaLdHashVersion(probe), &probe.sb.HashSeed)
	if !supported || uint64(hash) < lower || uint64(hash) >= upper {
		t.Fatalf("candidate %q hash %#x is outside empty leaf range [%#x,%#x)", candidate, hash, lower, upper)
	}
	if _, levels, count, limit := qaLdRootInfo(t, probe, probeDir); levels != 0 || count != 3 || limit != qaLdCRCRootLimit {
		t.Fatalf("candidate fixture root depth/count/limit = %d/%d/%d, want 0/3/%d", levels, count, limit, qaLdCRCRootLimit)
	}
	original := qaLdEmptyLeafEntries(t, probe, probeDir)
	if len(original) != 258 {
		t.Fatalf("candidate fixture has %d entries, want 258", len(original))
	}
	removed := map[string]bool{}
	remaining := map[string]uint32{}
	var remainingEntries []qaLdEmptyLeafEntry
	for _, entry := range original {
		if entry.offset/uint64(blockSize) == emptyLogical {
			removed[entry.name] = true
			continue
		}
		remaining[entry.name] = entry.inode
		remainingEntries = append(remainingEntries, entry)
	}
	if len(removed) != qaLdFullLeaf(probe) || removed[candidate] {
		t.Fatalf("candidate fixture empty-leaf entries = %d, want full leaf %d", len(removed), qaLdFullLeaf(probe))
	}
	if len(remainingEntries) != 2 {
		t.Fatalf("candidate fixture remaining entries = %d, want 2", len(remainingEntries))
	}
	// Run the real Linux deletion lifecycle for the target leaf through
	// production Unlink on fresh inode handles, then Sync so its inodes and
	// blocks are durably freed and volume accounting is real. The leaf is
	// then overwritten with the exact canonical Linux empty shape, as the
	// final reverse-order Linux unlink leaves it.
	for _, entry := range original {
		if !removed[entry.name] {
			continue
		}
		dirNow := ok(probe.Inode(probeDir.Number))
		if err := probe.Unlink(dirNow, []byte(entry.name)); err != nil {
			t.Fatalf("unlink %q from CRC16 target leaf: %v", entry.name, err)
		}
	}
	if err := probe.Sync(); err != nil {
		t.Fatalf("sync after unlinking CRC16 target leaf entries: %v", err)
	}
	dirNow := ok(probe.Inode(probeDir.Number))
	if dirNow.Size != probeDir.Size || dirNow.Blocks512 != probeDir.Blocks512 {
		t.Fatalf("unlinking target leaf entries changed directory size/blocks: %d/%d -> %d/%d",
			probeDir.Size, probeDir.Blocks512, dirNow.Size, dirNow.Blocks512)
	}
	rootAfterUnlink, err := probe.dirBlock(dirNow, 0)
	if err != nil || !bytes.Equal(rootAfterUnlink, root) {
		t.Fatalf("unlinking target leaf entries changed root/key mapping: %v", err)
	}
	afterUnlinkNames := qaLdReadNames(t, probe, dirNow)
	if len(afterUnlinkNames) != len(remaining) {
		t.Fatalf("after unlinking target leaf entries: %d names, want %d", len(afterUnlinkNames), len(remaining))
	}
	for name, inode := range remaining {
		if afterUnlinkNames[name] != inode {
			t.Fatalf("after unlinking target leaf entries: %q inode %d, want %d", name, afterUnlinkNames[name], inode)
		}
	}
	physical, err := probe.dirPhysical(dirNow, emptyLogical)
	if err != nil {
		t.Fatalf("map CRC16 target leaf after unlink: %v", err)
	}
	if err := probe.Unmount(); err != nil {
		t.Fatalf("clean unmount after unlinking CRC16 target leaf entries: %v", err)
	}
	raw := append([]byte(nil), probeDevice.data...)
	off := int(physical) * blockSize
	copy(raw[off:off+blockSize], qaLdEmptyLeafBlock(blockSize))
	device := &scratchDevice{data: raw}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("mount canonical empty CRC16 leaf: %v", err)
	}
	dir := built.dir(t, fs)
	if dir.Number != probeDir.Number || dir.Generation != probeDir.Generation {
		t.Fatalf("directory identity changed on empty-leaf fixture mount")
	}
	leaf, err := fs.dirBlock(dir, emptyLogical)
	if err != nil {
		t.Fatalf("read empty leaf: %v", err)
	}
	if !bytes.Equal(leaf, qaLdEmptyLeafBlock(blockSize)) {
		t.Fatal("canonical empty leaf bytes changed before reads")
	}
	rootAfterMount, err := fs.dirBlock(dir, 0)
	if err != nil {
		t.Fatalf("root after mount: %v", err)
	}
	if !bytes.Equal(rootAfterMount, root) {
		t.Fatal("root separator/key mapping changed when only leaf bytes were replaced")
	}
	// (a) Missing lookup through the empty leaf and every remaining
	// name/type/inode remain intact.
	if _, _, err := fs.Lookup(dir, []byte(candidate)); KindOf(err) != KindNotFound {
		t.Fatalf("lookup missing name hashing to empty leaf: %v, want NotFound", err)
	}
	for _, entry := range original {
		if !removed[entry.name] {
			continue
		}
		if _, _, err := fs.Lookup(dir, []byte(entry.name)); KindOf(err) != KindNotFound {
			t.Fatalf("deleted name %q lookup: %v, want NotFound", entry.name, err)
		}
		break
	}
	qaLdEmptyLeafAssertLookupAll(t, fs, dir, remainingEntries, remaining)

	// (b) ReadDir and PrefetchDir list exactly the remaining names in the
	// same physical order and cursor positions.
	wantBefore := qaLdEmptyLeafNames(remainingEntries)
	qaLdEmptyLeafAssertLists(t, fs, dir, wantBefore, remaining, "CRC16 canonical empty leaf before create")
	cursor := emptyLogical * uint64(blockSize)
	var atCursor []string
	if _, err := fs.ReadDir(dir, cursor, func(entry *DirEntry) bool {
		atCursor = append(atCursor, string(entry.Name()))
		return true
	}); err != nil {
		t.Fatalf("ReadDir from empty-leaf cursor: %v", err)
	}
	var wantAtCursor []string
	for _, entry := range remainingEntries {
		if entry.offset >= cursor {
			wantAtCursor = append(wantAtCursor, entry.name)
		}
	}
	if !reflect.DeepEqual(atCursor, wantAtCursor) {
		t.Fatalf("ReadDir cursor %d across empty leaf: got %q, want %q", cursor, atCursor, wantAtCursor)
	}

	// (c) Create in the builder candidate's range reuses the canonical
	// empty record without growing the directory.
	identity := *dir
	created, err := fs.Create(dir, []byte(candidate), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("create %q into canonical empty CRC16 leaf: %v", candidate, err)
	}
	afterDir := ok(fs.Inode(dir.Number))
	if afterDir.Number != identity.Number || afterDir.Generation != identity.Generation {
		t.Fatal("directory identity changed by create into empty leaf")
	}
	if afterDir.Size != identity.Size || afterDir.Blocks512 != identity.Blocks512 {
		t.Fatalf("create into empty leaf grew directory: size %d->%d blocks %d->%d",
			identity.Size, afterDir.Size, identity.Blocks512, afterDir.Blocks512)
	}
	if _, levels, count, limit := qaLdRootInfo(t, fs, afterDir); levels != 0 || count != 3 || limit != qaLdCRCRootLimit {
		t.Fatalf("root changed by create into empty leaf: depth=%d count=%d limit=%d", levels, count, limit)
	}
	rootAfterCreate, err := fs.dirBlock(afterDir, 0)
	if err != nil || !bytes.Equal(rootAfterCreate, root) {
		t.Fatalf("root separator/key mapping changed by create into empty leaf: %v", err)
	}
	remaining[candidate] = created.Number
	newEntry := qaLdEmptyLeafEntry{name: candidate, inode: created.Number, fileType: FileTypeRegular, offset: cursor}
	var wantAfterEntries []qaLdEmptyLeafEntry
	inserted := false
	for _, entry := range original {
		if entry.offset/uint64(blockSize) == emptyLogical {
			if !inserted {
				wantAfterEntries = append(wantAfterEntries, newEntry)
				inserted = true
			}
			continue
		}
		wantAfterEntries = append(wantAfterEntries, entry)
	}
	allEntries := append([]qaLdEmptyLeafEntry(nil), wantAfterEntries...)
	qaLdEmptyLeafAssertLookupAll(t, fs, afterDir, allEntries, remaining)
	qaLdEmptyLeafAssertLists(t, fs, afterDir, qaLdEmptyLeafNames(wantAfterEntries), remaining, "CRC16 canonical empty leaf after create")

	syncCheck(t, fs, device)
	rawLeaf := device.data[int(physical)*blockSize : (int(physical)+1)*blockSize]
	if le32(rawLeaf, 0) != created.Number || recLen(rawLeaf, 0) != blockSize ||
		int(rawLeaf[6]) != len(candidate) || rawLeaf[7] != FileTypeRegular {
		t.Fatalf("synced leaf record inode=%d recLen=%d nameLen=%d type=%d, want inode %d recLen %d nameLen %d type %d",
			le32(rawLeaf, 0), recLen(rawLeaf, 0), rawLeaf[6], rawLeaf[7], created.Number, blockSize, len(candidate), FileTypeRegular)
	}
	for i := 8 + len(candidate); i < len(rawLeaf); i++ {
		if rawLeaf[i] != 0 {
			t.Fatalf("synced created record has nonzero padding byte %#x at %d", rawLeaf[i], i)
		}
	}
	if err := fs.Unmount(); err != nil {
		t.Fatalf("clean unmount after create into canonical empty CRC16 leaf: %v", err)
	}
	// Clean remount: list order, identities and lookups all survive with no
	// writes on the read-only mount.
	roDevice := &scratchDevice{data: append([]byte(nil), device.data...)}
	roFS, err := Mount(roDevice, Options{})
	if err != nil {
		t.Fatalf("clean remount of created empty CRC16 leaf: %v", err)
	}
	if roDevice.writes != 0 {
		t.Fatalf("clean read-only remount wrote %d times", roDevice.writes)
	}
	rdir := built.dir(t, roFS)
	qaLdEmptyLeafAssertLookupAll(t, roFS, rdir, allEntries, remaining)
	qaLdEmptyLeafAssertLists(t, roFS, rdir, qaLdEmptyLeafNames(wantAfterEntries), remaining, "CRC16 canonical empty leaf clean remount")
	if number, fileType, err := roFS.Lookup(rdir, []byte(candidate)); err != nil || number != created.Number || fileType != FileTypeRegular {
		t.Fatalf("clean remount lookup %q = %d/%d, %v", candidate, number, fileType, err)
	}
	if err := roFS.Unmount(); err != nil {
		t.Fatalf("clean remount unmount: %v", err)
	}
}

// TestQALargeDirEmptyLeafMetadataCsumStillCorrupt keeps the metadata_csum
// control strict: the same all-zero record bytes at a leaf position are
// still rejected as a zeroed index node, for both lookup and enumeration.
func TestQALargeDirEmptyLeafMetadataCsumStillCorrupt(t *testing.T) {
	built := qaLdBuilt(t, "empty-leaf-meta-control", "canonical", false, qaLdLeafSplitPlan())
	probe, _ := built.open(t)
	dir := built.dir(t, probe)
	if !probe.sb.HasMetadataCsum() {
		t.Fatal("metadata_csum control fixture lacks metadata_csum")
	}
	root, err := probe.dirBlock(dir, 0)
	if err != nil {
		t.Fatalf("metadata_csum control root: %v", err)
	}
	emptyLogical := uint64(le32(root, dxRootEntries+8+4))
	raw, _ := qaLdEmptyLeafOverwrite(t, built, probe, dir, emptyLogical, qaLdEmptyLeafBlock(int(probe.blockSize)))
	qaLdExpectLookupKind(t, raw, built.dirName, built.newName, KindCorrupt)
	qaLdExpectReadDirKind(t, raw, built.dirName, KindCorrupt)
}

// TestQALargeDirCRC16NonCanonicalEmptyLeafShapes verifies that CRC16 only
// accepts the exact Linux all-unused shape: nonzero trailing bytes or a
// nonzero file type remain leaf-as-index corruption, not an empty leaf.
func TestQALargeDirCRC16NonCanonicalEmptyLeafShapes(t *testing.T) {
	built := qaLdBuilt(t, "empty-leaf-crc16-shapes", "legacy", false, qaLdLeafSplitPlan())
	probe, _ := built.open(t)
	dir := built.dir(t, probe)
	blockSize := int(probe.blockSize)
	root, err := probe.dirBlock(dir, 0)
	if err != nil {
		t.Fatalf("shape control root: %v", err)
	}
	emptyLogical := uint64(le32(root, dxRootEntries+8+4))
	originalLeaf, err := probe.dirBlock(dir, emptyLogical)
	if err != nil {
		t.Fatalf("shape control original leaf: %v", err)
	}
	cases := map[string]func([]byte){
		"tail-nonzero":      func(block []byte) { block[8] = 1 },
		"file-type-nonzero": func(block []byte) { block[7] = 1 },
		"stale-tail": func(block []byte) {
			copy(block, originalLeaf)
			for i := 0; i < 8; i++ {
				block[i] = 0
			}
			putLE16(block[4:], uint16(blockSize))
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			block := qaLdEmptyLeafBlock(blockSize)
			mutate(block)
			raw, _ := qaLdEmptyLeafOverwrite(t, built, probe, dir, emptyLogical, block)
			qaLdExpectLookupKind(t, raw, built.dirName, built.newName, KindCorrupt)
			qaLdExpectReadDirKind(t, raw, built.dirName, KindCorrupt)
		})
	}
}

// TestQALargeDirCRC16ZeroIndexNodeStillCorrupt proves the empty-leaf
// allowance is not extended to an intermediate index level: replacing a
// depth-1 CRC16 index node with the same zero bytes must remain corrupt on
// descent and enumeration.
func TestQALargeDirCRC16ZeroIndexNodeStillCorrupt(t *testing.T) {
	built := qaLdBuilt(t, "empty-leaf-index-node-control", "legacy", false, qaLdDepth1NodeSplitPlan(qaLdCRCNodeLimit))
	probe, _ := built.open(t)
	dir := built.dir(t, probe)
	if probe.sb.HasMetadataCsum() {
		t.Fatal("zero-index-node control fixture unexpectedly has metadata_csum")
	}
	root, err := probe.dirBlock(dir, 0)
	if err != nil {
		t.Fatalf("zero-index-node control root: %v", err)
	}
	_, levels, count, _ := qaLdRootInfo(t, probe, dir)
	if levels != 1 || count != 2 {
		t.Fatalf("zero-index-node control depth/count = %d/%d, want 1/2", levels, count)
	}
	nodeLogical := uint64(le32(root, dxRootEntries+4))
	otherKey := uint64(le32(root, dxRootEntries+8))
	hash, supported := dirHash([]byte(built.newName), qaLdHashVersion(probe), &probe.sb.HashSeed)
	if !supported || uint64(hash) >= otherKey {
		t.Fatalf("zero-index-node candidate hash %#x does not descend into first node (other key %#x)", hash, otherKey)
	}
	raw, _ := qaLdEmptyLeafOverwrite(t, built, probe, dir, nodeLogical, qaLdEmptyLeafBlock(int(probe.blockSize)))
	qaLdExpectLookupKind(t, raw, built.dirName, built.newName, KindCorrupt)
	qaLdExpectReadDirKind(t, raw, built.dirName, KindCorrupt)
}
