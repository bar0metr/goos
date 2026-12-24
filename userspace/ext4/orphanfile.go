package ext4

// The orphan file is a regular inode whose data blocks hold the inodes whose
// cleanup spans transactions, as Linux v6.12 stores them. Each block is an
// array of little-endian inode numbers followed by a tail: the magic word and,
// on metadata_csum volumes, the CRC32C of the slot array. The file is
// allocated and sized by the filesystem builder; this implementation never
// grows or shrinks it. A full file falls back to the classic s_last_orphan and
// i_dtime chain so tracking is never lost (orphan.go).
//
// The checksum seed is the orphan inode's own checksum seed, derived from the
// filesystem seed, the inode number and its generation. It is chained over the
// physical block number as a little-endian 64-bit value and then the slot
// bytes, as Linux and e2fsprogs compute it. Without metadata_csum there is no
// checksum to verify or maintain; a read-only mount of such a volume skips it,
// while a writable mount requires metadata_csum in its feature negotiation.

const (
	// maxOrphanFileBlocks bounds the orphan file this implementation accepts.
	// At 4 KiB blocks that is 512 blocks and at most 523264 slots.
	maxOrphanFileBlocks = 512
	// orphanBlockMagic marks the tail of every orphan file block.
	orphanBlockMagic = 0x0b10ca04
	// orphanBlockTail is the tail's size: magic and checksum, both LE32.
	orphanBlockTail = 8
)

// orphanFileInfo is the validated, fixed layout of the orphan file.
type orphanFileInfo struct {
	blocks   []uint64
	seed     uint32
	slotsPer int
}

// blockAllocated reports whether block's bit is set in its group's block
// bitmap. A block in an uninitialized group is not allocated.
func (fs *FS) blockAllocated(block uint64) (bool, error) {
	if block < uint64(fs.sb.FirstDataBlock) || block >= fs.sb.BlocksCount {
		return false, nil
	}
	group := fs.groupOf(block)
	desc, err := fs.group(group)
	if err != nil {
		return false, err
	}
	if desc.Flags&groupBlockUninit != 0 {
		return false, nil
	}
	bitmap, unlock, err := fs.cache.get(desc.BlockBitmap)
	if err != nil {
		return false, err
	}
	defer unlock()
	return testBit(bitmap, block-fs.groupStart(group)), nil
}

// verifyOrphanBlock checks one orphan file block's tail: the magic always,
// and the CRC32C over the physical block number and slot bytes when the
// volume has metadata_csum.
func (fs *FS) verifyOrphanBlock(data []byte, seed uint32, physical uint64) error {
	if le32(data, len(data)-orphanBlockTail) != orphanBlockMagic {
		return corrupt("orphan file block has bad magic")
	}
	if fs.sb.HasMetadataCsum() {
		crc := crc32cLE64(seed, physical)
		crc = crc32c(crc, data[:len(data)-orphanBlockTail])
		if crc != le32(data, len(data)-4) {
			return corrupt("orphan file block checksum mismatch")
		}
	}
	return nil
}

