package ext4

// Directory mutation. A linear directory that fills its one block becomes
// hash-indexed, as Linux makes it (ADR 0229); one that is already longer
// grows by whole blocks and stays linear. In a hash-indexed directory a
// name goes to the leaf its hash selects; a full leaf is split by hash into
// a new block whose index entry joins the parent node. A full path splits an
// index node and inserts its separator above, growing the root when every
// index block on the path is full. Ordinary volumes hold the root plus one
// node level; large_dir adds a second node level.

// entryLoc is where a name lives in its directory.
type entryLoc struct {
	logical  uint64
	offset   int
	prev     int
	inode    uint32
	fileType uint8
}

func direntSize(nameLen int) int { return (8 + nameLen + 3) &^ 3 }

// maxDirBlocks is the largest directory block count: strictly below 2 GiB
// without large_dir and strictly below 4 GiB with it. The large_dir cap is
// stricter than the format's 64-bit size on purpose: it keeps directory
// block offsets inside uint32 cursors and i_size_high zero.
func (fs *FS) maxDirBlocks() uint64 {
	limit := uint64(1) << 31
	if fs.sb.Features.Incompat&incompatLargeDir != 0 {
		limit = uint64(1) << 32
	}
	return limit/uint64(fs.blockSize) - 1
}

// leafLimit is where the records of a leaf block end.
func (fs *FS) leafLimit() int {
	if fs.sb.HasMetadataCsum() {
		return int(fs.blockSize) - dirTailSize
	}
	return int(fs.blockSize)
}

// sealLeaf recomputes a leaf block's checksum tail.
func (fs *FS) sealLeaf(dir *Inode, data []byte) {
	if fs.sb.HasMetadataCsum() {
		tail := len(data) - dirTailSize
		putLE32(data[tail+8:], crc32c(dir.csumSeed, data[:tail]))
	}
}

// sealDx recomputes the checksum of a hash-tree node whose entries start at
// offset.
func (fs *FS) sealDx(dir *Inode, data []byte, offset int) {
	if !fs.sb.HasMetadataCsum() {
		return
	}
	limit, count := int(le16(data, offset)), int(le16(data, offset+2))
	tail := offset + 8*limit
	crc := crc32c(dir.csumSeed, data[:offset+8*count])
	crc = crc32c(crc, data[tail:tail+4])
	crc = crc32cZeros(crc, 4)
	putLE32(data[tail+4:], crc)
}

// dxOffset is where the entry array of a hash-tree block at level starts:
// the root follows its dot entries and root info, a node its fake dirent.
func dxOffset(level int) int {
	if level == 0 {
		return dxRootEntries
	}
	return dxNodeEntries
}

// dxLimit is the entry capacity of a root or node block: the entry array
// ends before the checksum tail when metadata_csum is enabled.
func (fs *FS) dxLimit(level int) int {
	space := int(fs.blockSize) - dxOffset(level)
	if fs.sb.HasMetadataCsum() {
		space -= dxTailSize
	}
	return space / 8
}

// initDxNode prepares an appended index node: a zeroed block whose fake
// dirent has inode 0 and spans the block, with name length and type zero.
func (fs *FS) initDxNode(data []byte) {
	for index := range data {
		data[index] = 0
	}
	putLE16(data[4:], uint16(fs.blockSize))
}

// insertDxEntry inserts (hash, block) at index at of a root or node whose
// count is below its limit. Index 0 is the count/limit header and is never
// inserted at.
func (fs *FS) insertDxEntry(data []byte, offset int, at int, hash uint32, block uint32) error {
	count := int(le16(data, offset+2))
	limit := int(le16(data, offset))
	if at <= 0 || at > count || count >= limit {
		return corrupt("hash tree node has no room for an entry")
	}
	base := offset + 8*at
	copy(data[base+8:offset+8*(count+1)], data[base:offset+8*count])
	putLE32(data[base:], hash)
	putLE32(data[base+4:], block)
	putLE16(data[offset+2:], uint16(count+1))
	return nil
}

