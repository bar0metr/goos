package ext4

import (
	"bytes"
	"fmt"
	"sort"
	"sync"
	"testing"
)

// qaPlanNode is a node of a synthetic, structurally valid hash tree. A leaf
// node stands for one leaf block; an interior node stands for one dx_node.
// The root block is not represented: the plan's root children are the
// entries of the root block.
type qaPlanNode struct {
	leaf     bool
	children []*qaPlanNode
}

func qaLdLeaf() *qaPlanNode { return &qaPlanNode{leaf: true} }

func qaLdInner(children ...*qaPlanNode) *qaPlanNode {
	return &qaPlanNode{children: children}
}

// qaLdTreePlan describes a tree in hash order. leafSizes has one element per
// leaf, in in-order traversal of root; the value -1 means "fill this leaf so
// that another 8-byte name cannot fit", which is 255 entries with
// metadata_csum and 256 without.
type qaLdTreePlan struct {
	root      []*qaPlanNode
	leafSizes []int
	target    int
}

type qaLdResolved struct {
	leaf      int
	children  []*qaLdResolved
	block     uint64
	key       uint32
	firstLeaf int
	depth     int
}

type qaLdBuiltTree struct {
	key       string
	data      []byte
	dirName   string
	depth     int
	leafCount int
	nodeCount int
	rootCount int
	rootLimit int
	nodeLimit int
	leafLimit int
	largeDir  bool
	names     []string
	newName   string
	updatedAt int64
}

var (
	qaLdMu   sync.Mutex
	qaLdLast *qaLdBuiltTree
)

func qaLdHashVersion(fs *FS) uint8 {
	version := fs.sb.DefaultHash
	if version <= hashTEA && fs.sb.Flags&flagUnsignedHash != 0 {
		version += 3
	}
	return version
}

func qaLdFullLeaf(fs *FS) int {
	return fs.leafLimit() / direntSize(8)
}

func qaLdRootLimit(fs *FS) int {
	space := int(fs.blockSize) - dxRootEntries
	if fs.sb.HasMetadataCsum() {
		space -= dxTailSize
	}
	return space / 8
}

func qaLdNodeLimit(fs *FS) int {
	space := int(fs.blockSize) - dxNodeEntries
	if fs.sb.HasMetadataCsum() {
		space -= dxTailSize
	}
	return space / 8
}

func qaLdIsLeaf(root bool, plan *qaPlanNode) bool { return plan.leaf }

func qaLdResolvePlan(t testing.TB, fs *FS, plan qaLdTreePlan) ([]*qaLdResolved, int, int, int, uint64) {
	t.Helper()
	sizes := append([]int(nil), plan.leafSizes...)
	for i := range sizes {
		if sizes[i] == -1 {
			sizes[i] = qaLdFullLeaf(fs)
		}
		if sizes[i] < 1 {
			t.Fatalf("synthetic plan leaf %d has size %d", i, sizes[i])
		}
	}
	leafIndex := 0
	var resolve func(*qaPlanNode) *qaLdResolved
	resolve = func(node *qaPlanNode) *qaLdResolved {
		if node.leaf {
			if leafIndex >= len(sizes) {
				t.Fatalf("synthetic plan has more leaves than sizes")
			}
			leaf := leafIndex
			leafIndex++
			return &qaLdResolved{leaf: leaf, block: uint64(leaf + 1), firstLeaf: leaf}
		}
		if len(node.children) == 0 {
			t.Fatalf("synthetic plan has an empty interior node")
		}
		resolved := &qaLdResolved{leaf: -1, firstLeaf: -1, depth: 1}
		for _, child := range node.children {
			c := resolve(child)
			resolved.children = append(resolved.children, c)
			if c.depth+1 > resolved.depth {
				resolved.depth = c.depth + 1
			}
			if resolved.firstLeaf < 0 {
				resolved.firstLeaf = c.firstLeaf
			}
			if c.depth+1 != resolved.depth {
				t.Fatalf("synthetic plan has uneven depth below an interior node")
			}
		}
		return resolved
	}
	var rootChildren []*qaLdResolved
	depth := -1
	for _, child := range plan.root {
		c := resolve(child)
		if depth < 0 {
			depth = c.depth
		} else if c.depth != depth {
			t.Fatalf("synthetic plan has uneven root depths: %d vs %d", depth, c.depth)
		}
		rootChildren = append(rootChildren, c)
	}
	if leafIndex != len(sizes) {
		t.Fatalf("synthetic plan has %d leaves, sizes list %d", leafIndex, len(sizes))
	}
	rootLimit, nodeLimit := qaLdRootLimit(fs), qaLdNodeLimit(fs)
	if depth < 0 || depth > 2 {
		t.Fatalf("synthetic plan depth %d outside supported 0..2", depth)
	}
	if len(rootChildren) < 1 || len(rootChildren) > rootLimit {
		t.Fatalf("synthetic plan root count %d outside 1..%d", len(rootChildren), rootLimit)
	}
	nextBlock := uint64(len(sizes) + 1)
	nodeCount := 0
	var assign func(*qaLdResolved)
	assign = func(node *qaLdResolved) {
		if node.leaf >= 0 {
			return
		}
		for _, child := range node.children {
			assign(child)
		}
		if len(node.children) < 1 || len(node.children) > nodeLimit {
			t.Fatalf("synthetic plan node has %d children, limit %d", len(node.children), nodeLimit)
		}
		node.block = nextBlock
		nextBlock++
		nodeCount++
	}
	for _, child := range rootChildren {
		assign(child)
	}
	if plan.target < 0 || plan.target >= len(sizes) {
		t.Fatalf("synthetic plan target leaf %d outside 0..%d", plan.target, len(sizes)-1)
	}
	return rootChildren, depth, len(sizes), nodeCount, nextBlock
}