// loadOrphanFile validates the orphan file inode, its block mapping, block
// tails and checksums, then reads its slots into memory. writable says the
// caller will clean up entries: every non-zero slot is validated against its
// inode before any cleanup mutation, and a free inode, an unknown type, a
// linked non-regular inode, a duplicate or an inode already on the classic
// list refuses the mount. A read-only mount needs the structure intact and
// the file empty; entries it would have to clean up need recovery.
//
// A non-zero slot naming an allocated inode that has since been reused by a
// new regular file is indistinguishable from a truncate that never removed
// its entry. Linux v6.12 treats such a reference as valid: the linked regular
// file is trimmed to its current size and the slot cleared. This code keeps
// that rule except for the orphan file inode itself, which orphanInode rejects
// before cleanup as a corrupt self-reference.
func (fs *FS) loadOrphanFile(writable bool) error {
	fs.orphanFile = nil
	fs.orphanSlots = nil
	fs.orphanIndex = nil
	if fs.sb.Features.Compat&compatOrphanFile == 0 {
		return nil
	}
	number := fs.sb.OrphanFileInode
	if number < fs.sb.FirstInode || number > fs.sb.InodesCount {
		return corrupt("orphan file inode out of range")
	}
	allocated, err := fs.inodeAllocated(number)
	if err != nil {
		return err
	}
	if !allocated {
		return corrupt("orphan file inode is not allocated")
	}
	inode, err := fs.readInode(number)
	if err != nil {
		return err
	}
	if !inode.IsRegular() {
		return corrupt("orphan file inode is not a regular file")
	}
	if err := fs.checkInode(inode); err != nil {
		return err
	}
	if inode.Links != 1 {
		return corrupt("orphan file inode has a link count other than one")
	}
	blockSize := uint64(fs.blockSize)
	if inode.Size == 0 || inode.Size%blockSize != 0 {
		return corrupt("orphan file size is not a positive whole number of blocks")
	}
	blocks := inode.Size / blockSize
	if blocks > maxOrphanFileBlocks {
		return corrupt("orphan file has more blocks than supported")
	}
	mapped := make([]uint64, blocks)
	seenBlock := make(map[uint64]bool, blocks)
	for logical := uint64(0); logical < blocks; logical++ {
		mapping, err := fs.mapBlock(inode, logical)
		if err != nil {
			return err
		}
		if mapping.Hole {
			return corrupt("orphan file block is a hole")
		}
		if mapping.Unwritten {
			return corrupt("orphan file block is unwritten")
		}
		physical := mapping.Physical
		if physical <= uint64(fs.sb.FirstDataBlock) || physical >= fs.sb.BlocksCount {
			return corrupt("orphan file block outside the volume")
		}
		if seenBlock[physical] {
			return corrupt("orphan file maps one block twice")
		}
		allocated, err := fs.blockAllocated(physical)
		if err != nil {
			return err
		}
		if !allocated {
			return corrupt("orphan file block is not allocated")
		}
		seenBlock[physical] = true
		mapped[logical] = physical
	}
	slotsPerBlock := (int(blockSize) - orphanBlockTail) / 4
	slots := make([]uint32, int(blocks)*slotsPerBlock)
	for index := uint64(0); index < blocks; index++ {
		physical := mapped[index]
		data, unlock, err := fs.cache.get(physical)
		if err != nil {
			return err
		}
		tailErr := fs.verifyOrphanBlock(data, inode.csumSeed, physical)
		for slot := 0; slot < slotsPerBlock; slot++ {
			slots[int(index)*slotsPerBlock+slot] = le32(data, slot*4)
		}
		unlock()
		if tailErr != nil {
			return tailErr
		}
	}
	if !writable {
		for _, value := range slots {
			if value != 0 {
				return fail(KindNeedsRecovery, "orphan file holds inodes to clean up")
			}
		}
	} else {
		classic := make(map[uint32]bool, len(fs.orphans))
		for _, listed := range fs.orphans {
			classic[listed] = true
		}
		seen := make(map[uint32]bool)
		for _, value := range slots {
			if value == 0 {
				continue
			}
			if value < fs.sb.FirstInode || value > fs.sb.InodesCount {
				return corrupt("orphan file names an inode out of range")
			}
			if seen[value] {
				return corrupt("orphan file names an inode twice")
			}
			if classic[value] {
				return corrupt("orphan file names an inode also on the orphan list")
			}
			seen[value] = true
			entry, err := fs.orphanInode(value)
			if err != nil {
				return err
			}
			if entry.Links != 0 {
				if !entry.IsRegular() {
					return corrupt("orphan file names a linked non-file")
				}
				if err := fs.checkMutable(entry); err != nil {
					return err
				}
			} else if err := fs.checkReleasable(entry); err != nil {
				return err
			}
		}
	}
	info := &orphanFileInfo{blocks: mapped, seed: inode.csumSeed, slotsPer: slotsPerBlock}
	index := make(map[uint32]int)
	for slot, value := range slots {
		if value != 0 {
			index[value] = slot
		}
	}
	fs.orphanFile, fs.orphanSlots, fs.orphanIndex = info, slots, index
	return nil
}

// sealOrphanBlock writes the checksum of an orphan block the running
// transaction has just changed. Without metadata_csum there is no checksum
// to maintain.
func (fs *FS) sealOrphanBlock(data []byte, physical uint64) {
	if !fs.sb.HasMetadataCsum() {
		return
	}
	crc := crc32cLE64(fs.orphanFile.seed, physical)
	crc = crc32c(crc, data[:len(data)-orphanBlockTail])
	putLE32(data[len(data)-4:], crc)
}