// initLeaf formats an empty leaf: one unused record and the checksum tail.
func (fs *FS) initLeaf(data []byte) {
	for index := range data {
		data[index] = 0
	}
	limit := fs.leafLimit()
	putLE16(data[4:], uint16(limit))
	if fs.sb.HasMetadataCsum() {
		tail := len(data) - dirTailSize
		putLE16(data[tail+4:], dirTailSize)
		data[tail+7] = dirTailFileType
	}
}

func putDirent(data []byte, offset int, inode uint32, length int, name []byte, fileType uint8) {
	putLE32(data[offset:], inode)
	putLE16(data[offset+4:], uint16(length))
	data[offset+6] = byte(len(name))
	data[offset+7] = fileType
	copy(data[offset+8:], name)
	for index := offset + 8 + len(name); index < offset+direntSize(len(name)); index++ {
		data[index] = 0
	}
}

// leafSlot finds room for a record of need bytes in a leaf: an unused
// record that is large enough, or the slack after a live one. It returns
// the record's offset and how many of its bytes stay with it.
func (fs *FS) leafSlot(dir *Inode, data []byte, need int) (int, int, bool, error) {
	end, err := fs.leafEnd(dir, data)
	if err != nil {
		return 0, 0, false, err
	}
	reader := direntReader{data: data, end: end, fs: fs}
	for {
		raw, ok, err := reader.next()
		if err != nil || !ok {
			return 0, 0, false, err
		}
		used := 0
		if raw.inode != 0 {
			used = direntSize(raw.nameLen)
		}
		if raw.recLen-used >= need {
			return raw.offset, used, true, nil
		}
	}
}

// placeDirent writes a record into the slot leafSlot found.
func placeDirent(data []byte, offset int, used int, inode uint32, name []byte, fileType uint8) {
	length := recLen(data, offset)
	if used == 0 {
		putDirent(data, offset, inode, length, name, fileType)
		return
	}
	putLE16(data[offset+4:], uint16(used))
	putDirent(data, offset+used, inode, length-used, name, fileType)
}

// dirPhysical maps a directory block to its disk block.
func (fs *FS) dirPhysical(dir *Inode, logical uint64) (uint64, error) {
	mapping, err := fs.mapBlock(dir, logical)
	if err != nil {
		return 0, err
	}
	if mapping.Hole || mapping.Unwritten {
		return 0, corrupt("directory block not allocated")
	}
	return mapping.Physical, nil
}

// stageDirBlock returns a writable copy of a directory block.
func (fs *FS) stageDirBlock(dir *Inode, logical uint64) ([]byte, error) {
	physical, err := fs.dirPhysical(dir, logical)
	if err != nil {
		return nil, err
	}
	return fs.stage(physical)
}

// growDir appends a block to dir and returns its logical number and a
// zeroed writable copy.
func (fs *FS) growDir(dir *Inode) (uint64, []byte, error) {
	logical := dir.Size / uint64(fs.blockSize)
	if logical+1 > fs.maxDirBlocks() {
		return 0, nil, fail(KindNoSpace, "directory at its maximum size")
	}
	goal := fs.inodeGoal(dir)
	if logical > 0 {
		if previous, err := fs.mapBlock(dir, logical-1); err == nil && !previous.Hole {
			goal = previous.Physical + 1
		}
	}
	block, _, err := fs.allocBlocks(goal, 1)
	if err != nil {
		return 0, nil, err
	}
	if err := fs.insertExtent(dir, extent{logical: uint32(logical), length: 1, physical: block}); err != nil {
		return 0, nil, err
	}
	data, err := fs.stageZero(block, true)
	if err != nil {
		return 0, nil, err
	}
	dir.Size += uint64(fs.blockSize)
	dir.Blocks512 += uint64(fs.blockSize / 512)
	dir.dirty = true
	return logical, data, nil
}

