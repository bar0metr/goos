package ext4

import (
	"bytes"
	"reflect"
	"runtime"
	"testing"
	"time"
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

func qaLdEmptyLeafDepth1Plan() qaLdTreePlan {
	return qaLdTreePlan{
		root: []*qaPlanNode{
			qaLdInner(qaLdLeaf(), qaLdLeaf(), qaLdLeaf(), qaLdLeaf()),
			qaLdInner(qaLdLeaf(), qaLdLeaf(), qaLdLeaf()),
		},
		leafSizes: []int{1, 1, 1, 1, 1, 1, 1},
		target:    1,
	}
}

func qaLdEmptyLeafDepth2Plan() qaLdTreePlan {
	return qaLdTreePlan{
		root: []*qaPlanNode{
			qaLdInner(
				qaLdInner(qaLdLeaf(), qaLdLeaf()),
				qaLdInner(qaLdLeaf()),
			),
			qaLdInner(qaLdInner(qaLdLeaf())),
		},
		leafSizes: []int{1, 1, 1, 1},
		target:    1,
	}
}

// qaLdEmptyLeafDepth2LargePlan has the same root and level-1 fanout as
// qaLdEmptyLeafDepth2Plan, but more one-entry leaves under the same three
// level-2 index nodes: 13 directory blocks instead of 10, with identical
// canonical-classification index fanout.
func qaLdEmptyLeafDepth2LargePlan() qaLdTreePlan {
	return qaLdTreePlan{
		root: []*qaPlanNode{
			qaLdInner(
				qaLdInner(qaLdLeaf(), qaLdLeaf(), qaLdLeaf()),
				qaLdInner(qaLdLeaf(), qaLdLeaf()),
			),
			qaLdInner(qaLdInner(qaLdLeaf(), qaLdLeaf())),
		},
		leafSizes: []int{1, 1, 1, 1, 1, 1, 1},
		target:    1,
	}
}

func qaLdEmptyLeafWideShallowPlan() qaLdTreePlan {
	root := make([]*qaPlanNode, 9)
	sizes := make([]int, 9)
	for i := range root {
		root[i] = qaLdLeaf()
		sizes[i] = 1
	}
	return qaLdTreePlan{root: root, leafSizes: sizes, target: 0}
}

type qaLdDeepEmptyFixture struct {
	built            *qaLdBuiltTree
	device           *scratchDevice
	fs               *FS
	dir              *Inode
	targetLogical    uint64
	physical         uint64
	original         []qaLdEmptyLeafEntry
	remainingEntries []qaLdEmptyLeafEntry
	remaining        map[string]uint32
	removedName      string
	nodes            []qaLdIndexNode
	root             []byte
	raw              []byte
}

func qaLdEmptyLeafNodeCounts(nodes []qaLdIndexNode) map[int]int {
	counts := map[int]int{}
	for _, node := range nodes {
		counts[node.level]++
	}
	return counts
}

// qaLdPrepareDeepEmptyLeaf builds a depth-1 or depth-2 CRC16 indexed tree,
// deletes the single entry of the target leaf through production Unlink on
// a fresh inode handle, Syncs and cleanly unmounts, overwrites the target
// physical block with the canonical Linux all-unused leaf shape, and mounts
// the resulting raw image fresh. The root and every node keep their keys
// and block numbers; the surviving names keep their inode numbers.
func qaLdPrepareDeepEmptyLeaf(t *testing.T, key, base string, largeDir bool, plan qaLdTreePlan, targetLeaf, wantDepth int) *qaLdDeepEmptyFixture {
	t.Helper()
	built := qaLdBuilt(t, key, base, largeDir, plan)
	probe, probeDevice := built.open(t)
	probeDir := built.dir(t, probe)
	if probe.sb.HasMetadataCsum() {
		t.Fatalf("%s: fixture unexpectedly has metadata_csum", key)
	}
	if got := probe.sb.Features.Incompat&incompatLargeDir != 0; got != largeDir {
		t.Fatalf("%s: large_dir=%v, want %v", key, got, largeDir)
	}
	blockSize := int(probe.blockSize)
	version, levels, count, limit := qaLdRootInfo(t, probe, probeDir)
	if version != hashHalfMD4 || levels != wantDepth || count != len(plan.root) || limit != qaLdCRCRootLimit {
		t.Fatalf("%s: root version/depth/count/limit=%d/%d/%d/%d, want %d/%d/%d/%d",
			key, version, levels, count, limit, hashHalfMD4, wantDepth, len(plan.root), qaLdCRCRootLimit)
	}
	nodes := qaLdWalkIndex(t, probe, probeDir)
	wantCounts := map[int]int{0: 1, 1: 2}
	if wantDepth == 2 {
		wantCounts[2] = 3
	}
	if got := qaLdEmptyLeafNodeCounts(nodes); !reflect.DeepEqual(got, wantCounts) {
		t.Fatalf("%s: index node level counts=%v, want %v", key, got, wantCounts)
	}
	for _, node := range nodes {
		if node.level == 0 {
			if node.limit != qaLdCRCRootLimit || node.count != len(plan.root) {
				t.Fatalf("%s: root count/limit=%d/%d", key, node.count, node.limit)
			}
		} else if node.limit != qaLdCRCNodeLimit || node.count == 0 || node.count > node.limit {
			t.Fatalf("%s: level-%d node count/limit=%d/%d", key, node.level, node.count, node.limit)
		}
	}
	probeNodes := append([]qaLdIndexNode(nil), nodes...)
	rootBefore, err := probe.dirBlock(probeDir, 0)
	if err != nil {
		t.Fatalf("%s: probe root: %v", key, err)
	}
	rootBefore = append([]byte(nil), rootBefore...)
	original := qaLdEmptyLeafEntries(t, probe, probeDir)
	targetLogical := uint64(targetLeaf + 1)
	remaining := map[string]uint32{}
	var remainingEntries []qaLdEmptyLeafEntry
	var targetEntries []qaLdEmptyLeafEntry
	for _, entry := range original {
		if entry.offset/uint64(blockSize) == targetLogical {
			targetEntries = append(targetEntries, entry)
			continue
		}
		remaining[entry.name] = entry.inode
		remainingEntries = append(remainingEntries, entry)
	}
	if len(targetEntries) != 1 {
		t.Fatalf("%s: target leaf %d has %d entries, want exactly 1", key, targetLeaf, len(targetEntries))
	}
	removed := targetEntries[0]
	if _, exists := remaining[built.newName]; exists {
		t.Fatalf("%s: candidate %q already exists", key, built.newName)
	}
	dirNow := ok(probe.Inode(probeDir.Number))
	if err := probe.Unlink(dirNow, []byte(removed.name)); err != nil {
		t.Fatalf("%s: unlink target leaf entry %q: %v", key, removed.name, err)
	}
	if err := probe.Sync(); err != nil {
		t.Fatalf("%s: sync after unlinking target leaf entry: %v", key, err)
	}
	dirNow = ok(probe.Inode(probeDir.Number))
	if dirNow.Number != probeDir.Number || dirNow.Generation != probeDir.Generation {
		t.Fatalf("%s: directory identity changed by unlink", key)
	}
	if dirNow.Size != probeDir.Size || dirNow.Blocks512 != probeDir.Blocks512 {
		t.Fatalf("%s: unlinking target leaf changed directory size/blocks", key)
	}
	if got := qaLdWalkIndex(t, probe, dirNow); !reflect.DeepEqual(got, probeNodes) {
		t.Fatalf("%s: unlinking target leaf changed root/node structure", key)
	}
	rootAfterUnlink, err := probe.dirBlock(dirNow, 0)
	if err != nil || !bytes.Equal(rootAfterUnlink, rootBefore) {
		t.Fatalf("%s: unlinking target leaf changed root bytes: %v", key, err)
	}
	afterUnlink := qaLdReadNames(t, probe, dirNow)
	if !reflect.DeepEqual(afterUnlink, remaining) {
		t.Fatalf("%s: after unlink names/inodes differ from predeclared remaining set", key)
	}
	if _, _, err := probe.Lookup(dirNow, []byte(removed.name)); KindOf(err) != KindNotFound {
		t.Fatalf("%s: removed name %q lookup: %v, want NotFound", key, removed.name, err)
	}
	physical, err := probe.dirPhysical(dirNow, targetLogical)
	if err != nil {
		t.Fatalf("%s: map target leaf %d: %v", key, targetLogical, err)
	}
	if err := probe.Unmount(); err != nil {
		t.Fatalf("%s: clean unmount before canonical leaf patch: %v", key, err)
	}
	raw := append([]byte(nil), probeDevice.data...)
	off := int(physical) * blockSize
	if off < 0 || off+blockSize > len(raw) {
		t.Fatalf("%s: target leaf physical %d outside image", key, physical)
	}
	copy(raw[off:off+blockSize], qaLdEmptyLeafBlock(blockSize))
	cleanRaw := append([]byte(nil), raw...)
	device := &scratchDevice{data: raw}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("%s: fresh mount of canonical empty leaf: %v", key, err)
	}
	dir := built.dir(t, fs)
	if dir.Number != probeDir.Number || dir.Generation != probeDir.Generation {
		t.Fatalf("%s: directory identity changed on fresh empty-leaf mount", key)
	}
	leaf, err := fs.dirBlock(dir, targetLogical)
	if err != nil || !bytes.Equal(leaf, qaLdEmptyLeafBlock(blockSize)) {
		t.Fatalf("%s: canonical empty leaf bytes not readable after fresh mount: %v", key, err)
	}
	if version, levels, count, limit := qaLdRootInfo(t, fs, dir); version != hashHalfMD4 || levels != wantDepth || count != len(plan.root) || limit != qaLdCRCRootLimit {
		t.Fatalf("%s: fresh mount root changed: %d/%d/%d/%d", key, version, levels, count, limit)
	}
	if got := qaLdWalkIndex(t, fs, dir); !reflect.DeepEqual(got, probeNodes) {
		t.Fatalf("%s: fresh mount root/node structure changed", key)
	}
	rootAfterMount, err := fs.dirBlock(dir, 0)
	if err != nil || !bytes.Equal(rootAfterMount, rootBefore) {
		t.Fatalf("%s: fresh mount root bytes changed: %v", key, err)
	}
	return &qaLdDeepEmptyFixture{
		built: built, device: device, fs: fs, dir: dir,
		targetLogical: targetLogical, physical: physical,
		original: original, remainingEntries: remainingEntries, remaining: remaining,
		removedName: removed.name, nodes: probeNodes, root: append([]byte(nil), rootBefore...),
		raw: cleanRaw,
	}
}