// addOrphanFile places inode in the lowest free orphan file slot. It reports
// false when the file is full, so the caller uses the classic list; an I/O or
// credit error fails instead. The slot write and the tail checksum change in
// one staged metadata block, and a file entry never touches i_dtime.
func (fs *FS) addOrphanFile(inode *Inode) (bool, error) {
	if fs.orphanFile == nil {
		return false, nil
	}
	slot := -1
	for index := range fs.orphanSlots {
		if fs.orphanFileValue(index) == 0 {
			slot = index
			break
		}
	}
	if slot < 0 {
		return false, nil
	}
	block := slot / fs.orphanFile.slotsPer
	within := slot % fs.orphanFile.slotsPer
	physical := fs.orphanFile.blocks[block]
	data, err := fs.stage(physical)
	if err != nil {
		return false, err
	}
	if err := fs.verifyOrphanBlock(data, fs.orphanFile.seed, physical); err != nil {
		return false, err
	}
	putLE32(data[within*4:], inode.Number)
	fs.sealOrphanBlock(data, physical)
	if fs.txn.orphanFileEdits == nil {
		fs.txn.orphanFileEdits = make(map[int]uint32)
	}
	fs.txn.orphanFileEdits[slot] = inode.Number
	return true, nil
}

// removeOrphanFile clears inode's slot when the orphan file holds it. The
// inode is not changed: i_dtime belongs to the classic list alone.
func (fs *FS) removeOrphanFile(inode *Inode) (bool, error) {
	slot := fs.orphanFileSlot(inode.Number)
	if slot < 0 {
		return false, nil
	}
	block := slot / fs.orphanFile.slotsPer
	within := slot % fs.orphanFile.slotsPer
	physical := fs.orphanFile.blocks[block]
	data, err := fs.stage(physical)
	if err != nil {
		return false, err
	}
	if err := fs.verifyOrphanBlock(data, fs.orphanFile.seed, physical); err != nil {
		return false, err
	}
	putLE32(data[within*4:], 0)
	fs.sealOrphanBlock(data, physical)
	if fs.txn.orphanFileEdits == nil {
		fs.txn.orphanFileEdits = make(map[int]uint32)
	}
	fs.txn.orphanFileEdits[slot] = 0
	return true, nil
}

// orphanFileValue returns a slot's value as the committed table and the
// pending and running transactions leave it.
func (fs *FS) orphanFileValue(slot int) uint32 {
	if slot < 0 || slot >= len(fs.orphanSlots) {
		return 0
	}
	if t := fs.txn; t != nil {
		if value, ok := t.orphanFileEdits[slot]; ok {
			return value
		}
	}
	if p := fs.pending; p != nil {
		if value, ok := p.orphanFileEdits[slot]; ok {
			return value
		}
	}
	return fs.orphanSlots[slot]
}

// orphanFileSlot returns the linear slot holding inode, or -1.
func (fs *FS) orphanFileSlot(number uint32) int {
	if fs.orphanFile == nil {
		return -1
	}
	if slot, ok := fs.orphanIndex[number]; ok && fs.orphanFileValue(slot) == number {
		return slot
	}
	if p := fs.pending; p != nil {
		for slot, value := range p.orphanFileEdits {
			if value == number && fs.orphanFileValue(slot) == number {
				return slot
			}
		}
	}
	if t := fs.txn; t != nil {
		for slot, value := range t.orphanFileEdits {
			if value == number && fs.orphanFileValue(slot) == number {
				return slot
			}
		}
	}
	return -1
}

// orphanFileEmpty reports whether the committed and staged slot tables name
// no inode.
func (fs *FS) orphanFileEmpty() bool {
	for slot := range fs.orphanSlots {
		if fs.orphanFileValue(slot) != 0 {
			return false
		}
	}
	return true
}

// orphanStructuresEmpty reports whether the classic list and the orphan file
// name no inode. A clean unmount clears orphan_present only when this holds.
func (fs *FS) orphanStructuresEmpty() bool {
	return len(fs.orphanList()) == 0 && fs.sb.LastOrphan == 0 && fs.orphanFileEmpty()
}

// orphanNumbers lists every inode the classic list or orphan file names, in
// the order cleanup processes them.
func (fs *FS) orphanNumbers() []uint32 {
	list := append([]uint32(nil), fs.orphanList()...)
	for slot := range fs.orphanSlots {
		if number := fs.orphanFileValue(slot); number != 0 {
			list = append(list, number)
		}
	}
	return list
}