// addEntry links name to inode in dir. The caller has checked that the
// name is absent.
func (fs *FS) addEntry(dir *Inode, name []byte, inode uint32, fileType uint8) error {
	if fs.isIndexed(dir) {
		return fs.addIndexed(dir, name, inode, fileType)
	}
	blocks, err := fs.dirBlocks(dir)
	if err != nil {
		return err
	}
	need := direntSize(len(name))
	for index := uint64(0); index < blocks; index++ {
		data, err := fs.dirBlock(dir, index)
		if err != nil {
			return err
		}
		if data == nil {
			continue
		}
		offset, used, ok, err := fs.leafSlot(dir, data, need)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if data, err = fs.stageDirBlock(dir, index); err != nil {
			return err
		}
		placeDirent(data, offset, used, inode, name, fileType)
		fs.sealLeaf(dir, data)
		return nil
	}
	if blocks == 1 {
		indexed, err := fs.indexDir(dir)
		if err != nil {
			return err
		}
		if indexed {
			if err := fs.reserveDirStep(); err != nil {
				return err
			}
			return fs.addIndexed(dir, name, inode, fileType)
		}
	}
	_, data, err := fs.growDir(dir)
	if err != nil {
		return err
	}
	fs.initLeaf(data)
	placeDirent(data, 0, 0, inode, name, fileType)
	fs.sealLeaf(dir, data)
	return nil
}

// reserveDirStep starts a step for one more directory insert inside an
// operation that reserved for one. It may commit only the pending batch:
// splitting the running operation would expose a partial structural edit,
// so a step that still lacks room fails without folding. Every pass of one
// insert stays in one step and transaction.
func (fs *FS) reserveDirStep() error {
	return fs.reservePendingOnly(creditsDirInsert, 0)
}

// indexDir turns a linear directory whose one block is full into a hash
// tree: the names other than "." and ".." move to a new leaf, and block 0
// becomes the root, with the two dot entries and one index entry pointing
// at that leaf. The insert that follows splits the leaf. A volume without
// dir_index, or with a default hash this reader cannot compute, keeps the
// directory linear.
func (fs *FS) indexDir(dir *Inode) (bool, error) {
	if fs.sb.Features.Compat&compatDirIndex == 0 || dir.Flags&inodeFlagIndex != 0 || dir.Size != uint64(fs.blockSize) {
		return false, nil
	}
	version := fs.sb.DefaultHash
	hashed := version
	if hashed <= hashTEA && fs.sb.Flags&flagUnsignedHash != 0 {
		hashed += 3
	}
	if _, supported := dirHash([]byte("."), hashed, &fs.sb.HashSeed); !supported {
		return false, nil
	}
	if err := fs.reserveDirStep(); err != nil {
		return false, err
	}
	block, err := fs.dirBlock(dir, 0)
	if err != nil {
		return false, err
	}
	if block == nil {
		return false, corrupt("hole in a directory")
	}
	if le16(block, 4) != 12 || block[6] != 1 || block[8] != '.' || block[12+6] != 2 || block[20] != '.' || block[21] != '.' {
		return false, corrupt("directory block does not start with . and ..")
	}
	self, parent := le32(block, 0), le32(block, 12)
	entries, err := fs.leafEntries(dir, block, hashed)
	if err != nil {
		return false, err
	}
	names := entries[:0]
	for _, entry := range entries {
		if string(entry.name) != "." && string(entry.name) != ".." {
			names = append(names, entry)
		}
	}
	_, leaf, err := fs.growDir(dir)
	if err != nil {
		return false, err
	}
	fs.packLeaf(leaf, names)
	fs.sealLeaf(dir, leaf)
	root, err := fs.stageDirBlock(dir, 0)
	if err != nil {
		return false, err
	}
	for index := range root {
		root[index] = 0
	}
	size := int(fs.blockSize)
	putDirent(root, 0, self, 12, []byte("."), FileTypeDir)
	putDirent(root, 12, parent, size-12, []byte(".."), FileTypeDir)
	root[dxRootInfo+4] = version
	root[dxRootInfo+5] = 8
	putLE16(root[dxRootEntries:], uint16(fs.dxLimit(0)))
	putLE16(root[dxRootEntries+2:], 1)
	putLE32(root[dxRootEntries+4:], 1)
	fs.sealDx(dir, root, dxRootEntries)
	dir.Flags |= inodeFlagIndex
	dir.dirty = true
	return true, nil
}