func qaLdSetSuperblockFields(data []byte, incompat uint32, hash *uint8, unsigned bool) {
	sb := data[superblockOffset : superblockOffset+superblockSize]
	if incompat != 0 {
		putLE32(sb[0x60:], le32(sb, 0x60)|incompat)
	}
	if hash != nil {
		sb[0xFC] = *hash
	}
	if unsigned {
		putLE32(sb[0x160:], le32(sb, 0x160)|flagUnsignedHash)
	}
	// GDT_CSUM-only volumes have no superblock checksum; leave the field
	// untouched there (the pinned legacy image keeps its original zero).
	if le32(sb, 0x64)&roCompatMetadataCsum != 0 {
		putLE32(sb[0x3FC:], crc32c(^uint32(0), sb[:0x3FC]))
	}
}

type qaLdBuildOptions struct {
	largeDir bool
	hash     *uint8
	unsigned bool
	names    []string
	newName  string
}

// qaLdBuilt builds and caches a synthetic image on a copy of fixture base.
// largeDir sets an already-existing incompatLargeDir bit before mounting, so
// the builder itself does not depend on the writer's split path.
func qaLdBuilt(t testing.TB, key, base string, largeDir bool, plan qaLdTreePlan) *qaLdBuiltTree {
	t.Helper()
	return qaLdBuiltWith(t, key, base, qaLdBuildOptions{largeDir: largeDir}, plan)
}