func qaLdEmptyLeafAtCursor(t *testing.T, fs *FS, dir *Inode, cursor uint64) []string {
	t.Helper()
	var names []string
	if _, err := fs.ReadDir(dir, cursor, func(entry *DirEntry) bool {
		names = append(names, string(entry.Name()))
		return true
	}); err != nil {
		t.Fatalf("ReadDir from cursor %d: %v", cursor, err)
	}
	return names
}

func qaLdEmptyLeafExpectedFrom(entries []qaLdEmptyLeafEntry, cursor uint64) []string {
	var names []string
	for _, entry := range entries {
		if entry.offset >= cursor {
			names = append(names, entry.name)
		}
	}
	return names
}

func qaLdEmptyLeafPrefetchPass(t *testing.T, fs *FS, dir *Inode) int {
	t.Helper()
	var entries [MaxReaddirPrefetchEntries]DirEntry
	var inodes [MaxReaddirPrefetchEntries]Inode
	total := 0
	cursor := uint64(0)
	for pages := 0; ; pages++ {
		if pages > 1000 {
			t.Fatal("PrefetchDir did not finish")
		}
		count, next, end, err := fs.PrefetchDir(fs.List(), dir, cursor, &entries, &inodes)
		if err != nil {
			t.Fatalf("PrefetchDir pass: %v", err)
		}
		total += count
		if end {
			return total
		}
		if next <= cursor {
			t.Fatalf("PrefetchDir cursor did not progress: %d -> %d", cursor, next)
		}
		cursor = next
	}
}