// dxDescent is the walk from the hash-tree root to a leaf.
type dxDescent struct {
	frames  [3]dxFrame
	levels  int
	leaf    uint64
	hash    uint32
	version uint8
}

func (fs *FS) dxDescend(dir *Inode, name []byte) (dxDescent, error) {
	var descent dxDescent
	blocks, err := fs.dirBlocks(dir)
	if err != nil {
		return descent, err
	}
	root, err := fs.dirBlock(dir, 0)
	if err != nil {
		return descent, err
	}
	if root == nil {
		return descent, corrupt("hole in an indexed directory")
	}
	version, levels, err := fs.dxRoot(dir, root)
	if err != nil {
		return descent, err
	}
	hash, ok := dirHash(name, version, &fs.sb.HashSeed)
	if !ok {
		return descent, fail(KindUnsupported, "directory hash version")
	}
	descent.levels, descent.hash, descent.version = levels, hash, version
	block, offset := uint64(0), dxRootEntries
	for level := 0; level <= levels; level++ {
		data, err := fs.dirBlock(dir, block)
		if err != nil {
			return descent, err
		}
		if data == nil {
			return descent, corrupt("hole in an indexed directory")
		}
		if level > 0 && !isIndexNode(data) {
			return descent, corrupt("hash tree node is not an index block")
		}
		node, err := fs.parseDxEntries(dir, data, offset)
		if err != nil {
			return descent, err
		}
		at := 0
		for index := 1; index < node.count && node.hash(index) <= hash; index++ {
			at = index
		}
		descent.frames[level] = dxFrame{block: block, at: at, count: node.count}
		next := uint64(node.block(at))
		if next == 0 || next >= blocks {
			return descent, corrupt("hash tree points outside the directory")
		}
		if dxAncestor(descent.frames[:level+1], next) {
			return descent, corrupt("hash tree references an ancestor block")
		}
		block, offset = next, dxNodeEntries
	}
	leaf, err := fs.dirBlock(dir, block)
	if err != nil {
		return descent, err
	}
	if leaf == nil {
		return descent, corrupt("hole in an indexed directory")
	}
	if isIndexNode(leaf) && !fs.isCanonicalEmptyLeaf(leaf) {
		return descent, corrupt("hash tree leaf is an index block")
	}
	descent.leaf = block
	return descent, nil
}

// dxEntry is a live record collected while splitting a leaf.
type dxEntry struct {
	inode    uint32
	fileType uint8
	hash     uint32
	name     []byte
	recLen   int
}