func qaLdBuiltWith(t testing.TB, key, base string, opts qaLdBuildOptions, plan qaLdTreePlan) *qaLdBuiltTree {
	t.Helper()
	qaLdMu.Lock()
	defer qaLdMu.Unlock()
	// Keep only one fully built image resident per process: the bases are
	// 64-128 MiB and several synthetic plans are built by the suite.
	if qaLdLast != nil && qaLdLast.key == key {
		return qaLdLast
	}
	image := append([]byte(nil), fixture(t, base).data...)
	incompat := uint32(0)
	if opts.largeDir {
		incompat |= incompatLargeDir
	}
	if incompat != 0 || opts.hash != nil || opts.unsigned {
		qaLdSetSuperblockFields(image, incompat, opts.hash, opts.unsigned)
	}
	device := &scratchDevice{data: image}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("synthetic %s: mount base: %v", key, err)
	}
	// The canonical/legacy fixtures carry a 5 GiB sparse file that makes
	// every exported manifest and debugfs rdump hash gigabytes of zeros.
	// Synthetic deep trees do not need it; remove it on the disposable
	// copy before building or exporting anything.
	if top, rootErr := fs.Root(); rootErr == nil {
		if _, _, lookupErr := fs.Lookup(top, []byte("sparse")); lookupErr == nil {
			if err := fs.Unlink(top, []byte("sparse")); err != nil {
				t.Fatalf("synthetic %s: unlink sparse fixture file: %v", key, err)
			}
		} else if KindOf(lookupErr) != KindNotFound {
			t.Fatalf("synthetic %s: probe sparse fixture file: %v", key, lookupErr)
		}
	}
	const dirName = "qatree"
	createdDir := ok(fs.Mkdir(root(t, fs), []byte(dirName), 0o755, 0, 0))

	sizes := append([]int(nil), plan.leafSizes...)
	for i := range sizes {
		if sizes[i] == -1 {
			sizes[i] = qaLdFullLeaf(fs)
		}
	}
	total := 0
	for _, size := range sizes {
		total += size
	}
	if opts.names != nil && len(opts.names) != total {
		t.Fatalf("synthetic %s: %d custom names for %d entries", key, len(opts.names), total)
	}
	version := qaLdHashVersion(fs)
	rawVersion := fs.sb.DefaultHash
	names := make([]string, total)
	entries := make([]dxEntry, 0, total)
	for i := 0; i < total; i++ {
		name := fmt.Sprintf("n%07d", i)
		if opts.names != nil {
			name = opts.names[i]
		}
		names[i] = name
		created, err := fs.Create(createdDir, []byte(name), ModeRegular|0o644, 0, 0)
		if err != nil {
			t.Fatalf("synthetic %s: create %s: %v", key, name, err)
		}
		hash, supported := dirHash([]byte(name), version, &fs.sb.HashSeed)
		if !supported {
			t.Fatalf("synthetic %s: hash version %d unsupported", key, version)
		}
		entries = append(entries, dxEntry{inode: created.Number, fileType: FileTypeRegular, hash: hash, name: []byte(name)})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].hash != entries[j].hash {
			return entries[i].hash < entries[j].hash
		}
		return bytes.Compare(entries[i].name, entries[j].name) < 0
	})
	dirBefore := ok(fs.Inode(createdDir.Number))
	oldBlocks := dirBefore.Size / uint64(fs.blockSize)
	rootChildren, depth, leafCount, nodeCount, nextBlock := qaLdResolvePlan(t, fs, qaLdTreePlan{root: plan.root, leafSizes: sizes, target: plan.target})
	if uint64(leafCount) < oldBlocks-1 {
		t.Fatalf("synthetic %s: plan has %d leaves but base directory already has %d leaf blocks", key, leafCount, oldBlocks-1)
	}
	if nextBlock > fs.sb.BlocksCount {
		t.Fatalf("synthetic %s: plan needs %d blocks beyond volume %d", key, nextBlock, fs.sb.BlocksCount)
	}
	// Split the sorted entries across leaves in traversal order.
	leafEntries := make([][]dxEntry, leafCount)
	leafFirst := make([]uint32, leafCount)
	leafLast := make([]uint32, leafCount)
	at := 0
	for i, size := range sizes {
		leafEntries[i] = entries[at : at+size]
		leafFirst[i] = leafEntries[i][0].hash
		leafLast[i] = leafEntries[i][len(leafEntries[i])-1].hash
		at += size
	}
	leafKeys := make([]uint32, leafCount)
	for i := 0; i < leafCount; i++ {
		if i == 0 {
			leafKeys[i] = 0
			continue
		}
		leafKeys[i] = leafFirst[i]
		if leafFirst[i] == leafLast[i-1] {
			leafKeys[i] |= 1
		}
	}
	var setKeys func(*qaLdResolved)
	setKeys = func(node *qaLdResolved) {
		if node.leaf >= 0 {
			node.key = leafKeys[node.leaf]
			return
		}
		for _, child := range node.children {
			setKeys(child)
		}
		node.key = node.children[0].key
	}
	for _, child := range rootChildren {
		setKeys(child)
	}

	// Rewrite the existing leaf blocks and append the missing ones.
	for i := 0; i < leafCount; i++ {
		logical := uint64(i + 1)
		leaf := i
		err := fs.mutate(func() error {
			if _, err := fs.reserve(80, 0); err != nil {
				return err
			}
			dir, err := fs.liveInode(createdDir.Number)
			if err != nil {
				return err
			}
			var data []byte
			if logical <= oldBlocks-1 {
				data, err = fs.stageDirBlock(dir, logical)
			} else {
				var got uint64
				got, data, err = fs.growDir(dir)
				if err == nil && got != logical {
					return fail(KindInternal, fmt.Sprintf("synthetic leaf block %d, got %d", logical, got))
				}
			}
			if err != nil {
				return err
			}
			fs.packLeaf(data, leafEntries[leaf])
			fs.sealLeaf(dir, data)
			return nil
		})
		if err != nil {
			t.Fatalf("synthetic %s: write leaf %d: %v", key, i, err)
		}
	}
	// Append interior nodes in post-order, the order in which blocks were
	// assigned.
	blockSize := int(fs.blockSize)
	nodeLimit := qaLdNodeLimit(fs)
	rootLimit := qaLdRootLimit(fs)
	var nodes []*qaLdResolved
	var collect func(*qaLdResolved)
	collect = func(node *qaLdResolved) {
		if node.leaf >= 0 {
			return
		}
		for _, child := range node.children {
			collect(child)
		}
		nodes = append(nodes, node)
	}
	for _, child := range rootChildren {
		collect(child)
	}
	for _, node := range nodes {
		node := node
		err := fs.mutate(func() error {
			if _, err := fs.reserve(80, 0); err != nil {
				return err
			}
			dir, err := fs.liveInode(createdDir.Number)
			if err != nil {
				return err
			}
			got, data, err := fs.growDir(dir)
			if err != nil {
				return err
			}
			if got != node.block {
				return fail(KindInternal, fmt.Sprintf("synthetic node block %d, got %d", node.block, got))
			}
			putDirent(data, 0, 0, blockSize, nil, 0)
			putLE16(data[dxNodeEntries:], uint16(nodeLimit))
			putLE16(data[dxNodeEntries+2:], uint16(len(node.children)))
			putLE32(data[dxNodeEntries+4:], uint32(node.children[0].block))
			for j := 1; j < len(node.children); j++ {
				putLE32(data[dxNodeEntries+8*j:], node.children[j].key)
				putLE32(data[dxNodeEntries+8*j+4:], uint32(node.children[j].block))
			}
			fs.sealDx(dir, data, dxNodeEntries)
			return nil
		})
		if err != nil {
			t.Fatalf("synthetic %s: write node %d: %v", key, node.block, err)
		}
	}

	// Rewrite block 0 as the root.
	err = fs.mutate(func() error {
		if _, err := fs.reserve(80, 0); err != nil {
			return err
		}
		dir, err := fs.liveInode(createdDir.Number)
		if err != nil {
			return err
		}
		old, err := fs.dirBlock(dir, 0)
		if err != nil {
			return err
		}
		self, parent := le32(old, 0), le32(old, 12)
		data, err := fs.stageDirBlock(dir, 0)
		if err != nil {
			return err
		}
		for i := range data {
			data[i] = 0
		}
		putDirent(data, 0, self, 12, []byte("."), FileTypeDir)
		putDirent(data, 12, parent, blockSize-12, []byte(".."), FileTypeDir)
		putLE32(data[dxRootInfo:], 0)
		data[dxRootInfo+4] = rawVersion
		data[dxRootInfo+5] = 8
		data[dxRootInfo+6] = byte(depth)
		data[dxRootInfo+7] = 0
		putLE16(data[dxRootEntries:], uint16(rootLimit))
		putLE16(data[dxRootEntries+2:], uint16(len(rootChildren)))
		putLE32(data[dxRootEntries+4:], uint32(rootChildren[0].block))
		for j := 1; j < len(rootChildren); j++ {
			putLE32(data[dxRootEntries+8*j:], rootChildren[j].key)
			putLE32(data[dxRootEntries+8*j+4:], uint32(rootChildren[j].block))
		}
		fs.sealDx(dir, data, dxRootEntries)
		dir.Flags |= inodeFlagIndex
		dir.dirty = true
		return nil
	})
	if err != nil {
		t.Fatalf("synthetic %s: write root: %v", key, err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatalf("synthetic %s: unmount: %v", key, err)
	}

	// Find a new 8-byte name whose hash falls in the target leaf's range
	// and does not collide with any existing hash.
	lower := uint64(leafKeys[plan.target])
	upper := uint64(1) << 32
	if plan.target+1 < leafCount {
		upper = uint64(leafKeys[plan.target+1])
	}
	if leafKeys[plan.target]&1 != 0 {
		t.Fatalf("synthetic %s: target leaf %d is a continuation leaf", key, plan.target)
	}
	used := map[uint32]bool{}
	for _, entry := range entries {
		used[entry.hash] = true
	}
	newName := opts.newName
	if newName != "" {
		if _, supported := dirHash([]byte(newName), version, &fs.sb.HashSeed); !supported {
			t.Fatalf("synthetic %s: hash version %d unsupported", key, version)
		}
	} else {
		for i := 1000000; i < 9999999; i++ {
			candidate := fmt.Sprintf("n%07d", i)
			hash, supported := dirHash([]byte(candidate), version, &fs.sb.HashSeed)
			if !supported {
				t.Fatalf("synthetic %s: hash version %d unsupported", key, version)
			}
			if uint64(hash) < lower || uint64(hash) >= upper || used[hash] {
				continue
			}
			newName = candidate
			break
		}
	}
	if newName == "" {
		t.Fatalf("synthetic %s: no candidate name in hash range [%#x,%#x)", key, lower, upper)
	}
	built := &qaLdBuiltTree{
		key:       key,
		data:      append([]byte(nil), device.data...),
		dirName:   dirName,
		depth:     depth,
		leafCount: leafCount,
		nodeCount: nodeCount,
		rootCount: len(rootChildren),
		rootLimit: rootLimit,
		nodeLimit: nodeLimit,
		leafLimit: fs.leafLimit(),
		largeDir:  opts.largeDir,
		names:     names,
		newName:   newName,
	}
	qaLdLast = built
	return built
}