func qaLdCheckDeepCanonicalEmptyLeaf(t *testing.T, fx *qaLdDeepEmptyFixture, wantDepth int) {
	t.Helper()
	fs, dir, built := fx.fs, fx.dir, fx.built
	blockSize := uint64(fs.blockSize)
	if _, _, err := fs.Lookup(dir, []byte(built.newName)); KindOf(err) != KindNotFound {
		t.Fatalf("%s: missing lookup hashing to empty leaf: %v, want NotFound", built.key, err)
	}
	if _, _, err := fs.Lookup(dir, []byte(fx.removedName)); KindOf(err) != KindNotFound {
		t.Fatalf("%s: removed name %q lookup: %v, want NotFound", built.key, fx.removedName, err)
	}
	qaLdEmptyLeafAssertLookupAll(t, fs, dir, fx.remainingEntries, fx.remaining)
	wantBefore := qaLdEmptyLeafNames(fx.remainingEntries)
	qaLdEmptyLeafAssertLists(t, fs, dir, wantBefore, fx.remaining, built.key+" before create")
	identity := *dir
	cursorsBefore := []uint64{fx.targetLogical * blockSize, fx.targetLogical*blockSize + blockSize/2}
	for _, entry := range fx.remainingEntries {
		if entry.offset < fx.targetLogical*blockSize {
			cursorsBefore = append(cursorsBefore, entry.offset)
		}
	}
	for _, cursor := range cursorsBefore {
		if got, want := qaLdEmptyLeafAtCursor(t, fs, dir, cursor), qaLdEmptyLeafExpectedFrom(fx.remainingEntries, cursor); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: ReadDir at cursor %d across/at empty leaf: got %q, want %q", built.key, cursor, got, want)
		}
	}
	created, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("%s: create %q into canonical empty leaf: %v", built.key, built.newName, err)
	}
	afterDir := ok(fs.Inode(dir.Number))
	if afterDir.Number != identity.Number || afterDir.Generation != identity.Generation {
		t.Fatalf("%s: create changed directory identity", built.key)
	}
	if afterDir.Size != identity.Size || afterDir.Blocks512 != identity.Blocks512 {
		t.Fatalf("%s: create into empty leaf changed size/blocks: %d/%d -> %d/%d",
			built.key, identity.Size, identity.Blocks512, afterDir.Size, afterDir.Blocks512)
	}
	if version, levels, count, limit := qaLdRootInfo(t, fs, afterDir); version != hashHalfMD4 || levels != wantDepth || count != fx.built.rootCount || limit != qaLdCRCRootLimit {
		t.Fatalf("%s: create changed root depth/count/limit = %d/%d/%d", built.key, levels, count, limit)
	}
	if got, err := fs.dirBlock(afterDir, 0); err != nil || !bytes.Equal(got, fx.root) {
		t.Fatalf("%s: create changed root key mapping: %v", built.key, err)
	}
	if got := qaLdWalkIndex(t, fs, afterDir); !reflect.DeepEqual(got, fx.nodes) {
		t.Fatalf("%s: create changed index-node recognition/structure", built.key)
	}
	fx.remaining[built.newName] = created.Number
	newEntry := qaLdEmptyLeafEntry{name: built.newName, inode: created.Number, fileType: FileTypeRegular, offset: fx.targetLogical * blockSize}
	var wantAfter []qaLdEmptyLeafEntry
	inserted := false
	for _, entry := range fx.original {
		if entry.offset/blockSize == fx.targetLogical {
			if !inserted {
				wantAfter = append(wantAfter, newEntry)
				inserted = true
			}
			continue
		}
		wantAfter = append(wantAfter, entry)
	}
	if !inserted {
		t.Fatalf("%s: target leaf %d was not present in original listing", built.key, fx.targetLogical)
	}
	qaLdEmptyLeafAssertLookupAll(t, fs, afterDir, wantAfter, fx.remaining)
	qaLdEmptyLeafAssertLists(t, fs, afterDir, qaLdEmptyLeafNames(wantAfter), fx.remaining, built.key+" after create")
	for _, cursor := range []uint64{fx.targetLogical * blockSize, fx.targetLogical*blockSize + blockSize/2} {
		if got, want := qaLdEmptyLeafAtCursor(t, fs, afterDir, cursor), qaLdEmptyLeafExpectedFrom(wantAfter, cursor); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: ReadDir after create at cursor %d: got %q, want %q", built.key, cursor, got, want)
		}
	}
	syncCheck(t, fs, fx.device)
	rawLeaf := fx.device.data[int(fx.physical)*int(blockSize) : (int(fx.physical)+1)*int(blockSize)]
	if le32(rawLeaf, 0) != created.Number || recLen(rawLeaf, 0) != int(blockSize) ||
		int(rawLeaf[6]) != len(built.newName) || rawLeaf[7] != FileTypeRegular {
		t.Fatalf("%s: synced created record inode=%d recLen=%d nameLen=%d type=%d",
			built.key, le32(rawLeaf, 0), recLen(rawLeaf, 0), rawLeaf[6], rawLeaf[7])
	}
	for i := 8 + len(built.newName); i < len(rawLeaf); i++ {
		if rawLeaf[i] != 0 {
			t.Fatalf("%s: synced created record nonzero padding byte %#x at %d", built.key, rawLeaf[i], i)
		}
	}
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s: clean unmount after create into empty leaf: %v", built.key, err)
	}
	checkVolume(t, fx.device)
	roDevice := &scratchDevice{data: append([]byte(nil), fx.device.data...)}
	roFS, err := Mount(roDevice, Options{})
	if err != nil {
		t.Fatalf("%s: clean read-only remount: %v", built.key, err)
	}
	if roDevice.writes != 0 {
		t.Fatalf("%s: clean read-only remount wrote %d times", built.key, roDevice.writes)
	}
	rdir := built.dir(t, roFS)
	if rdir.Number != identity.Number || rdir.Generation != identity.Generation {
		t.Fatalf("%s: clean remount directory identity changed", built.key)
	}
	qaLdEmptyLeafAssertLookupAll(t, roFS, rdir, wantAfter, fx.remaining)
	qaLdEmptyLeafAssertLists(t, roFS, rdir, qaLdEmptyLeafNames(wantAfter), fx.remaining, built.key+" clean remount")
	if err := roFS.Unmount(); err != nil {
		t.Fatalf("%s: clean remount unmount: %v", built.key, err)
	}
}