// addIndexed inserts into the leaf the name's hash selects. A full leaf is
// split by hash; when its parent is full the lowest ancestor with room is
// split, or the root grows while the depth limit allows. Each structural
// change restarts the descent through the staged overlay.
func (fs *FS) addIndexed(dir *Inode, name []byte, inode uint32, fileType uint8) error {
	maxLevels := fs.maxIndexLevels()
	for attempt := 0; attempt <= maxLevels; attempt++ {
		descent, err := fs.dxDescend(dir, name)
		if err != nil {
			return err
		}
		data, err := fs.dirBlock(dir, descent.leaf)
		if err != nil {
			return err
		}
		if data == nil {
			return corrupt("hole in an indexed directory")
		}
		need := direntSize(len(name))
		offset, used, ok, err := fs.leafSlot(dir, data, need)
		if err != nil {
			return err
		}
		if ok {
			if data, err = fs.stageDirBlock(dir, descent.leaf); err != nil {
				return err
			}
			placeDirent(data, offset, used, inode, name, fileType)
			fs.sealLeaf(dir, data)
			return nil
		}
		// The leaf's records are copied out before the parent is read: a
		// cache read may reuse the leaf's buffer.
		entries, err := fs.leafEntries(dir, data, descent.version)
		if err != nil {
			return err
		}
		parent := descent.frames[descent.levels]
		parentOffset := dxOffset(descent.levels)
		parentData, err := fs.dirBlock(dir, parent.block)
		if err != nil {
			return err
		}
		if parentData == nil {
			return corrupt("hole in an indexed directory")
		}
		if parent.count < int(le16(parentData, parentOffset)) {
			return fs.splitLeaf(dir, descent, entries, name, inode, fileType)
		}
		// The leaf's parent is full. Walk up while the ancestors are full
		// too; the first ancestor with room receives the separator.
		k := descent.levels
		for k > 0 && descent.frames[k-1].count == fs.dxLimit(k-1) {
			k--
		}
		if k > 0 {
			if err := fs.splitDxNode(dir, descent, k); err != nil {
				return err
			}
			continue
		}
		if descent.levels+1 == maxLevels {
			return fail(KindNoSpace, "directory index tree is at its maximum depth")
		}
		if err := fs.growDxRoot(dir, descent); err != nil {
			return err
		}
	}
	return fail(KindInternal, "directory insert did not converge")
}

// splitLeaf splits a full leaf using Linux's size-aware rule, inserts the
// new name into the half its raw hash selects, and adds the separator to
// the parent.
func (fs *FS) splitLeaf(dir *Inode, descent dxDescent, entries []dxEntry, name []byte, inode uint32, fileType uint8) error {
	split, ok := fs.leafSplit(entries)
	if !ok {
		return fail(KindNoSpace, "directory leaf cannot be split")
	}
	hash2 := entries[split].hash
	continued := entries[split].hash == entries[split-1].hash
	need := direntSize(len(name))
	newLogical, newData, err := fs.growDir(dir)
	if err != nil {
		return err
	}
	oldData, err := fs.stageDirBlock(dir, descent.leaf)
	if err != nil {
		return err
	}
	fs.packLeaf(oldData, entries[:split])
	fs.packLeaf(newData, entries[split:])
	fs.sealLeaf(dir, oldData)
	fs.sealLeaf(dir, newData)
	// Linux puts a name equal to hash2 in the new block; the separator is
	// odd when the same hash continues across the split.
	target := oldData
	if descent.hash >= hash2 {
		target = newData
	}
	offset, used, ok, err := fs.leafSlot(dir, target, need)
	if err != nil {
		return err
	}
	if !ok {
		return fail(KindNoSpace, "directory leaf full after a split")
	}
	placeDirent(target, offset, used, inode, name, fileType)
	fs.sealLeaf(dir, target)
	parent := descent.frames[descent.levels]
	parentOffset := dxOffset(descent.levels)
	parentData, err := fs.stageDirBlock(dir, parent.block)
	if err != nil {
		return err
	}
	separator := hash2
	if continued {
		separator++
	}
	if err := fs.insertDxEntry(parentData, parentOffset, parent.at+1, separator, uint32(newLogical)); err != nil {
		return err
	}
	fs.sealDx(dir, parentData, parentOffset)
	return nil
}

// leafPackedSize is the bytes records occupy when repacked tightly.
func leafPackedSize(entries []dxEntry) int {
	size := 0
	for index := range entries {
		size += direntSize(len(entries[index].name))
	}
	return size
}

