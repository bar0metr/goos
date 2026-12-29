package ext4

// Block and inode allocation. Every bitmap, descriptor and counter change
// goes through the open transaction. A group descriptor checksum is
// recomputed whenever one changes; metadata_csum profiles also refresh the
// bitmap checksum fields, while GDT_CSUM-only leaves those fields alone.

func setBit(bitmap []byte, bit uint64)       { bitmap[bit/8] |= 1 << (bit % 8) }
func clearBit(bitmap []byte, bit uint64)     { bitmap[bit/8] &^= 1 << (bit % 8) }
func testBit(bitmap []byte, bit uint64) bool { return bitmap[bit/8]&(1<<(bit%8)) != 0 }
func (fs *FS) groupStart(group uint32) uint64 {
	return uint64(fs.sb.FirstDataBlock) + uint64(group)*uint64(fs.sb.BlocksPerGroup)
}

// groupOf returns the group holding block.
func (fs *FS) groupOf(block uint64) uint32 {
	return uint32((block - uint64(fs.sb.FirstDataBlock)) / uint64(fs.sb.BlocksPerGroup))
}

// groupHasSuper reports whether group holds a superblock or backup and a
// descriptor table copy: group 0 always; sparse_super2 uses s_backup_bgs,
// sparse_super uses group 1 and the powers of 3, 5 and 7; without either
// sparse feature every group carries a copy.
func (fs *FS) groupHasSuper(group uint32) bool {
	if group == 0 {
		return true
	}
	if fs.sb.Features.Compat&compatSparseSuper2 != 0 {
		return group == fs.sb.BackupGroups[0] || group == fs.sb.BackupGroups[1]
	}
	if group == 1 || fs.sb.Features.ROCompat&roCompatSparseSuper == 0 {
		return true
	}
	return isPowerOf(group, 3) || isPowerOf(group, 5) || isPowerOf(group, 7)
}

func isPowerOf(value uint32, base uint32) bool {
	for value%base == 0 {
		value /= base
	}
	return value == 1
}

// sealGroup recomputes the descriptor checksum of group and stages the
// descriptor with desc's counts and flags. On metadata_csum volumes it also
// recomputes the bitmap checksums from the transaction, so staged changes
// are covered; the CRC16 profile writes no CRC32C fields.
func (fs *FS) sealGroup(group uint32, desc *Group) error {
	wide := fs.sb.DescriptorSize >= 64
	if fs.sb.HasMetadataCsum() {
		if desc.Flags&groupBlockUninit == 0 {
			if err := fs.cache.withBlock(desc.BlockBitmap, func(data []byte) error {
				desc.BlockBitmapCsum = crc32c(fs.seed, data[:fs.sb.ClustersPerGroup/8])
				return nil
			}); err != nil {
				return err
			}
		}
		if desc.Flags&groupInodeUninit == 0 {
			if err := fs.cache.withBlock(desc.InodeBitmap, func(data []byte) error {
				desc.InodeBitmapCsum = crc32c(fs.seed, data[:fs.sb.InodesPerGroup/8])
				return nil
			}); err != nil {
				return err
			}
		}
		if !wide {
			desc.BlockBitmapCsum &= 0xFFFF
			desc.InodeBitmapCsum &= 0xFFFF
		}
	}
	block, offset := fs.descriptorLocation(group)
	data, err := fs.stage(block)
	if err != nil {
		return err
	}
	raw := data[offset : offset+int(fs.sb.DescriptorSize)]
	putLE16(raw[0xC:], uint16(desc.FreeBlocks))
	putLE16(raw[0xE:], uint16(desc.FreeInodes))
	putLE16(raw[0x10:], uint16(desc.UsedDirs))
	putLE16(raw[0x12:], desc.Flags)
	putLE16(raw[0x18:], uint16(desc.BlockBitmapCsum))
	putLE16(raw[0x1A:], uint16(desc.InodeBitmapCsum))
	putLE16(raw[0x1C:], uint16(desc.ItableUnused))
	if wide {
		putLE16(raw[0x2C:], uint16(desc.FreeBlocks>>16))
		putLE16(raw[0x2E:], uint16(desc.FreeInodes>>16))
		putLE16(raw[0x30:], uint16(desc.UsedDirs>>16))
		putLE16(raw[0x32:], uint16(desc.ItableUnused>>16))
		putLE16(raw[0x38:], uint16(desc.BlockBitmapCsum>>16))
		putLE16(raw[0x3A:], uint16(desc.InodeBitmapCsum>>16))
	}
	if crc, checked := fs.descriptorChecksum(group, raw); checked {
		putLE16(raw[0x1E:], crc)
	}
	return nil
}