func (built *qaLdBuiltTree) device() *scratchDevice {
	return &scratchDevice{data: append([]byte(nil), built.data...)}
}

func (built *qaLdBuiltTree) readDevice() *memDevice {
	return &memDevice{data: append([]byte(nil), built.data...), failAt: -1}
}

func (built *qaLdBuiltTree) mount(t testing.TB) *FS {
	t.Helper()
	fs, _ := built.open(t)
	return fs
}

// open mounts a fresh copy of the synthetic image and returns both the
// mounted FS and the exact device it writes, so callers can sync/check the
// same bytes a later remount sees.
func (built *qaLdBuiltTree) open(t testing.TB) (*FS, *scratchDevice) {
	t.Helper()
	device := built.device()
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("%s: writable mount: %v", built.key, err)
	}
	return fs, device
}

func (built *qaLdBuiltTree) dir(t testing.TB, fs *FS) *Inode {
	t.Helper()
	return resolve(t, fs, "/"+built.dirName)
}

// qaLdRootInfo reads the root information of an indexed directory through
// production reads; it is only an observation helper for tests.
func qaLdRootInfo(t testing.TB, fs *FS, dir *Inode) (version uint8, levels, count, limit int) {
	t.Helper()
	root, err := fs.dirBlock(dir, 0)
	if err != nil || root == nil {
		t.Fatalf("read root block: %v", err)
	}
	version, levels, err = fs.dxRoot(dir, root)
	if err != nil {
		t.Fatalf("dxRoot: %v", err)
	}
	count = int(le16(root, dxRootEntries+2))
	limit = int(le16(root, dxRootEntries))
	return
}