// leafSplit applies Linux's size-aware split rule to hash-sorted entries:
// move the shortest suffix whose on-disk records fit the half-block budget,
// or split by count when the active area fits within half the block. The
// chosen split must leave two nonempty halves that fit the leaf.
func (fs *FS) leafSplit(entries []dxEntry) (int, bool) {
	count := len(entries)
	if count < 2 {
		return 0, false
	}
	half := int(fs.blockSize) / 2
	size, move := 0, 0
	index := count - 1
	for ; index >= 0; index-- {
		if size+entries[index].recLen/2 > half {
			break
		}
		size += entries[index].recLen
		move++
	}
	split := count / 2
	if index > 0 {
		split = count - move
	}
	limit := fs.leafLimit()
	if split <= 0 || split >= count ||
		leafPackedSize(entries[:split]) > limit || leafPackedSize(entries[split:]) > limit {
		split = count / 2
		if split <= 0 || split >= count ||
			leafPackedSize(entries[:split]) > limit || leafPackedSize(entries[split:]) > limit {
			return 0, false
		}
	}
	return split, true
}

// splitDxNode splits the full index node frames[k] in half, appends the
// upper half as a new node, and inserts their separator into the parent.
// The parent is known to have room; the caller restarts the descent.
func (fs *FS) splitDxNode(dir *Inode, descent dxDescent, k int) error {
	frame := descent.frames[k]
	nodeData, err := fs.dirBlock(dir, frame.block)
	if err != nil {
		return err
	}
	if nodeData == nil || !isIndexNode(nodeData) {
		return corrupt("hash tree node is not an index block")
	}
	icount := int(le16(nodeData, dxNodeEntries+2))
	if icount != frame.count || icount < 2 {
		return corrupt("hash tree node count changed under the descent")
	}
	leftCount := icount / 2
	rightCount := icount - leftCount
	separatorHash := le32(nodeData, dxNodeEntries+8*leftCount)
	newLogical, node, err := fs.growDir(dir)
	if err != nil {
		return err
	}
	left, err := fs.stageDirBlock(dir, frame.block)
	if err != nil {
		return err
	}
	fs.initDxNode(node)
	copy(node[dxNodeEntries:dxNodeEntries+8*rightCount],
		left[dxNodeEntries+8*leftCount:dxNodeEntries+8*icount])
	putLE16(node[dxNodeEntries:], uint16(fs.dxLimit(1)))
	putLE16(node[dxNodeEntries+2:], uint16(rightCount))
	putLE16(left[dxNodeEntries+2:], uint16(leftCount))
	fs.sealDx(dir, left, dxNodeEntries)
	fs.sealDx(dir, node, dxNodeEntries)
	parent := descent.frames[k-1]
	parentOffset := dxOffset(k - 1)
	parentData, err := fs.stageDirBlock(dir, parent.block)
	if err != nil {
		return err
	}
	if err := fs.insertDxEntry(parentData, parentOffset, parent.at+1, separatorHash, uint32(newLogical)); err != nil {
		return err
	}
	fs.sealDx(dir, parentData, parentOffset)
	return nil
}

// growDxRoot adds a level above a tree whose whole root-to-leaf index path
// is full: the root becomes a one-entry root pointing at a new node that
// holds the old root's entries.
func (fs *FS) growDxRoot(dir *Inode, descent dxDescent) error {
	root, err := fs.stageDirBlock(dir, 0)
	if err != nil {
		return err
	}
	count := descent.frames[0].count
	if count < 1 || int(le16(root, dxRootEntries+2)) != count {
		return corrupt("hash tree root changed under the descent")
	}
	newLogical, node, err := fs.growDir(dir)
	if err != nil {
		return err
	}
	fs.initDxNode(node)
	copy(node[dxNodeEntries:dxNodeEntries+8*count],
		root[dxRootEntries:dxRootEntries+8*count])
	putLE16(node[dxNodeEntries:], uint16(fs.dxLimit(1)))
	putLE16(node[dxNodeEntries+2:], uint16(count))
	putLE16(root[dxRootEntries:], uint16(fs.dxLimit(0)))
	putLE16(root[dxRootEntries+2:], 1)
	putLE32(root[dxRootEntries+4:], uint32(newLogical))
	root[dxRootInfo+6]++
	fs.sealDx(dir, root, dxRootEntries)
	fs.sealDx(dir, node, dxNodeEntries)
	return nil
}