// initBlockBitmap builds and stages the block bitmap of a group whose
// descriptor marks it uninitialized: every reserved metadata block that
// lies inside it, including other groups' flex metadata, and the padding
// past its last block. The overhead comes from the same intervals
// validateGroups checked, and the result must agree with the descriptor's
// free count. Clearing BLOCK_UNINIT does not mark the group's inode table
// zeroed.
func (fs *FS) initBlockBitmap(group uint32, desc *Group) error {
	start := fs.groupStart(group)
	count := fs.groupBlocks(group)
	end := start + count
	hasSuper := fs.groupHasSuper(group)
	var first, last uint64
	if hasSuper {
		var ok bool
		first, last, ok = fs.baseMetaBounds(group)
		if !ok || last < first || last > end {
			return corrupt("backup superblock or descriptor table outside its group")
		}
	}
	data, err := fs.stageZero(desc.BlockBitmap, true)
	if err != nil {
		return err
	}
	if hasSuper {
		markGroupRun(data, start, end, first, last)
	}
	itableBlocks := fs.inodeTableBlocks()
	for other := uint32(0); uint64(other) < fs.groups; other++ {
		otherDesc, err := fs.group(other)
		if err != nil {
			return err
		}
		markGroupRun(data, start, end, otherDesc.BlockBitmap, otherDesc.BlockBitmap+1)
		markGroupRun(data, start, end, otherDesc.InodeBitmap, otherDesc.InodeBitmap+1)
		markGroupRun(data, start, end, otherDesc.InodeTable, otherDesc.InodeTable+itableBlocks)
	}
	for bit := count; bit < uint64(fs.blockSize)*8; bit++ {
		setBit(data, bit)
	}
	if clearBits(data, 0, count) != uint64(desc.FreeBlocks) {
		return corrupt("uninitialized group free count disagrees with its metadata")
	}
	desc.Flags &^= groupBlockUninit
	return nil
}

// initInodeBitmap stages an empty inode bitmap for a group whose descriptor
// marks it uninitialized; bits past the group's inodes are padding. First
// use resets the unused-table high-water mark: the old value in an
// uninitialized group has no meaning. The inode table bytes are still not
// zeroed, so INODE_ZEROED stays exactly as the descriptor had it.
func (fs *FS) initInodeBitmap(desc *Group) error {
	data, err := fs.stageZero(desc.InodeBitmap, true)
	if err != nil {
		return err
	}
	for bit := uint64(fs.sb.InodesPerGroup); bit < uint64(fs.blockSize)*8; bit++ {
		setBit(data, bit)
	}
	desc.Flags &^= groupInodeUninit
	desc.ItableUnused = fs.sb.InodesPerGroup
	return nil
}

// availableBlocks is what an unprivileged allocation may still take: the
// free count less the blocks reserved for the superuser.
func (fs *FS) availableBlocks() uint64 {
	free, _ := fs.freeCounts()
	if free <= int64(fs.sb.ReservedBlocks) {
		return 0
	}
	return uint64(free) - fs.sb.ReservedBlocks
}

// allocBlocks allocates one run of at most want blocks, searching from goal
// and then the following groups. The run never crosses a group.
func (fs *FS) allocBlocks(goal uint64, want uint64) (uint64, uint64, error) {
	t := fs.txn
	if want == 0 {
		return 0, 0, fail(KindInternal, "empty allocation")
	}
	if available := fs.availableBlocks(); available == 0 {
		return 0, 0, fail(KindNoSpace, "no free blocks")
	} else if want > available {
		want = available
	}
	if goal <= uint64(fs.sb.FirstDataBlock) || goal >= fs.sb.BlocksCount {
		goal = uint64(fs.sb.FirstDataBlock) + 1
	}
	first := fs.groupOf(goal)
	for step := uint64(0); step < fs.groups; step++ {
		group := uint32((uint64(first) + step) % fs.groups)
		desc, err := fs.group(group)
		if err != nil {
			return 0, 0, err
		}
		if desc.FreeBlocks == 0 {
			continue
		}
		start, count := fs.groupStart(group), fs.groupBlocks(group)
		from := uint64(0)
		if step == 0 {
			from = goal - start
		}
		var bitmap []byte
		var unlock func()
		wasUninit := desc.Flags&groupBlockUninit != 0
		if desc.Flags&groupBlockUninit != 0 {
			if err := fs.initBlockBitmap(group, &desc); err != nil {
				return 0, 0, err
			}
			bitmap, err = fs.stage(desc.BlockBitmap)
			unlock = func() {}
		} else {
			bitmap, unlock, err = fs.cache.get(desc.BlockBitmap)
		}
		if err != nil {
			return 0, 0, err
		}
		bit, run := fs.findRun(bitmap, from, count, want, start)
		if run == 0 && from > 0 {
			bit, run = fs.findRun(bitmap, 0, count, want, start)
		}
		unlock()
		if run == 0 {
			if wasUninit {
				// The staged initialization must not reach a commit
				// without the descriptor clearing BLOCK_UNINIT.
				return 0, 0, corrupt("uninitialized group free count disagrees with its bitmap")
			}
			continue
		}
		if run > uint64(desc.FreeBlocks) {
			return 0, 0, corrupt("group free block count below its bitmap's free run")
		}
		if bitmap, err = fs.stage(desc.BlockBitmap); err != nil {
			return 0, 0, err
		}
		for index := uint64(0); index < run; index++ {
			setBit(bitmap, bit+index)
		}
		desc.FreeBlocks -= uint32(run)
		if err := fs.sealGroup(group, &desc); err != nil {
			return 0, 0, err
		}
		t.freeBlocks -= int64(run)
		return start + bit, run, nil
	}
	return 0, 0, fail(KindNoSpace, "no free blocks")
}

