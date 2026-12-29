package ext4

const (
	groupInodeUninit  = 0x1
	groupBlockUninit  = 0x2
	groupItableZeroed = 0x4
	groupKnownFlags   = groupInodeUninit | groupBlockUninit | groupItableZeroed
)

// Packed metadata intervals. The low two bits name the kind; the rest is
// the first block. A block number fits in 62 bits because a block is at
// least 1 KiB and the volume fits in a 64-bit byte count.
const (
	rangeBlockBitmap = iota
	rangeInodeBitmap
	rangeInodeTable
	rangeKindMask = 3
)

// Group is one decoded block group descriptor.
type Group struct {
	BlockBitmap      uint64
	InodeBitmap      uint64
	InodeTable       uint64
	FreeBlocks       uint32
	FreeInodes       uint32
	UsedDirs         uint32
	Flags            uint16
	ItableUnused     uint32
	BlockBitmapCsum  uint32
	InodeBitmapCsum  uint32
	Checksum         uint16
	descriptorOffset uint64
}

// descriptorLocation returns the block and byte offset of group's
// descriptor. meta_bg is refused at mount, so the table is contiguous after
// the primary superblock.
func (fs *FS) descriptorLocation(group uint32) (uint64, int) {
	size := uint64(fs.sb.DescriptorSize)
	byteOffset := uint64(group) * size
	blockSize := uint64(fs.blockSize)
	block := uint64(fs.sb.FirstDataBlock) + 1 + byteOffset/blockSize
	return block, int(byteOffset % blockSize)
}

// group reads, decodes and verifies the descriptor of group.
func (fs *FS) group(group uint32) (Group, error) {
	if uint64(group) >= fs.groups {
		return Group{}, corrupt("group number out of range")
	}
	block, offset := fs.descriptorLocation(group)
	data, unlock, err := fs.cache.get(block)
	if err != nil {
		return Group{}, err
	}
	defer unlock()

	size := int(fs.sb.DescriptorSize)
	raw := data[offset : offset+size]
	desc := Group{
		BlockBitmap:      uint64(le32(raw, 0x0)),
		InodeBitmap:      uint64(le32(raw, 0x4)),
		InodeTable:       uint64(le32(raw, 0x8)),
		FreeBlocks:       uint32(le16(raw, 0xC)),
		FreeInodes:       uint32(le16(raw, 0xE)),
		UsedDirs:         uint32(le16(raw, 0x10)),
		Flags:            le16(raw, 0x12),
		BlockBitmapCsum:  uint32(le16(raw, 0x18)),
		InodeBitmapCsum:  uint32(le16(raw, 0x1A)),
		ItableUnused:     uint32(le16(raw, 0x1C)),
		Checksum:         le16(raw, 0x1E),
		descriptorOffset: block*uint64(fs.blockSize) + uint64(offset),
	}
	if size >= 64 {
		desc.BlockBitmap |= uint64(le32(raw, 0x20)) << 32
		desc.InodeBitmap |= uint64(le32(raw, 0x24)) << 32
		desc.InodeTable |= uint64(le32(raw, 0x28)) << 32
		desc.FreeBlocks |= uint32(le16(raw, 0x2C)) << 16
		desc.FreeInodes |= uint32(le16(raw, 0x2E)) << 16
		desc.UsedDirs |= uint32(le16(raw, 0x30)) << 16
		desc.ItableUnused |= uint32(le16(raw, 0x32)) << 16
		desc.BlockBitmapCsum |= uint32(le16(raw, 0x38)) << 16
		desc.InodeBitmapCsum |= uint32(le16(raw, 0x3A)) << 16
	}
	if want, checked := fs.descriptorChecksum(group, raw); checked && want != desc.Checksum && !fs.beforeReplay {
		return Group{}, corrupt("group descriptor checksum mismatch")
	}
	return desc, nil
}

