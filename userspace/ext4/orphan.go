package ext4

// Inodes whose cleanup spans transactions are recorded in the orphan file
// while it has a free slot, and in Linux's original orphan list otherwise:
// the superblock's s_last_orphan names the first inode of the classic list,
// and each listed inode's i_dtime names the next. An inode joins in the
// transaction that starts the work and leaves in the one that ends it:
//
//   - an inode whose last link is gone, until release frees it. While a
//     caller holds it open (Pin), it stays listed with no links and keeps
//     its blocks;
//   - a file being shrunk, until every block past its new size is free.
//
// A writable mount finishes each listed inode before it accepts requests:
// one with no links is released, any other is truncated to its size. Every
// entry is validated before the mount starts writing or clearing state.

// maxOrphanWalk bounds the list walk at mount; a longer list loops.
const maxOrphanWalk = 1 << 20

// orphanHead returns the first listed inode, or zero.
func (fs *FS) orphanHead() uint32 {
	if len(fs.orphans) == 0 {
		return 0
	}
	return fs.orphans[0]
}

func orphanIndex(list []uint32, number uint32) int {
	for index, listed := range list {
		if listed == number {
			return index
		}
	}
	return -1
}

// isOrphan reports whether inode number is on the committed or open list.
func (fs *FS) isOrphan(number uint32) bool {
	if orphanIndex(fs.orphanList(), number) >= 0 {
		return true
	}
	return fs.orphanFileSlot(number) >= 0
}

// orphanInode reads an allocated inode whether or not it has links.
func (fs *FS) orphanInode(number uint32) (*Inode, error) {
	// The orphan file is metadata for the cleanup structures, not a cleanup
	// target. Linux v6.12 rejects it in ext4_orphan_get because __ext4_iget
	// refuses s_orphan_file_inum without EXT4_IGET_SPECIAL. e2fsck tolerates
	// a linked regular reference and normalizes it; GoOS validates entries
	// before cleanup and rejects this self-reference with the other corrupt
	// orphan references.
	if fs.sb.Features.Compat&compatOrphanFile != 0 && number == fs.sb.OrphanFileInode {
		return nil, corrupt("orphan reference names the orphan file inode")
	}
	allocated, err := fs.inodeAllocated(number)
	if err != nil {
		return nil, err
	}
	if !allocated {
		return nil, corrupt("orphan list names a free inode")
	}
	inode, err := fs.readInode(number)
	if err != nil {
		return nil, err
	}
	if inode.Mode == 0 {
		return nil, corrupt("orphan list names an inode without a mode")
	}
	if err := fs.checkInode(inode); err != nil {
		return nil, err
	}
	return inode, nil
}

// addOrphan records inode in the orphan file at its lowest free slot, or at
// the head of the classic list when the file is full or absent. A classic
// entry takes the old head in i_dtime; the superblock and inode table blocks
// that stages are in the commit headroom. A file entry changes only its
// staged orphan block, whose credit the caller reserved before changing
// links or size; I/O and credit errors fail instead of falling back.
func (fs *FS) addOrphan(inode *Inode) error {
	if fs.isOrphan(inode.Number) {
		return nil
	}
	added, err := fs.addOrphanFile(inode)
	if err != nil {
		return err
	}
	if added {
		return nil
	}
	t := fs.txn
	next := uint32(0)
	if len(t.orphans) > 0 {
		next = t.orphans[0]
	}
	list := make([]uint32, 0, len(t.orphans)+1)
	list = append(list, inode.Number)
	t.orphans = append(list, t.orphans...)
	t.orphansEdited = true
	putLE32(inode.raw[0x14:], next)
	inode.dirty = true
	return nil
}

// removeOrphan takes inode off the orphan file or classic list. A classic
// entry points its predecessor (or the superblock) at its successor and
// clears i_dtime; an orphan file entry clears its slot and never changes
// the inode.
func (fs *FS) removeOrphan(inode *Inode) error {
	t := fs.txn
	at := orphanIndex(t.orphans, inode.Number)
	if at < 0 {
		_, err := fs.removeOrphanFile(inode)
		return err
	}
	next := uint32(0)
	if at+1 < len(t.orphans) {
		next = t.orphans[at+1]
	}
	if at > 0 {
		previous, err := fs.liveInode(t.orphans[at-1])
		if err != nil {
			return err
		}
		putLE32(previous.raw[0x14:], next)
		previous.dirty = true
	}
	list := make([]uint32, 0, len(t.orphans)-1)
	list = append(list, t.orphans[:at]...)
	t.orphans = append(list, t.orphans[at+1:]...)
	t.orphansEdited = true
	putLE32(inode.raw[0x14:], 0)
	inode.dirty = true
	return nil
}