// findRun returns the first free bit at or after from and the length of the
// free run there, at most want. Blocks freed since the last commit count as used.
func (fs *FS) findRun(bitmap []byte, from uint64, count uint64, want uint64, start uint64) (uint64, uint64) {
	free := func(bit uint64) bool { return !testBit(bitmap, bit) && !fs.freedSinceCommit(start+bit) }
	for bit := from; bit < count; bit++ {
		if bitmap[bit/8] == 0xFF && bit%8 == 0 {
			bit += 7
			continue
		}
		if !free(bit) {
			continue
		}
		run := uint64(1)
		for run < want && bit+run < count && free(bit+run) {
			run++
		}
		return bit, run
	}
	return 0, 0
}

// protectedOverlap reports whether two half-open intervals intersect.
func protectedOverlap(start, end, first, last uint64) bool {
	return start < last && first < end
}

// rejectProtectedRange refuses a free run that intersects [first, first+length).
func rejectProtectedRange(start, end, first, length uint64) error {
	last, ok := addOK(first, length)
	if !ok || protectedOverlap(start, end, first, last) {
		return corrupt("freeing protected metadata block")
	}
	return nil
}

// rejectProtectedFree checks the whole run against static metadata before
// freeBlocks stages anything: the reserved superblock, descriptor table and
// reserved GDT span of every target group that carries a copy, and every
// group's block bitmap, inode bitmap and inode table. With flex_bg, metadata
// may sit in any group, so every descriptor is scanned regardless of its
// uninitialized flags. Without flex_bg, validation confines a group's
// metadata to that group, so only the target groups' descriptors matter.
func (fs *FS) rejectProtectedFree(start, end uint64) error {
	firstGroup := fs.groupOf(start)
	lastGroup := fs.groupOf(end - 1)
	for group := firstGroup; group <= lastGroup; group++ {
		if !fs.groupHasSuper(group) {
			continue
		}
		first, last, ok := fs.baseMetaBounds(group)
		if !ok || protectedOverlap(start, end, first, last) {
			return corrupt("freeing protected metadata block")
		}
	}
	scanFirst, scanLast := uint64(firstGroup), uint64(lastGroup)
	if fs.sb.Features.Incompat&incompatFlexBG != 0 {
		scanFirst, scanLast = 0, fs.groups-1
	}
	itableBlocks := fs.inodeTableBlocks()
	for group := scanFirst; group <= scanLast; group++ {
		desc, err := fs.group(uint32(group))
		if err != nil {
			return err
		}
		if err := rejectProtectedRange(start, end, desc.BlockBitmap, 1); err != nil {
			return err
		}
		if err := rejectProtectedRange(start, end, desc.InodeBitmap, 1); err != nil {
			return err
		}
		if err := rejectProtectedRange(start, end, desc.InodeTable, itableBlocks); err != nil {
			return err
		}
	}
	return nil
}