// descriptorChecksum computes the checksum the descriptor should carry and
// whether the volume checksums descriptors at all.
func (fs *FS) descriptorChecksum(group uint32, raw []byte) (uint16, bool) {
	switch {
	case fs.sb.HasMetadataCsum():
		crc := crc32cLE32(fs.seed, group)
		crc = crc32c(crc, raw[:0x1E])
		crc = crc32cZeros(crc, 2)
		crc = crc32c(crc, raw[0x20:])
		return uint16(crc), true
	case fs.sb.Features.ROCompat&roCompatGDTCsum != 0:
		var number [4]byte
		putLE32(number[:], group)
		crc := crc16(0xFFFF, fs.sb.UUID[:])
		crc = crc16(crc, number[:])
		crc = crc16(crc, raw[:0x1E])
		if len(raw) > 0x20 {
			crc = crc16(crc, raw[0x20:])
		}
		return crc, true
	}
	return 0, false
}

// groupsInitialized reports whether descriptors may mark groups as not yet
// initialized.
func (fs *FS) groupsInitialized() bool {
	return fs.sb.Features.ROCompat&(roCompatGDTCsum|roCompatMetadataCsum) != 0
}

// groupBlocks is the number of blocks in group; the last group may be short.
func (fs *FS) groupBlocks(group uint32) uint64 {
	first := uint64(fs.sb.FirstDataBlock) + uint64(group)*uint64(fs.sb.BlocksPerGroup)
	remaining := fs.sb.BlocksCount - first
	if remaining > uint64(fs.sb.BlocksPerGroup) {
		return uint64(fs.sb.BlocksPerGroup)
	}
	return remaining
}

// descriptorTableBlocks is the number of blocks one copy of the group
// descriptor table occupies.
func (fs *FS) descriptorTableBlocks() uint64 {
	return (fs.groups*uint64(fs.sb.DescriptorSize) + uint64(fs.blockSize) - 1) / uint64(fs.blockSize)
}

// inodeTableBlocks is the number of blocks one group's inode table occupies.
func (fs *FS) inodeTableBlocks() uint64 {
	return uint64(fs.sb.InodesPerGroup) * uint64(fs.sb.InodeSize) / uint64(fs.blockSize)
}

// baseMetaBounds returns the reserved superblock, descriptor table and
// reserved GDT interval at the start of a group that carries a backup. The
// first block is the boot area of a 1 KiB volume, which precedes group 0.
// ok is false when the end overflowed.
func (fs *FS) baseMetaBounds(group uint32) (uint64, uint64, bool) {
	start := fs.groupStart(group)
	first := start
	if group == 0 {
		first = 0
	}
	last, ok := addOK(start, 1)
	if !ok {
		return 0, 0, false
	}
	if last, ok = addOK(last, fs.descriptorTableBlocks()); !ok {
		return 0, 0, false
	}
	if last, ok = addOK(last, uint64(fs.sb.ReservedGDTBlocks)); !ok {
		return 0, 0, false
	}
	return first, last, true
}

func packRange(start uint64, kind uint64) uint64 { return start<<2 | kind }

// rangeBounds decodes a packed interval into [start, end).
func (fs *FS) rangeBounds(value uint64) (uint64, uint64) {
	start := value >> 2
	if value&rangeKindMask == rangeInodeTable {
		return start, start + fs.inodeTableBlocks()
	}
	return start, start + 1
}

// groupMetadataRanges lists the block bitmap, inode bitmap and inode table
// interval of every group, packed as a block and its kind. It is bounded by
// three entries per group (24 MB at the 1M group ceiling) and used only
// transiently by mount validation. Base superblock areas are ordered by
// group and merged with this list without storing them.
func (fs *FS) groupMetadataRanges() ([]uint64, error) {
	ranges := make([]uint64, 0, int(fs.groups)*3)
	for group := uint32(0); uint64(group) < fs.groups; group++ {
		desc, err := fs.group(group)
		if err != nil {
			return nil, err
		}
		ranges = append(ranges,
			packRange(desc.BlockBitmap, rangeBlockBitmap),
			packRange(desc.InodeBitmap, rangeInodeBitmap),
			packRange(desc.InodeTable, rangeInodeTable))
	}
	return ranges, nil
}

// groupClip returns the part of [first, last) inside [start, end).
func groupClip(first, last, start, end uint64) (uint64, uint64, bool) {
	if first < start {
		first = start
	}
	if last > end {
		last = end
	}
	return first, last, first < last
}