// leafEntries returns the live records of a leaf sorted by hash.
func (fs *FS) leafEntries(dir *Inode, data []byte, version uint8) ([]dxEntry, error) {
	end, err := fs.leafEnd(dir, data)
	if err != nil {
		return nil, err
	}
	reader := direntReader{data: data, end: end, fs: fs}
	var entries []dxEntry
	for {
		raw, ok, err := reader.next()
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		if raw.inode == 0 {
			continue
		}
		hash, _ := dirHash(raw.name, version, &fs.sb.HashSeed)
		entries = append(entries, dxEntry{inode: raw.inode, fileType: raw.fileType, hash: hash, name: append([]byte(nil), raw.name...), recLen: raw.recLen})
	}
	for index := 1; index < len(entries); index++ {
		for at := index; at > 0 && entries[at-1].hash > entries[at].hash; at-- {
			entries[at-1], entries[at] = entries[at], entries[at-1]
		}
	}
	return entries, nil
}

// packLeaf rewrites a leaf with entries back to back; the last record
// spans the rest of the block.
func (fs *FS) packLeaf(data []byte, entries []dxEntry) {
	fs.initLeaf(data)
	limit := fs.leafLimit()
	offset := 0
	for index := range entries {
		entry := &entries[index]
		length := direntSize(len(entry.name))
		if index == len(entries)-1 {
			length = limit - offset
		}
		putDirent(data, offset, entry.inode, length, entry.name, entry.fileType)
		offset += length
	}
}

// findEntry locates name in dir.
func (fs *FS) findEntry(dir *Inode, name []byte) (entryLoc, error) {
	if !dir.IsDir() {
		return entryLoc{}, fail(KindNotDirectory, "")
	}
	if err := checkName(name); err != nil {
		return entryLoc{}, err
	}
	if isDotName(name) {
		return entryLoc{}, fail(KindInvalid, "dot names cannot be changed")
	}
	if fs.isIndexed(dir) {
		return fs.findIndexed(dir, name)
	}
	blocks, err := fs.dirBlocks(dir)
	if err != nil {
		return entryLoc{}, err
	}
	for index := uint64(0); index < blocks; index++ {
		data, err := fs.dirBlock(dir, index)
		if err != nil {
			return entryLoc{}, err
		}
		if data == nil || (isIndexNode(data) && !fs.sb.HasMetadataCsum()) {
			continue
		}
		loc, found, err := fs.scanLeaf(dir, data, name)
		if err != nil {
			return entryLoc{}, err
		}
		if found {
			loc.logical = index
			return loc, nil
		}
	}
	return entryLoc{}, fail(KindNotFound, "")
}

func (fs *FS) findIndexed(dir *Inode, name []byte) (entryLoc, error) {
	descent, err := fs.dxDescend(dir, name)
	if err != nil {
		return entryLoc{}, err
	}
	blocks, err := fs.dirBlocks(dir)
	if err != nil {
		return entryLoc{}, err
	}
	block := descent.leaf
	for visited := uint64(0); visited < blocks; visited++ {
		data, err := fs.dirBlock(dir, block)
		if err != nil {
			return entryLoc{}, err
		}
		if data == nil {
			return entryLoc{}, corrupt("hole in an indexed directory")
		}
		if isIndexNode(data) && !fs.isCanonicalEmptyLeaf(data) {
			return entryLoc{}, corrupt("hash tree leaf is an index block")
		}
		loc, found, err := fs.scanLeaf(dir, data, name)
		if err != nil {
			return entryLoc{}, err
		}
		if found {
			loc.logical = block
			return loc, nil
		}
		next, startHash, more, err := fs.nextLeaf(dir, descent.frames[:descent.levels+1])
		if err != nil {
			return entryLoc{}, err
		}
		if !more || startHash&^1 != descent.hash || startHash&1 == 0 {
			return entryLoc{}, fail(KindNotFound, "")
		}
		if next == block {
			return entryLoc{}, corrupt("hash tree leaf references itself")
		}
		if next == 0 || next >= blocks {
			return entryLoc{}, corrupt("hash tree points outside the directory")
		}
		if dxAncestor(descent.frames[:descent.levels+1], next) {
			return entryLoc{}, corrupt("hash tree leaf references an ancestor block")
		}
		block = next
	}
	return entryLoc{}, corrupt("hash tree collision chain does not end")
}