func TestQALargeDirCRC16CanonicalEmptyLeafDepth1(t *testing.T) {
	fx := qaLdPrepareDeepEmptyLeaf(t, "empty-leaf-crc16-depth1", "legacy", false, qaLdEmptyLeafDepth1Plan(), 1, 1)
	qaLdCheckDeepCanonicalEmptyLeaf(t, fx, 1)
}

func TestQALargeDirCRC16CanonicalEmptyLeafDepth2LargeDir(t *testing.T) {
	fx := qaLdPrepareDeepEmptyLeaf(t, "empty-leaf-crc16-depth2", "legacy", true, qaLdEmptyLeafDepth2Plan(), 1, 2)
	qaLdCheckDeepCanonicalEmptyLeaf(t, fx, 2)
}

func TestQALargeDirCRC16ZeroIndexNodeDepth2StillCorrupt(t *testing.T) {
	built := qaLdBuilt(t, "empty-leaf-depth2-zero-node", "legacy", true, qaLdEmptyLeafDepth2Plan())
	probe, _ := built.open(t)
	dir := built.dir(t, probe)
	nodes := qaLdWalkIndex(t, probe, dir)
	targetLogical := uint64(2)
	var nodeLogical uint64
	for _, node := range nodes {
		if node.level != 2 {
			continue
		}
		for _, child := range node.blocks {
			if child == targetLogical {
				nodeLogical = node.block
			}
		}
	}
	if nodeLogical == 0 {
		t.Fatalf("depth2 target leaf %d has no level-2 index ancestor", targetLogical)
	}
	raw, _ := qaLdEmptyLeafOverwrite(t, built, probe, dir, nodeLogical, qaLdEmptyLeafBlock(int(probe.blockSize)))
	qaLdExpectLookupKind(t, raw, built.dirName, built.newName, KindCorrupt)
	qaLdExpectReadDirKind(t, raw, built.dirName, KindCorrupt)
}

// qaLdEmptyLeafNonCanonicalControl mounts the same clean raw image as fx
// after changing only the canonical empty leaf's name_len from 0 to 1. The
// block still has inode 0, a block-spanning rec_len and zero trailing bytes,
// but it is not isCanonicalEmptyLeaf and not isIndexNode, so ReadDir scans it
// through the ordinary leaf path without invoking canonical classification.
func qaLdEmptyLeafNonCanonicalControl(t *testing.T, fx *qaLdDeepEmptyFixture) (*FS, *Inode) {
	t.Helper()
	blockSize := int(fx.fs.blockSize)
	raw := append([]byte(nil), fx.raw...)
	leaf := raw[int(fx.physical)*blockSize : (int(fx.physical)+1)*blockSize]
	want := qaLdEmptyLeafBlock(blockSize)
	if !bytes.Equal(leaf, want) {
		t.Fatalf("%s: control base leaf is not the canonical empty shape", fx.built.key)
	}
	leaf[6] = 1
	device := &scratchDevice{data: raw}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("%s: mount noncanonical control: %v", fx.built.key, err)
	}
	return fs, fx.built.dir(t, fs)
}

func qaLdMeasureReadDirAllocs(t *testing.T, fs *FS, dir *Inode, wantEntries int, what string) (float64, uint64, uint64) {
	t.Helper()
	seen := 0
	var readErr error
	emit := func(*DirEntry) bool { seen++; return true }
	if _, err := fs.ReadDir(dir, 0, emit); err != nil {
		t.Fatalf("%s: warm ReadDir: %v", what, err)
	}
	if seen != wantEntries {
		t.Fatalf("%s: warm ReadDir saw %d entries, want %d", what, seen, wantEntries)
	}
	readsBefore, hitsBefore := fs.cache.reads, fs.cache.hits
	const measuredRuns = 10
	allocs := testing.AllocsPerRun(measuredRuns, func() {
		seen = 0
		if _, err := fs.ReadDir(dir, 0, emit); err != nil {
			readErr = err
		}
	})
	if readErr != nil {
		t.Fatalf("%s: measured ReadDir: %v", what, readErr)
	}
	if seen != wantEntries {
		t.Fatalf("%s: measured ReadDir saw %d entries, want %d", what, seen, wantEntries)
	}
	readsDelta, hitsDelta := fs.cache.reads-readsBefore, fs.cache.hits-hitsBefore
	if readsDelta != 0 {
		t.Fatalf("%s: repeated ReadDir read %d device blocks after the warm cache", what, readsDelta)
	}
	if hitsDelta == 0 {
		t.Fatalf("%s: repeated ReadDir produced no cache hits", what)
	}
	return allocs, readsDelta, hitsDelta
}