// markGroupRun sets in bits the blocks of [start, end) that [first, last)
// covers. Validation, protected-bit checks and initBlockBitmap all derive
// group overhead through this clipping.
func markGroupRun(bits []byte, start, end, first, last uint64) {
	first, last, ok := groupClip(first, last, start, end)
	if !ok {
		return
	}
	for block := first; block < last; block++ {
		setBit(bits, block-start)
	}
}

// validateBackupGroups checks the raw sparse_super2 slots once before any
// placement decision. A zero slot is an unused placeholder; a nonzero slot
// names a backup group, and duplicates are rejected more strictly than
// Linux's membership test. Stale slots are ignored when the feature is
// clear. This runs after replay, not in the recovery bootstrap, which may
// read a torn primary whose committed journal copy restores valid slots.
func (fs *FS) validateBackupGroups() error {
	if fs.sb.Features.Compat&compatSparseSuper2 == 0 {
		return nil
	}
	first, second := fs.sb.BackupGroups[0], fs.sb.BackupGroups[1]
	for _, group := range [...]uint32{first, second} {
		if group != 0 && uint64(group) >= fs.groups {
			return corrupt("sparse_super2 backup group out of range")
		}
	}
	if first != 0 && first == second {
		return corrupt("sparse_super2 backup groups are duplicated")
	}
	return nil
}