// freeBlocks returns a run to the bitmaps. Freeing a block that is already
// free is damage, not a no-op.
func (fs *FS) freeBlocks(start uint64, count uint64) error {
	t := fs.txn
	if start <= uint64(fs.sb.FirstDataBlock) || count == 0 {
		return corrupt("freeing a reserved block")
	}
	end, ok := addOK(start, count)
	if !ok || end > fs.sb.BlocksCount {
		return corrupt("freeing blocks beyond the volume")
	}
	if err := fs.rejectProtectedFree(start, end); err != nil {
		return err
	}
	for count > 0 {
		group := fs.groupOf(start)
		desc, err := fs.group(group)
		if err != nil {
			return err
		}
		if desc.Flags&groupBlockUninit != 0 {
			return corrupt("freeing a block in an uninitialized group")
		}
		first := start - fs.groupStart(group)
		chunk := fs.groupBlocks(group) - first
		if chunk > count {
			chunk = count
		}
		bitmap, err := fs.stage(desc.BlockBitmap)
		if err != nil {
			return err
		}
		for index := uint64(0); index < chunk; index++ {
			if !testBit(bitmap, first+index) {
				return corrupt("freeing a free block")
			}
			clearBit(bitmap, first+index)
		}
		if uint64(desc.FreeBlocks)+chunk > fs.groupBlocks(group) {
			return corrupt("group free block count above the group")
		}
		desc.FreeBlocks += uint32(chunk)
		if err := fs.sealGroup(group, &desc); err != nil {
			return err
		}
		if err := t.noteFreed(start, chunk); err != nil {
			return err
		}
		t.freeBlocks += int64(chunk)
		start += chunk
		count -= chunk
	}
	return nil
}

// allocInode allocates an inode number. A directory goes to a group with
// at least the average free inodes and the most free blocks, spreading
// directory trees; anything else starts at its parent's group.
func (fs *FS) allocInode(parent uint32, dir bool) (uint32, error) {
	t := fs.txn
	_, freeInodes := fs.freeCounts()
	if freeInodes <= 0 {
		return 0, fail(KindNoSpace, "no free inodes")
	}
	first := (parent - 1) / fs.sb.InodesPerGroup
	if dir {
		average := uint64(freeInodes) / fs.groups
		best, bestFree := first, uint32(0)
		for group := uint32(0); uint64(group) < fs.groups; group++ {
			desc, err := fs.group(group)
			if err != nil {
				return 0, err
			}
			if desc.FreeInodes > 0 && uint64(desc.FreeInodes) >= average && desc.FreeBlocks > bestFree {
				best, bestFree = group, desc.FreeBlocks
			}
		}
		first = best
	}
	for step := uint64(0); step < fs.groups; step++ {
		group := uint32((uint64(first) + step) % fs.groups)
		desc, err := fs.group(group)
		if err != nil {
			return 0, err
		}
		if desc.FreeInodes == 0 {
			continue
		}
		if desc.Flags&groupBlockUninit != 0 {
			if err := fs.initBlockBitmap(group, &desc); err != nil {
				return 0, err
			}
		}
		var bitmap []byte
		if desc.Flags&groupInodeUninit != 0 {
			if err := fs.initInodeBitmap(&desc); err != nil {
				return 0, err
			}
		}
		if bitmap, err = fs.stage(desc.InodeBitmap); err != nil {
			return 0, err
		}
		lowest := uint32(0)
		if group == 0 {
			lowest = fs.sb.FirstInode - 1
		}
		for index := lowest; index < fs.sb.InodesPerGroup; index++ {
			if testBit(bitmap, uint64(index)) {
				continue
			}
			setBit(bitmap, uint64(index))
			desc.FreeInodes--
			if dir {
				desc.UsedDirs++
			}
			if used := fs.sb.InodesPerGroup - desc.ItableUnused; index >= used {
				desc.ItableUnused = fs.sb.InodesPerGroup - index - 1
			}
			if err := fs.sealGroup(group, &desc); err != nil {
				return 0, err
			}
			t.freeInodes--
			return group*fs.sb.InodesPerGroup + index + 1, nil
		}
		return 0, corrupt("group free inode count disagrees with its bitmap")
	}
	return 0, fail(KindNoSpace, "no free inodes")
}

// freeInode clears the inode's bitmap bit and records the deletion time.
// Its blocks must already be freed.
func (fs *FS) freeInode(inode *Inode) error {
	group, index, err := fs.inodeLocation(inode.Number)
	if err != nil {
		return err
	}
	desc, err := fs.group(group)
	if err != nil {
		return err
	}
	if desc.Flags&groupInodeUninit != 0 {
		return corrupt("freeing an inode in an uninitialized group")
	}
	bitmap, err := fs.stage(desc.InodeBitmap)
	if err != nil {
		return err
	}
	if !testBit(bitmap, uint64(index)) {
		return corrupt("freeing a free inode")
	}
	if desc.FreeInodes >= fs.sb.InodesPerGroup || (inode.IsDir() && desc.UsedDirs == 0) {
		return corrupt("group inode counts disagree with its bitmap")
	}
	clearBit(bitmap, uint64(index))
	desc.FreeInodes++
	if inode.IsDir() {
		desc.UsedDirs--
	}
	if err := fs.sealGroup(group, &desc); err != nil {
		return err
	}
	fs.txn.freeInodes++
	inode.Links = 0
	putLE32(inode.raw[0x14:], uint32(fs.now().Seconds))
	inode.dirty = true
	return nil
}