func qaLdMeasureReadDirBytes(t *testing.T, fs *FS, dir *Inode, wantEntries int, what string, runs int) float64 {
	t.Helper()
	seen := 0
	var readErr error
	emit := func(*DirEntry) bool { seen++; return true }
	if _, err := fs.ReadDir(dir, 0, emit); err != nil {
		t.Fatalf("%s: warm byte ReadDir: %v", what, err)
	}
	if seen != wantEntries {
		t.Fatalf("%s: warm byte ReadDir saw %d entries, want %d", what, seen, wantEntries)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < runs; i++ {
		seen = 0
		if _, err := fs.ReadDir(dir, 0, emit); err != nil {
			readErr = err
		}
	}
	runtime.ReadMemStats(&after)
	if readErr != nil {
		t.Fatalf("%s: measured byte ReadDir: %v", what, readErr)
	}
	if seen != wantEntries {
		t.Fatalf("%s: measured byte ReadDir saw %d entries, want %d", what, seen, wantEntries)
	}
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(runs)
}

// TestQALargeDirCanonicalLeafReadDirAllocations measures host allocation,
// repeated traversal, read counters and retention on CRC16 canonical-empty
// directories and controls. The classification assertion compares each
// canonical-empty fixture with the same-shaped noncanonical control (only
// the empty leaf's name_len is 1), so the baseline per-block dirBlock copies
// cancel. The incremental allocation count must be bounded by twice the
// root/index-parent fanout and equal for two depth-2 fixtures with the same
// root/parent fanout but 10 versus 13 directory blocks; no directory-sized
// bitmap allocation is allowed. Devices are fault-free scratch images and
// all measured values are logged for the validation record.
func TestQALargeDirCanonicalLeafReadDirAllocations(t *testing.T) {
	deltas := map[string]float64{}
	byteDeltas := map[string]float64{}
	for _, name := range []string{"depth1-canonical", "depth2-canonical-large-dir", "depth2-canonical-large-13blocks", "wide-shallow-control"} {
		t.Run(name, func(t *testing.T) {
			var fs *FS
			var dir *Inode
			var wantEntries int
			var fx *qaLdDeepEmptyFixture
			var rootFanout int
			wantBlocks := 10
			switch name {
			case "depth1-canonical":
				fx = qaLdPrepareDeepEmptyLeaf(t, "alloc-empty-leaf-depth1", "legacy", false, qaLdEmptyLeafDepth1Plan(), 1, 1)
				fs, dir, wantEntries = fx.fs, fx.dir, len(fx.remainingEntries)
				rootFanout = len(qaLdEmptyLeafDepth1Plan().root)
			case "depth2-canonical-large-dir":
				fx = qaLdPrepareDeepEmptyLeaf(t, "alloc-empty-leaf-depth2", "legacy", true, qaLdEmptyLeafDepth2Plan(), 1, 2)
				fs, dir, wantEntries = fx.fs, fx.dir, len(fx.remainingEntries)
				rootFanout = len(qaLdEmptyLeafDepth2Plan().root)
			case "depth2-canonical-large-13blocks":
				fx = qaLdPrepareDeepEmptyLeaf(t, "alloc-empty-leaf-depth2-large", "legacy", true, qaLdEmptyLeafDepth2LargePlan(), 1, 2)
				fs, dir, wantEntries = fx.fs, fx.dir, len(fx.remainingEntries)
				rootFanout = len(qaLdEmptyLeafDepth2LargePlan().root)
				wantBlocks = 13
			case "wide-shallow-control":
				built := qaLdBuilt(t, "alloc-wide-shallow-control", "legacy", false, qaLdEmptyLeafWideShallowPlan())
				fs, _ = built.open(t)
				dir = built.dir(t, fs)
				orig := qaLdEmptyLeafEntries(t, fs, dir)
				wantEntries = len(orig)
			}
			blockCount := int(dir.Size / uint64(fs.blockSize))
			if blockCount != wantBlocks {
				t.Fatalf("%s: blocks=%d, want %d", name, blockCount, wantBlocks)
			}
			seen := 0
			var readErr error
			emit := func(*DirEntry) bool { seen++; return true }
			if _, err := fs.ReadDir(dir, 0, emit); err != nil {
				t.Fatalf("%s: warm ReadDir: %v", name, err)
			}
			if seen != wantEntries {
				t.Fatalf("%s: warm ReadDir saw %d entries, want %d", name, seen, wantEntries)
			}
			readsBefore := fs.cache.reads
			hitsBefore := fs.cache.hits
			const measuredRuns = 10
			allocs := testing.AllocsPerRun(measuredRuns, func() {
				seen = 0
				if _, err := fs.ReadDir(dir, 0, emit); err != nil {
					readErr = err
				}
			})
			if readErr != nil {
				t.Fatalf("%s: measured ReadDir: %v", name, readErr)
			}
			if seen != wantEntries {
				t.Fatalf("%s: measured ReadDir saw %d entries, want %d", name, seen, wantEntries)
			}
			readsDelta := fs.cache.reads - readsBefore
			hitsDelta := fs.cache.hits - hitsBefore
			if readsDelta != 0 {
				t.Fatalf("%s: repeated ReadDir read %d device blocks after the warm cache", name, readsDelta)
			}
			if hitsDelta == 0 {
				t.Fatal("repeated ReadDir produced no cache hits")
			}
			controlAllocs := -1.0
			controlBytes := -1.0
			deltaAllocs := 0.0
			maxDelta := 0.0
			deltaBytes := 0.0
			maxDeltaBytes := 0.0
			if fx != nil {
				controlFS, controlDir := qaLdEmptyLeafNonCanonicalControl(t, fx)
				controlAllocs, _, _ = qaLdMeasureReadDirAllocs(t, controlFS, controlDir, wantEntries, name+" noncanonical control")
				controlBytes = qaLdMeasureReadDirBytes(t, controlFS, controlDir, wantEntries, name+" noncanonical control", 32)
				deltaAllocs = allocs - controlAllocs
				// The bounded classification/scaffolding adds a constant
				// number of allocations per call, bounded by twice the root
				// and depth-1 parent fanout. Both depth-2 sizes have the same
				// root/parent fanout and therefore the same delta. The old
				// bitmap path added directory-sized allocation and extra node
				// copies and exceeded this bound.
				maxDelta = float64(2 * (1 + rootFanout))
				if deltaAllocs <= 0 || deltaAllocs > maxDelta {
					t.Fatalf("%s: canonical classification delta=%.2f allocs/run (canonical=%.2f control=%.2f), want 0<delta<=%.0f",
						name, deltaAllocs, allocs, controlAllocs, maxDelta)
				}
				deltas[name] = deltaAllocs
			}
			canonicalBytes := qaLdMeasureReadDirBytes(t, fs, dir, wantEntries, name+" canonical", 32)
			if fx != nil {
				deltaBytes = canonicalBytes - controlBytes
				// Full validation reuses depth-indexed block buffers; its
				// byte cost is fixed by index depth, not directory blocks.
				// The bound allows three block-sized buffers plus small
				// allocator headers/escape overhead.
				maxDeltaBytes = 3*float64(fs.blockSize) + 1024
				if deltaBytes <= 0 || deltaBytes > maxDeltaBytes {
					t.Fatalf("%s: canonical classification byte delta=%.0f (canonical=%.0f control=%.0f), want 0<delta<=%.0f",
						name, deltaBytes, canonicalBytes, controlBytes, maxDeltaBytes)
				}
				byteDeltas[name] = deltaBytes
			}
			if got := qaLdEmptyLeafPrefetchPass(t, fs, dir); got != wantEntries {
				t.Fatalf("%s: warm PrefetchDir pass saw %d entries, want %d", name, got, wantEntries)
			}
			prefetchReadsBefore, prefetchFetchesBefore := fs.list.reads, fs.list.fetches
			const prefetchRuns = 10
			for i := 0; i < prefetchRuns; i++ {
				if got := qaLdEmptyLeafPrefetchPass(t, fs, dir); got != wantEntries {
					t.Fatalf("%s: repeated PrefetchDir pass %d saw %d entries, want %d", name, i, got, wantEntries)
				}
			}
			prefetchReadsDelta := fs.list.reads - prefetchReadsBefore
			prefetchFetchesDelta := fs.list.fetches - prefetchFetchesBefore
			if prefetchReadsDelta != 0 {
				t.Fatalf("%s: repeated PrefetchDir read %d inode blocks after the warm pass", name, prefetchReadsDelta)
			}
			if prefetchFetchesDelta == 0 {
				t.Fatal("repeated PrefetchDir produced no prefetch fetches")
			}
			start := time.Now()
			for i := 0; i < 50; i++ {
				seen = 0
				if _, err := fs.ReadDir(dir, 0, emit); err != nil {
					t.Fatalf("%s: timing ReadDir: %v", name, err)
				}
			}
			elapsed := time.Since(start)
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			for i := 0; i < 50; i++ {
				seen = 0
				if _, err := fs.ReadDir(dir, 0, emit); err != nil {
					t.Fatalf("%s: retention ReadDir: %v", name, err)
				}
				if got := qaLdEmptyLeafPrefetchPass(t, fs, dir); got != wantEntries {
					t.Fatalf("%s: retention PrefetchDir saw %d entries, want %d", name, got, wantEntries)
				}
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			heapDelta := int64(after.HeapAlloc) - int64(before.HeapAlloc)
			t.Logf("READDIR_ALLOCS %s blocks=%d entries=%d read_allocs_per_run=%.2f control_allocs_per_run=%.2f classification_delta=%.2f max_classification_delta=%.0f cache_reads_delta=%d cache_hits_delta=%d prefetch_runs=%d prefetch_reads_delta=%d prefetch_fetches_delta=%d elapsed_50_readdir=%s heap_live_delta_bytes=%d",
				name, blockCount, wantEntries, allocs, controlAllocs, deltaAllocs, maxDelta, readsDelta, hitsDelta,
				prefetchRuns, prefetchReadsDelta, prefetchFetchesDelta, elapsed, heapDelta)
			t.Logf("READDIR_ALLOC_BYTES %s blocks=%d entries=%d canonical_bytes_per_run=%.0f control_bytes_per_run=%.0f classification_byte_delta=%.0f max_byte_delta=%.0f",
				name, blockCount, wantEntries, canonicalBytes, controlBytes, deltaBytes, maxDeltaBytes)
		})
	}
	if deltas["depth2-canonical-large-dir"] != deltas["depth2-canonical-large-13blocks"] {
		t.Fatalf("depth2 canonical classification delta changed with directory size: 10-block=%.2f 13-block=%.2f",
			deltas["depth2-canonical-large-dir"], deltas["depth2-canonical-large-13blocks"])
	}
	byteDeltaDiff := byteDeltas["depth2-canonical-large-dir"] - byteDeltas["depth2-canonical-large-13blocks"]
	if byteDeltaDiff < 0 {
		byteDeltaDiff = -byteDeltaDiff
	}
	if byteDeltaDiff > 64 {
		t.Fatalf("depth2 canonical classification byte delta changed with directory size: 10-block=%.0f 13-block=%.0f",
			byteDeltas["depth2-canonical-large-dir"], byteDeltas["depth2-canonical-large-13blocks"])
	}
}

func qaLdThresholdEmptyPlan(depth int) qaLdTreePlan {
	const leaves = 515
	children := make([]*qaPlanNode, leaves)
	sizes := make([]int, leaves)
	for i := range children {
		children[i] = qaLdLeaf()
		sizes[i] = 1
	}
	var root []*qaPlanNode
	if depth == 1 {
		root = []*qaPlanNode{qaLdInner(children[:511]...), qaLdInner(children[511:]...)}
	} else {
		root = []*qaPlanNode{qaLdInner(qaLdInner(children[:511]...), qaLdInner(children[511:]...))}
	}
	return qaLdTreePlan{root: root, leafSizes: sizes, target: 0}
}

type qaLdThresholdEmptyFixture struct {
	built            *qaLdBuiltTree
	device           *scratchDevice
	fs               *FS
	dir              *Inode
	raw              []byte
	live             []qaLdEmptyLeafEntry
	liveMap          map[string]uint32
	removedName      string
	nodes            []qaLdIndexNode
	root             []byte
	controlPhysical  uint64
	zeroNodeLogical  uint64
	zeroNodePhysical uint64
	zeroLiveName     string
}

// qaLdPrepareThresholdEmptyLeaf builds a 515-leaf CRC16 tree (depth 1 or
// depth 2 large_dir) with live entries at leaf indices 0, 255 and 511 and
// 512 one-entry leaves deleted through production Unlink, Sync, clean
// Unmount, followed by replacing every deleted leaf block with the canonical
// Linux all-unused shape. This exceeds the 511-block on-demand threshold so
// ReadDir must take the full index-tree validation branch.
func qaLdPrepareThresholdEmptyLeaf(t *testing.T, key, base string, largeDir bool, depth int) *qaLdThresholdEmptyFixture {
	t.Helper()
	plan := qaLdThresholdEmptyPlan(depth)
	built := qaLdBuilt(t, key, base, largeDir, plan)
	probe, probeDevice := built.open(t)
	probeDir := built.dir(t, probe)
	if probe.sb.HasMetadataCsum() {
		t.Fatalf("%s: threshold fixture unexpectedly has metadata_csum", key)
	}
	if got := probe.sb.Features.Incompat&incompatLargeDir != 0; got != largeDir {
		t.Fatalf("%s: threshold large_dir=%v, want %v", key, got, largeDir)
	}
	blockSize := int(probe.blockSize)
	version, levels, count, limit := qaLdRootInfo(t, probe, probeDir)
	if version != hashHalfMD4 || levels != depth || count != len(plan.root) || limit != qaLdCRCRootLimit {
		t.Fatalf("%s: threshold root depth/count/limit=%d/%d/%d, want %d/%d/%d",
			key, levels, count, limit, depth, len(plan.root), qaLdCRCRootLimit)
	}
	nodes := qaLdWalkIndex(t, probe, probeDir)
	wantCounts := map[int]int{0: 1, 1: 2}
	if depth == 2 {
		wantCounts = map[int]int{0: 1, 1: 1, 2: 2}
	}
	if got := qaLdEmptyLeafNodeCounts(nodes); !reflect.DeepEqual(got, wantCounts) {
		t.Fatalf("%s: threshold node level counts=%v, want %v", key, got, wantCounts)
	}
	rootBefore, err := probe.dirBlock(probeDir, 0)
	if err != nil {
		t.Fatalf("%s: threshold probe root: %v", key, err)
	}
	rootBefore = append([]byte(nil), rootBefore...)
	original := qaLdEmptyLeafEntries(t, probe, probeDir)
	if len(original) != 515 {
		t.Fatalf("%s: threshold fixture has %d entries, want 515", key, len(original))
	}
	liveIndex := map[uint64]bool{0: true, 255: true, 511: true}
	liveMap := map[string]uint32{}
	var live []qaLdEmptyLeafEntry
	var removed []qaLdEmptyLeafEntry
	canonicalLogical := map[uint64]bool{}
	for _, entry := range original {
		logical := entry.offset / uint64(blockSize)
		if logical < 1 || logical > 515 {
			t.Fatalf("%s: threshold entry %q in unexpected logical block %d", key, entry.name, logical)
		}
		if liveIndex[logical-1] {
			live = append(live, entry)
			liveMap[entry.name] = entry.inode
			continue
		}
		removed = append(removed, entry)
		canonicalLogical[logical] = true
	}
	if len(live) != 3 || len(removed) != 512 || len(canonicalLogical) != 512 {
		t.Fatalf("%s: threshold live=%d removed=%d canonical=%d, want 3/512/512", key, len(live), len(removed), len(canonicalLogical))
	}
	for _, entry := range removed {
		dirNow := ok(probe.Inode(probeDir.Number))
		if err := probe.Unlink(dirNow, []byte(entry.name)); err != nil {
			t.Fatalf("%s: unlink threshold leaf entry %q: %v", key, entry.name, err)
		}
	}
	if err := probe.Sync(); err != nil {
		t.Fatalf("%s: threshold sync: %v", key, err)
	}
	dirNow := ok(probe.Inode(probeDir.Number))
	if dirNow.Number != probeDir.Number || dirNow.Generation != probeDir.Generation || dirNow.Size != probeDir.Size || dirNow.Blocks512 != probeDir.Blocks512 {
		t.Fatalf("%s: threshold directory identity/size changed by unlink lifecycle", key)
	}
	if got := qaLdWalkIndex(t, probe, dirNow); !reflect.DeepEqual(got, nodes) {
		t.Fatalf("%s: threshold unlink changed root/node structure", key)
	}
	if got, err := probe.dirBlock(dirNow, 0); err != nil || !bytes.Equal(got, rootBefore) {
		t.Fatalf("%s: threshold unlink changed root bytes: %v", key, err)
	}
	if got := qaLdReadNames(t, probe, dirNow); !reflect.DeepEqual(got, liveMap) {
		t.Fatalf("%s: threshold after unlink names/inodes differ from live set", key)
	}
	if _, _, err := probe.Lookup(dirNow, []byte(removed[0].name)); KindOf(err) != KindNotFound {
		t.Fatalf("%s: removed threshold name %q lookup: %v, want NotFound", key, removed[0].name, err)
	}
	physical := map[uint64]uint64{}
	for logical := range canonicalLogical {
		p, err := probe.dirPhysical(dirNow, logical)
		if err != nil {
			t.Fatalf("%s: map threshold canonical leaf %d: %v", key, logical, err)
		}
		physical[logical] = p
	}
	var zeroNodeLogical uint64
	var zeroLiveName string
	for _, entry := range live {
		if entry.offset/uint64(blockSize) == 512 {
			zeroLiveName = entry.name
		}
	}
	for _, node := range nodes {
		if node.level != depth {
			continue
		}
		for _, child := range node.blocks {
			if child == 512 {
				zeroNodeLogical = node.block
			}
		}
	}
	if zeroNodeLogical == 0 || zeroLiveName == "" {
		t.Fatalf("%s: threshold index ancestor for live leaf 512 not found", key)
	}
	zeroNodePhysical, err := probe.dirPhysical(dirNow, zeroNodeLogical)
	if err != nil {
		t.Fatalf("%s: map threshold zeroable node %d: %v", key, zeroNodeLogical, err)
	}
	if err := probe.Unmount(); err != nil {
		t.Fatalf("%s: threshold clean unmount: %v", key, err)
	}
	raw := append([]byte(nil), probeDevice.data...)
	for _, p := range physical {
		off := int(p) * blockSize
		copy(raw[off:off+blockSize], qaLdEmptyLeafBlock(blockSize))
	}
	cleanRaw := append([]byte(nil), raw...)
	device := &scratchDevice{data: raw}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("%s: fresh threshold mount: %v", key, err)
	}
	dir := built.dir(t, fs)
	if dir.Number != probeDir.Number || dir.Generation != probeDir.Generation {
		t.Fatalf("%s: threshold directory identity changed on fresh mount", key)
	}
	if version, levels, count, limit := qaLdRootInfo(t, fs, dir); version != hashHalfMD4 || levels != depth || count != len(plan.root) || limit != qaLdCRCRootLimit {
		t.Fatalf("%s: threshold fresh mount root changed", key)
	}
	if got := qaLdWalkIndex(t, fs, dir); !reflect.DeepEqual(got, nodes) {
		t.Fatalf("%s: threshold fresh mount root/node structure changed", key)
	}
	if got, err := fs.dirBlock(dir, 0); err != nil || !bytes.Equal(got, rootBefore) {
		t.Fatalf("%s: threshold fresh mount root bytes changed: %v", key, err)
	}
	for _, p := range physical {
		off := int(p) * blockSize
		if !bytes.Equal(cleanRaw[off:off+blockSize], qaLdEmptyLeafBlock(blockSize)) {
			t.Fatalf("%s: threshold canonical leaf physical %d not patched", key, p)
		}
	}
	controlLogical := uint64(0)
	for logical := range canonicalLogical {
		if controlLogical == 0 || logical < controlLogical {
			controlLogical = logical
		}
	}
	return &qaLdThresholdEmptyFixture{
		built: built, device: device, fs: fs, dir: dir, raw: cleanRaw,
		live: live, liveMap: liveMap, removedName: removed[0].name,
		nodes: nodes, root: append([]byte(nil), rootBefore...),
		controlPhysical: physical[controlLogical],
		zeroNodeLogical: zeroNodeLogical, zeroNodePhysical: zeroNodePhysical,
		zeroLiveName: zeroLiveName,
	}
}

func qaLdMeasureReadDirAllocsUncached(t *testing.T, fs *FS, dir *Inode, wantEntries int, what string) float64 {
	t.Helper()
	seen := 0
	var readErr error
	emit := func(*DirEntry) bool { seen++; return true }
	if _, err := fs.ReadDir(dir, 0, emit); err != nil {
		t.Fatalf("%s: warm uncached ReadDir: %v", what, err)
	}
	if seen != wantEntries {
		t.Fatalf("%s: warm uncached ReadDir saw %d entries, want %d", what, seen, wantEntries)
	}
	allocs := testing.AllocsPerRun(3, func() {
		seen = 0
		if _, err := fs.ReadDir(dir, 0, emit); err != nil {
			readErr = err
		}
	})
	if readErr != nil {
		t.Fatalf("%s: measured uncached ReadDir: %v", what, readErr)
	}
	if seen != wantEntries {
		t.Fatalf("%s: measured uncached ReadDir saw %d entries, want %d", what, seen, wantEntries)
	}
	return allocs
}

func qaLdCheckThresholdEmptyLeaf(t *testing.T, fx *qaLdThresholdEmptyFixture, depth int) {
	t.Helper()
	fs, dir, built := fx.fs, fx.dir, fx.built
	blockSize := uint64(fs.blockSize)
	liveSeq := qaLdEmptyLeafNames(fx.live)
	if len(liveSeq) != 3 {
		t.Fatalf("%s: threshold live entries=%d, want 3", built.key, len(liveSeq))
	}
	qaLdEmptyLeafAssertLookupAll(t, fs, dir, fx.live, fx.liveMap)
	if _, _, err := fs.Lookup(dir, []byte(fx.removedName)); KindOf(err) != KindNotFound {
		t.Fatalf("%s: removed threshold name %q lookup: %v, want NotFound", built.key, fx.removedName, err)
	}
	qaLdEmptyLeafAssertLists(t, fs, dir, liveSeq, fx.liveMap, built.key+" threshold")
	for _, cursor := range []uint64{2 * blockSize, 300 * blockSize, 512 * blockSize} {
		if got, want := qaLdEmptyLeafAtCursor(t, fs, dir, cursor), qaLdEmptyLeafExpectedFrom(fx.live, cursor); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: threshold ReadDir at cursor %d: got %q, want %q", built.key, cursor, got, want)
		}
	}
	// Isolate the full-validation branch cost: the control differs only by
	// name_len 0->1 in one canonical leaf, leaving 511 canonical blocks, so
	// it stays on the on-demand path. Both scan the same 515 blocks.
	controlRaw := append([]byte(nil), fx.raw...)
	controlBlockSize := int(blockSize)
	controlLeaf := controlRaw[int(fx.controlPhysical)*controlBlockSize : (int(fx.controlPhysical)+1)*controlBlockSize]
	if !bytes.Equal(controlLeaf, qaLdEmptyLeafBlock(controlBlockSize)) {
		t.Fatalf("%s: threshold control block not canonical", built.key)
	}
	controlLeaf[6] = 1
	controlDevice := &scratchDevice{data: controlRaw}
	controlFS, err := mountScratch(controlDevice, testClock())
	if err != nil {
		t.Fatalf("%s: mount threshold noncanonical control: %v", built.key, err)
	}
	controlDir := built.dir(t, controlFS)
	controlEntries := len(qaLdEmptyLeafEntries(t, controlFS, controlDir))
	if controlEntries != len(fx.live) {
		t.Fatalf("%s: threshold control entries=%d, want %d", built.key, controlEntries, len(fx.live))
	}
	canonicalAllocs := qaLdMeasureReadDirAllocsUncached(t, fs, dir, len(fx.live), built.key+" threshold canonical")
	controlAllocs := qaLdMeasureReadDirAllocsUncached(t, controlFS, controlDir, len(fx.live), built.key+" threshold control")
	delta := canonicalAllocs - controlAllocs
	const maxThresholdDelta = 6.0
	if delta > maxThresholdDelta {
		t.Fatalf("%s: threshold full-validation allocation delta=%.2f (canonical=%.2f control=%.2f), want <=%.0f",
			built.key, delta, canonicalAllocs, controlAllocs, maxThresholdDelta)
	}
	t.Logf("THRESHOLD_READDIR_ALLOCS depth=%d blocks=%d live_entries=%d canonical_allocs=%.2f control_allocs=%.2f delta=%.2f bound=%.0f",
		depth, int(dir.Size/blockSize), len(fx.live), canonicalAllocs, controlAllocs, delta, maxThresholdDelta)
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s: threshold clean unmount: %v", built.key, err)
	}
	checkVolume(t, fx.device)
	// Full validation at >511 canonical blocks must still reject a zeroed
	// index node, even when hundreds of valid canonical leaves precede it.
	badRaw := append([]byte(nil), fx.raw...)
	off := int(fx.zeroNodePhysical) * controlBlockSize
	copy(badRaw[off:off+controlBlockSize], qaLdEmptyLeafBlock(controlBlockSize))
	qaLdExpectLookupKind(t, badRaw, built.dirName, fx.zeroLiveName, KindCorrupt)
	qaLdExpectReadDirKind(t, badRaw, built.dirName, KindCorrupt)
}

func TestQALargeDirCRC16ThresholdCanonicalDepth1(t *testing.T) {
	fx := qaLdPrepareThresholdEmptyLeaf(t, "threshold-empty-leaf-depth1", "legacy", false, 1)
	qaLdCheckThresholdEmptyLeaf(t, fx, 1)
}

func TestQALargeDirCRC16ThresholdCanonicalDepth2LargeDir(t *testing.T) {
	fx := qaLdPrepareThresholdEmptyLeaf(t, "threshold-empty-leaf-depth2", "legacy", true, 2)
	qaLdCheckThresholdEmptyLeaf(t, fx, 2)
}