// scanLeaf finds name in one leaf and remembers the record before it.
func (fs *FS) scanLeaf(dir *Inode, data []byte, name []byte) (entryLoc, bool, error) {
	end, err := fs.leafEnd(dir, data)
	if err != nil {
		return entryLoc{}, false, err
	}
	reader := direntReader{data: data, end: end, fs: fs}
	prev := -1
	for {
		raw, ok, err := reader.next()
		if err != nil || !ok {
			return entryLoc{}, false, err
		}
		if raw.inode != 0 && string(raw.name) == string(name) {
			return entryLoc{offset: raw.offset, prev: prev, inode: raw.inode, fileType: raw.fileType}, true, nil
		}
		prev = raw.offset
	}
}

// removeEntry unlinks the record at loc: the previous record absorbs it,
// or, first in its block, it is marked unused.
func (fs *FS) removeEntry(dir *Inode, loc entryLoc) error {
	data, err := fs.stageDirBlock(dir, loc.logical)
	if err != nil {
		return err
	}
	if loc.prev >= 0 {
		putLE16(data[loc.prev+4:], uint16(recLen(data, loc.prev)+recLen(data, loc.offset)))
	} else {
		putLE32(data[loc.offset:], 0)
	}
	fs.sealLeaf(dir, data)
	return nil
}

// retarget points the record at loc to another inode.
func (fs *FS) retarget(dir *Inode, loc entryLoc, inode uint32, fileType uint8) error {
	data, err := fs.stageDirBlock(dir, loc.logical)
	if err != nil {
		return err
	}
	putLE32(data[loc.offset:], inode)
	data[loc.offset+7] = fileType
	fs.sealLeaf(dir, data)
	return nil
}

// dotDot reads the parent a directory's ".." records.
func (fs *FS) dotDot(dir *Inode) (uint32, error) {
	data, err := fs.dirBlock(dir, 0)
	if err != nil {
		return 0, err
	}
	if data == nil || le16(data, 4) != 12 || data[12+6] != 2 || data[20] != '.' || data[21] != '.' {
		return 0, corrupt("directory has no dot-dot entry")
	}
	return le32(data, 12), nil
}

// setDotDot points a directory's ".." at parent.
func (fs *FS) setDotDot(dir *Inode, parent uint32) error {
	if _, err := fs.dotDot(dir); err != nil {
		return err
	}
	data, err := fs.stageDirBlock(dir, 0)
	if err != nil {
		return err
	}
	putLE32(data[12:], parent)
	if fs.isIndexed(dir) {
		fs.sealDx(dir, data, dxRootEntries)
	} else {
		fs.sealLeaf(dir, data)
	}
	return nil
}

// dirEmpty reports whether dir holds nothing but "." and "..".
func (fs *FS) dirEmpty(dir *Inode) (bool, error) {
	empty := true
	_, err := fs.ReadDir(dir, 0, func(*DirEntry) bool {
		empty = false
		return false
	})
	return empty, err
}

// formatDir writes the first block of a new directory.
func (fs *FS) formatDir(dir *Inode, data []byte, parent uint32) {
	fs.initLeaf(data)
	putDirent(data, 0, dir.Number, 12, []byte("."), FileTypeDir)
	putDirent(data, 12, parent, fs.leafLimit()-12, []byte(".."), FileTypeDir)
	fs.sealLeaf(dir, data)
}