type qaLdIndexNode struct {
	block  uint64
	level  int
	count  int
	limit  int
	hashes []uint32
	blocks []uint64
}

// qaLdWalkIndex returns the root and every interior node below it in
// pre-order. Leaves are not returned.
func qaLdWalkIndex(t testing.TB, fs *FS, dir *Inode) []qaLdIndexNode {
	t.Helper()
	blocks := dir.Size / uint64(fs.blockSize)
	root, err := fs.dirBlock(dir, 0)
	if err != nil || root == nil {
		t.Fatalf("walk root: %v", err)
	}
	_, levels, err := fs.dxRoot(dir, root)
	if err != nil {
		t.Fatalf("walk dxRoot: %v", err)
	}
	var result []qaLdIndexNode
	var walk func(logical uint64, level int)
	walk = func(logical uint64, level int) {
		data, err := fs.dirBlock(dir, logical)
		if err != nil || data == nil {
			t.Fatalf("walk block %d: %v", logical, err)
		}
		offset := dxNodeEntries
		if level == 0 {
			offset = dxRootEntries
		}
		node := qaLdIndexNode{block: logical, level: level, count: int(le16(data, offset+2)), limit: int(le16(data, offset))}
		for i := 0; i < node.count; i++ {
			hash := uint32(0)
			if i > 0 {
				hash = le32(data, offset+8*i)
			}
			child := uint64(le32(data, offset+8*i+4))
			if child == 0 || child >= blocks {
				t.Fatalf("walk block %d entry %d: child %d outside %d", logical, i, child, blocks)
			}
			node.hashes = append(node.hashes, hash)
			node.blocks = append(node.blocks, child)
		}
		result = append(result, node)
		if level < levels {
			for _, child := range node.blocks {
				walk(child, level+1)
			}
		}
	}
	walk(0, 0)
	return result
}

func qaLdLookupAll(t testing.TB, fs *FS, dir *Inode, names []string, wantInode map[string]uint32) {
	t.Helper()
	for _, name := range names {
		number, _, err := fs.Lookup(dir, []byte(name))
		if err != nil {
			t.Fatalf("lookup %s: %v", name, err)
		}
		if wantInode != nil && number != wantInode[name] {
			t.Fatalf("lookup %s: inode %d, want %d", name, number, wantInode[name])
		}
	}
}

func qaLdReadNames(t testing.TB, fs *FS, dir *Inode) map[string]uint32 {
	t.Helper()
	names := map[string]uint32{}
	_, err := fs.ReadDir(dir, 0, func(entry *DirEntry) bool {
		name := string(entry.Name())
		if _, exists := names[name]; exists {
			t.Fatalf("ReadDir repeated %q", name)
		}
		names[name] = entry.Inode
		return true
	})
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	return names
}