// loadOrphans reads the on-disk list into FS.orphans.
func (fs *FS) loadOrphans() error {
	fs.orphans = nil
	seen := make(map[uint32]bool)
	for number := fs.sb.LastOrphan; number != 0; {
		if number > fs.sb.InodesCount || number < fs.sb.FirstInode || seen[number] || len(seen) >= maxOrphanWalk {
			return corrupt("orphan list is malformed")
		}
		seen[number] = true
		inode, err := fs.orphanInode(number)
		if err != nil {
			return err
		}
		// Validate every reference before the mount starts writing: cleanup
		// must not discover a bad entry after it has recorded recovery or
		// cleared the clean state. Only a linked regular file can be
		// truncated; an unlinked inode must be releasable.
		if inode.Links != 0 {
			if !inode.IsRegular() {
				return corrupt("orphan list names a linked non-file")
			}
			if err := fs.checkMutable(inode); err != nil {
				return err
			}
		} else if err := fs.checkReleasable(inode); err != nil {
			return err
		}
		fs.orphans = append(fs.orphans, number)
		number = le32(inode.raw, 0x14)
	}
	return nil
}

// cleanupOrphans finishes the work of every orphan: the classic list head
// first, then orphan file slots from the lowest up. Removing an entry clears
// it from the effective state, so a crash and the next mount resume at the
// remaining entries. The slot pass visits each slot once.
func (fs *FS) cleanupOrphans(report *Replay) error {
	for list := fs.orphanList(); len(list) > 0; list = fs.orphanList() {
		if err := fs.finishOrphan(list[0]); err != nil {
			return err
		}
		report.Orphans++
	}
	for slot := range fs.orphanSlots {
		number := fs.orphanFileValue(slot)
		if number == 0 {
			continue
		}
		if err := fs.finishOrphan(number); err != nil {
			return err
		}
		report.Orphans++
	}
	return nil
}

// finishOrphan completes one listed inode in its own transactions.
func (fs *FS) finishOrphan(number uint32) error {
	return fs.mutate(func() error {
		inode, err := fs.liveInode(number)
		if err != nil {
			return err
		}
		if err := fs.checkMutable(inode); err != nil {
			return err
		}
		if inode.Links == 0 {
			return fs.release(inode)
		}
		if !inode.IsRegular() {
			return corrupt("orphan list names a linked non-file")
		}
		return fs.trimTo(inode, inode.Size)
	})
}

// dropLastLink starts releasing an inode whose last link the running
// transaction removed. A pinned inode stays listed until Unpin.
func (fs *FS) dropLastLink(inode *Inode) error {
	if err := fs.addOrphan(inode); err != nil {
		return err
	}
	if fs.pins[inode.Number] > 0 {
		return nil
	}
	return fs.release(inode)
}

// Pin records that a caller holds inode open. An inode whose last link
// goes while it is pinned keeps its blocks until the last Unpin. Pins live
// in memory: after a crash the writable mount releases such inodes from
// the orphan list.
func (fs *FS) Pin(given *Inode) error {
	if !fs.mutable {
		return fail(KindReadOnly, "volume is not open for mutation")
	}
	inode, err := fs.Inode(given.Number)
	if err != nil {
		return err
	}
	if inode.Generation != given.Generation {
		return fail(KindStale, "inode generation changed")
	}
	if fs.pins == nil {
		fs.pins = make(map[uint32]uint32)
	}
	fs.pins[given.Number]++
	return nil
}

// Unpin drops one pin and releases the inode when it was the last one and
// the inode has no links left.
func (fs *FS) Unpin(given *Inode) error {
	if fs.pins[given.Number] == 0 {
		return fail(KindInvalid, "inode is not pinned")
	}
	fs.pins[given.Number]--
	if fs.pins[given.Number] > 0 {
		return nil
	}
	delete(fs.pins, given.Number)
	if !fs.isOrphan(given.Number) {
		return nil
	}
	return fs.mutate(func() error {
		inode, err := fs.liveInode(given.Number)
		if err != nil {
			return err
		}
		if inode.Generation != given.Generation || inode.Links != 0 {
			return nil
		}
		return fs.release(inode)
	})
}

// HeldInode returns inode number as Inode does, and also while it has lost
// its last link but a caller still pins it: such an inode stays readable and
// writable until the last Unpin.
func (fs *FS) HeldInode(number uint32) (*Inode, error) {
	if fs.pins[number] != 0 && fs.isOrphan(number) {
		return fs.orphanInode(number)
	}
	return fs.Inode(number)
}