// verifyGroupCounts checks every initialized bitmap against its
// descriptor before a volume is opened for mutation: the free counts must
// equal the clear bits, padding bits must be set, protected metadata and
// group 0's reserved inodes must stay allocated, and no inode in the
// unused table tail may be in use. The allocators trust the counts, so a
// checksum-consistent image whose counts disagree is refused here rather
// than letting a count wrap. The metadata ranges are sorted once and
// swept alongside groups in block order.
func (fs *FS) verifyGroupCounts() error {
	ranges, err := fs.groupMetadataRanges()
	if err != nil {
		return err
	}
	sortBlocks(ranges)
	overhead := make([]byte, fs.blockSize)
	mi := 0
	for group := uint32(0); uint64(group) < fs.groups; group++ {
		start := fs.groupStart(group)
		end := start + fs.groupBlocks(group)
		for mi < len(ranges) {
			_, rangeEnd := fs.rangeBounds(ranges[mi])
			if rangeEnd > start {
				break
			}
			mi++
		}
		desc, err := fs.group(group)
		if err != nil {
			return err
		}
		if desc.Flags&groupBlockUninit == 0 {
			for index := range overhead {
				overhead[index] = 0
			}
			if fs.groupHasSuper(group) {
				first, last, ok := fs.baseMetaBounds(group)
				if !ok || last < first || last > end {
					return corrupt("backup superblock or descriptor table outside its group")
				}
				markGroupRun(overhead, start, end, first, last)
			}
			for index := mi; index < len(ranges); index++ {
				first, last := fs.rangeBounds(ranges[index])
				if first >= end {
					break
				}
				markGroupRun(overhead, start, end, first, last)
			}
			if err := fs.cache.withBlock(desc.BlockBitmap, func(bitmap []byte) error {
				count := fs.groupBlocks(group)
				if free := clearBits(bitmap, 0, count); free != uint64(desc.FreeBlocks) {
					return corrupt("group free block count disagrees with its bitmap")
				}
				if clearBits(bitmap, count, uint64(fs.blockSize)*8) != 0 {
					return corrupt("block bitmap padding bits clear")
				}
				for bit := uint64(0); bit < count; bit++ {
					if testBit(overhead, bit) && !testBit(bitmap, bit) {
						return corrupt("protected metadata block marked free")
					}
				}
				return nil
			}); err != nil {
				return err
			}
		}
		if desc.Flags&groupInodeUninit == 0 {
			if err := fs.cache.withBlock(desc.InodeBitmap, func(bitmap []byte) error {
				inodes := uint64(fs.sb.InodesPerGroup)
				if free := clearBits(bitmap, 0, inodes); free != uint64(desc.FreeInodes) {
					return corrupt("group free inode count disagrees with its bitmap")
				}
				if clearBits(bitmap, inodes, uint64(fs.blockSize)*8) != 0 {
					return corrupt("inode bitmap padding bits clear")
				}
				if group == 0 {
					reserved := uint64(fs.sb.FirstInode - 1)
					if reserved > inodes {
						reserved = inodes
					}
					for bit := uint64(0); bit < reserved; bit++ {
						if !testBit(bitmap, bit) {
							return corrupt("reserved inode marked free")
						}
					}
				}
				used := inodes - uint64(desc.ItableUnused)
				if clearBits(bitmap, used, inodes) != inodes-used {
					return corrupt("inode in use inside the unused table tail")
				}
				return nil
			}); err != nil {
				return err
			}
		} else if desc.FreeInodes != fs.sb.InodesPerGroup || desc.UsedDirs != 0 {
			return corrupt("uninitialized inode group with inodes in use")
		}
	}
	return nil
}

// clearBits counts the clear bits in [from, to).
func clearBits(bitmap []byte, from uint64, to uint64) uint64 {
	clear := uint64(0)
	for bit := from; bit < to; bit++ {
		if !testBit(bitmap, bit) {
			clear++
		}
	}
	return clear
}