// validateGroups checks every descriptor once at mount: checksums, legal
// group flags, metadata locations inside the volume and outside every
// superblock, descriptor and reserved GDT area, and disjoint metadata
// intervals across groups, including flex_bg placement. An uninitialized
// block group must agree with the free count its geometry derives. Counts
// are checked against each group and against the initialized flags before
// any mount mutation; verifyGroupCounts checks initialized bitmap bits on
// writable mounts. Complete free-count sums against the superblock are
// deliberately left to writable mounts: Linux tolerates their lag after
// an unclean shutdown.
func (fs *FS) validateGroups() error {
	if err := fs.validateBackupGroups(); err != nil {
		return err
	}
	itableBlocks := fs.inodeTableBlocks()
	ranges := make([]uint64, 0, int(fs.groups)*3)
	for group := uint32(0); uint64(group) < fs.groups; group++ {
		desc, err := fs.group(group)
		if err != nil {
			return err
		}
		if desc.Flags&^groupKnownFlags != 0 {
			return corrupt("unknown block group flags")
		}
		if !fs.groupsInitialized() {
			if desc.Flags&(groupInodeUninit|groupBlockUninit) != 0 {
				return corrupt("uninitialized group flags without group checksums")
			}
			if desc.ItableUnused != 0 {
				return corrupt("itable_unused without group checksums")
			}
		}
		if group == 0 && desc.Flags&(groupInodeUninit|groupBlockUninit) != 0 {
			return corrupt("first block group marked uninitialized")
		}
		if uint64(group)+1 == fs.groups && desc.Flags&groupBlockUninit != 0 {
			return corrupt("last block group marked block uninitialized")
		}
		if desc.Flags&groupInodeUninit != 0 &&
			(desc.FreeInodes != fs.sb.InodesPerGroup || desc.UsedDirs != 0) {
			return corrupt("uninitialized inode group with inodes in use")
		}
		if uint64(desc.FreeBlocks) > fs.groupBlocks(group) || desc.FreeInodes > fs.sb.InodesPerGroup ||
			desc.UsedDirs > fs.sb.InodesPerGroup || desc.ItableUnused > fs.sb.InodesPerGroup ||
			desc.ItableUnused > desc.FreeInodes {
			return corrupt("group counts larger than the group")
		}
		if fs.groupHasSuper(group) {
			first, end, ok := fs.baseMetaBounds(group)
			groupEnd := fs.groupStart(group) + fs.groupBlocks(group)
			if !ok || end < first || end > groupEnd {
				return corrupt("backup superblock or descriptor table outside its group")
			}
		}
		for _, entry := range [...]struct {
			start uint64
			kind  uint64
		}{
			{desc.BlockBitmap, rangeBlockBitmap},
			{desc.InodeBitmap, rangeInodeBitmap},
			{desc.InodeTable, rangeInodeTable},
		} {
			length := uint64(1)
			if entry.kind == rangeInodeTable {
				length = itableBlocks
			}
			end, ok := addOK(entry.start, length)
			if !ok || end > fs.sb.BlocksCount {
				return corrupt("group metadata outside the volume")
			}
			if fs.sb.Features.Incompat&incompatFlexBG == 0 {
				start := fs.groupStart(group)
				if entry.start < start || end > start+fs.groupBlocks(group) {
					return corrupt("group metadata outside its group without flex_bg")
				}
			}
			ranges = append(ranges, packRange(entry.start, entry.kind))
		}
	}
	sortBlocks(ranges)
	var previousEnd uint64
	for index, value := range ranges {
		start, end := fs.rangeBounds(value)
		if end < start || end > fs.sb.BlocksCount {
			return corrupt("group metadata outside the volume")
		}
		if index > 0 && start < previousEnd {
			return corrupt("group metadata ranges overlap")
		}
		previousEnd = end
	}
	// Every reserved base area fits in its own group, so the areas are
	// ordered and disjoint. Merge them with the sorted metadata intervals
	// without allocating a second range list.
	mi := 0
	for group := uint32(0); uint64(group) < fs.groups; group++ {
		if !fs.groupHasSuper(group) {
			continue
		}
		first, last, ok := fs.baseMetaBounds(group)
		groupEnd := fs.groupStart(group) + fs.groupBlocks(group)
		if !ok || last < first || last > groupEnd {
			return corrupt("backup superblock or descriptor table outside its group")
		}
		for mi < len(ranges) {
			_, end := fs.rangeBounds(ranges[mi])
			if end > first {
				break
			}
			mi++
		}
		if mi < len(ranges) {
			start, _ := fs.rangeBounds(ranges[mi])
			if start < last {
				return corrupt("group metadata overlaps a superblock, descriptor table or reserved GDT area")
			}
		}
	}
	// A block bitmap the descriptor marks uninitialized must agree with the
	// free count its geometry derives: group blocks minus every reserved
	// base block and every group's metadata interval physically inside it.
	mi = 0
	for group := uint32(0); uint64(group) < fs.groups; group++ {
		desc, err := fs.group(group)
		if err != nil {
			return err
		}
		if fs.sb.HasMetadataCsum() {
			if err := fs.verifyBitmaps(group, &desc); err != nil {
				return err
			}
		}
		if desc.Flags&groupBlockUninit == 0 {
			continue
		}
		start := fs.groupStart(group)
		end := start + fs.groupBlocks(group)
		for mi < len(ranges) {
			_, rangeEnd := fs.rangeBounds(ranges[mi])
			if rangeEnd > start {
				break
			}
			mi++
		}
		overhead := uint64(0)
		if fs.groupHasSuper(group) {
			_, last, ok := fs.baseMetaBounds(group)
			if !ok || last < start || last > end {
				return corrupt("backup superblock or descriptor table outside its group")
			}
			overhead += last - start
		}
		for index := mi; index < len(ranges); index++ {
			first, last := fs.rangeBounds(ranges[index])
			if first >= end {
				break
			}
			first, last, ok := groupClip(first, last, start, end)
			if ok {
				overhead += last - first
			}
		}
		if fs.groupBlocks(group)-overhead != uint64(desc.FreeBlocks) {
			return corrupt("uninitialized group free count disagrees with its metadata")
		}
	}
	return nil
}

// verifyBitmaps checks the CRC32C of the group's bitmaps. A bitmap the
// descriptor marks uninitialized carries no meaningful bytes and is skipped.
func (fs *FS) verifyBitmaps(group uint32, desc *Group) error {
	wide := fs.sb.DescriptorSize >= 64
	if desc.Flags&groupBlockUninit == 0 {
		if err := fs.cache.withBlock(desc.BlockBitmap, func(data []byte) error {
			crc := crc32c(fs.seed, data[:fs.sb.ClustersPerGroup/8])
			if !wide {
				crc &= 0xFFFF
			}
			if crc != desc.BlockBitmapCsum {
				return corrupt("block bitmap checksum mismatch")
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if desc.Flags&groupInodeUninit == 0 {
		if err := fs.cache.withBlock(desc.InodeBitmap, func(data []byte) error {
			crc := crc32c(fs.seed, data[:fs.sb.InodesPerGroup/8])
			if !wide {
				crc &= 0xFFFF
			}
			if crc != desc.InodeBitmapCsum {
				return corrupt("inode bitmap checksum mismatch")
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
