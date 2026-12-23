package ext4

import "bytes"

// xattrReserve bounds the metadata blocks one attribute mutation stages.
// A shared-block copy needs the block bitmap and descriptor (2), the zeroed
// replacement block (1) and the old block for its decremented refcount (1).
// The inode table block and superblock are added at fold under txnHeadroom.
const xattrReserve = 4

// xattrEntry is one attribute in planner order: suffix and value owned by
// the caller, index an on-disk ext4 attribute index.
type xattrEntry struct {
	index  uint8
	suffix []byte
	value  []byte
}

func round4(value int) int { return (value + 3) &^ 3 }

func sortXattrEntries(entries []xattrEntry) {
	for index := 1; index < len(entries); index++ {
		current := entries[index]
		at := index
		for at > 0 && compareXattrKey(entries[at-1].index, entries[at-1].suffix,
			current.index, current.suffix) > 0 {
			entries[at] = entries[at-1]
			at--
		}
		entries[at] = current
	}
}

// xattrPlan is the normalized placement of one full attribute set: the
// entries kept in the inode body and those spilling into the external block.
type xattrPlan struct {
	body  []xattrEntry
	block []xattrEntry
}

// planXattrLayout applies the deterministic placement rule: canonical sort,
// then choose the fullest reachable inode body cost that leaves the rest
// fitting one external block. Equal body costs prefer earlier canonical
// entries. Geometry is passed in so 1, 2 and 4 KiB layouts are checked by
// the same math; only 4 KiB volumes are writable in this milestone.
func planXattrLayout(entries []xattrEntry, blockSize, inodeSize, extraIsize int) (xattrPlan, error) {
	var plan xattrPlan
	if inodeSize < goodOldIsize || extraIsize < 0 || extraIsize&3 != 0 ||
		goodOldIsize+extraIsize > inodeSize || blockSize < xattrBlockHeader+4 {
		return plan, corrupt("attribute geometry invalid")
	}
	if len(entries) > 2*maxXattrEntries {
		return plan, fail(KindNoSpace, "too many attribute entries")
	}
	sorted := append([]xattrEntry(nil), entries...)
	sortXattrEntries(sorted)
	bodyBytes := inodeSize - goodOldIsize - extraIsize - 8
	if bodyBytes < 0 {
		bodyBytes = 0
	}
	blockBytes := blockSize - xattrBlockHeader - 4
	costs := make([]int, len(sorted))
	totalUnits := 0
	for index := range sorted {
		entry := &sorted[index]
		if entry.index == 0 {
			return xattrPlan{}, corrupt("attribute index zero")
		}
		if len(entry.suffix) > 0xff {
			return xattrPlan{}, fail(KindNameTooLong, "attribute suffix too long")
		}
		if len(entry.value) > MaxXattrValue {
			return xattrPlan{}, fail(KindInvalid, "attribute value above limit")
		}
		entryCost := xattrEntryHeader + round4(len(entry.suffix))
		valueCost := round4(len(entry.value))
		costs[index] = entryCost + valueCost
		totalUnits += costs[index] / 4
	}
	bodyUnits, blockUnits := bodyBytes/4, blockBytes/4
	bitCount := bodyUnits + 1
	words := (bitCount + 63) / 64
	rows := len(sorted) + 1
	reach := make([]uint64, rows*words)
	reach[len(sorted)*words] = 1
	for index := len(sorted) - 1; index >= 0; index-- {
		next := reach[(index+1)*words : (index+2)*words]
		current := reach[index*words : (index+1)*words]
		copy(current, next)
		shift := costs[index] / 4
		if shift > bodyUnits {
			continue
		}
		wordShift := shift / 64
		bitShift := uint(shift % 64)
		for word := 0; word < words; word++ {
			value := next[word]
			if value == 0 {
				continue
			}
			target := word + wordShift
			if target >= words {
				continue
			}
			current[target] |= value << bitShift
			if bitShift != 0 && target+1 < words {
				current[target+1] |= value >> (64 - bitShift)
			}
		}
	}
	lower := totalUnits - blockUnits
	if lower < 0 {
		lower = 0
	}
	upper := totalUnits
	if upper > bodyUnits {
		upper = bodyUnits
	}
	target := -1
	if lower <= upper {
		first := reach[0:words]
		for unit := upper; unit >= lower; unit-- {
			if first[unit/64]&(uint64(1)<<uint(unit%64)) != 0 {
				target = unit
				break
			}
		}
	}
	if target < 0 {
		return xattrPlan{}, fail(KindNoSpace, "attributes do not fit the attribute block")
	}
	body := make([]bool, len(sorted))
	remaining := target
	for index := range sorted {
		next := reach[(index+1)*words : (index+2)*words]
		shift := costs[index] / 4
		if shift <= remaining {
			after := remaining - shift
			if next[after/64]&(uint64(1)<<uint(after%64)) != 0 {
				body[index] = true
				remaining = after
				continue
			}
		}
		if next[remaining/64]&(uint64(1)<<uint(remaining%64)) == 0 {
			return xattrPlan{}, fail(KindInternal, "attribute layout reconstruction failed")
		}
	}
	if remaining != 0 {
		return xattrPlan{}, fail(KindInternal, "attribute layout reconstruction failed")
	}
	for index := range sorted {
		if body[index] {
			plan.body = append(plan.body, sorted[index])
		} else {
			plan.block = append(plan.block, sorted[index])
		}
	}
	if len(plan.body) > maxXattrEntries || len(plan.block) > maxXattrEntries {
		return xattrPlan{}, fail(KindNoSpace, "too many attribute entries")
	}
	return plan, nil
}

// xattrEntryHash is Linux's ext4_xattr_hash_entry: name bytes shifted by 5
// and xored, then little-endian zero-padded value words shifted by 16.
func xattrEntryHash(name []byte, value []byte) uint32 {
	var hash uint32
	for _, char := range name {
		hash = (hash << 5) ^ (hash >> 27) ^ uint32(char)
	}
	for at := 0; at < len(value); at += 4 {
		word := uint32(value[at])
		if at+1 < len(value) {
			word |= uint32(value[at+1]) << 8
		}
		if at+2 < len(value) {
			word |= uint32(value[at+2]) << 16
		}
		if at+3 < len(value) {
			word |= uint32(value[at+3]) << 24
		}
		hash = (hash << 16) ^ (hash >> 16) ^ word
	}
	return hash
}

// xattrEntryHashSigned is the legacy signed-char variant of the entry hash.
// Old writers folded name bytes through a signed char before widening them;
// value words are unchanged.
func xattrEntryHashSigned(name []byte, value []byte) uint32 {
	var hash uint32
	for _, char := range name {
		hash = (hash << 5) ^ (hash >> 27) ^ uint32(int32(int8(char)))
	}
	for at := 0; at < len(value); at += 4 {
		word := uint32(value[at])
		if at+1 < len(value) {
			word |= uint32(value[at+1]) << 8
		}
		if at+2 < len(value) {
			word |= uint32(value[at+2]) << 16
		}
		if at+3 < len(value) {
			word |= uint32(value[at+3]) << 24
		}
		hash = (hash << 16) ^ (hash >> 16) ^ word
	}
	return hash
}

// xattrBlockHash is Linux's ext4_xattr_rehash over entry hashes.
func xattrBlockHash(hashes []uint32) uint32 {
	var hash uint32
	for _, entryHash := range hashes {
		if entryHash == 0 {
			return 0
		}
		hash = (hash << 16) ^ (hash >> 16) ^ entryHash
	}
	return hash
}

// writeXattrBlock fills a whole block buffer with one external attribute
// block. Values are packed downward from the end, entries upward from the
// header, and every byte between and after is zero.
func writeXattrBlock(fs *FS, block uint64, data []byte, entries []xattrEntry, refs uint32) error {
	if len(data) != int(fs.blockSize) {
		return fail(KindInternal, "attribute block buffer size")
	}
	if refs == 0 {
		return fail(KindInternal, "attribute block without a reference")
	}
	for index := range data {
		data[index] = 0
	}
	putLE32(data[0:], xattrMagic)
	putLE32(data[4:], refs)
	putLE32(data[8:], 1)
	offset := xattrBlockHeader
	valueOff := len(data)
	hashes := make([]uint32, 0, len(entries))
	for index := range entries {
		entry := &entries[index]
		nameLen := len(entry.suffix)
		if nameLen > 0xff {
			return fail(KindNameTooLong, "attribute suffix too long")
		}
		entryCost := xattrEntryHeader + round4(nameLen)
		valueCost := round4(len(entry.value))
		if offset+entryCost > len(data) {
			return fail(KindInternal, "attribute entries exceed the block")
		}
		data[offset] = byte(nameLen)
		data[offset+1] = entry.index
		putLE32(data[offset+4:], 0)
		putLE32(data[offset+8:], uint32(len(entry.value)))
		copy(data[offset+xattrEntryHeader:offset+xattrEntryHeader+nameLen], entry.suffix)
		hash := xattrEntryHash(entry.suffix, entry.value)
		putLE32(data[offset+12:], hash)
		hashes = append(hashes, hash)
		var valueOffset uint16
		if len(entry.value) > 0 {
			if valueOff-valueCost < 0 {
				return fail(KindInternal, "attribute values exceed the block")
			}
			valueOff -= valueCost
			copy(data[valueOff:], entry.value)
			valueOffset = uint16(valueOff)
		}
		putLE16(data[offset+2:], valueOffset)
		offset += entryCost
	}
	if offset+4 > len(data) || valueOff < offset+4 {
		return fail(KindInternal, "attribute block layout overflow")
	}
	putLE32(data[0x0c:], xattrBlockHash(hashes))
	if fs.sb.HasMetadataCsum() {
		putLE32(data[0x10:], fs.xattrBlockChecksum(block, data))
	}
	return nil
}

// writeXattrBody writes the normalized attributes into the inode's raw
// bytes. An empty set clears the magic and the whole attribute area.
func writeXattrBody(inode *Inode, entries []xattrEntry, hadBody bool) error {
	if len(entries) == 0 && !hadBody {
		return nil
	}
	start := goodOldIsize + int(inode.ExtraIsize)
	if start > len(inode.raw) || start < goodOldIsize {
		return corrupt("inode attribute area outside the inode")
	}
	for index := start; index < len(inode.raw); index++ {
		inode.raw[index] = 0
	}
	if len(entries) == 0 {
		return nil
	}
	if start+4 > len(inode.raw) {
		return fail(KindInternal, "inode has no room for attributes")
	}
	putLE32(inode.raw[start:], xattrMagic)
	base := inode.raw[start+4:]
	offset := 0
	valueOff := len(base)
	for index := range entries {
		entry := &entries[index]
		nameLen := len(entry.suffix)
		if nameLen > 0xff {
			return fail(KindNameTooLong, "attribute suffix too long")
		}
		entryCost := xattrEntryHeader + round4(nameLen)
		valueCost := round4(len(entry.value))
		if offset+entryCost > len(base) {
			return fail(KindInternal, "attribute entries exceed the inode")
		}
		base[offset] = byte(nameLen)
		base[offset+1] = entry.index
		putLE32(base[offset+4:], 0)
		putLE32(base[offset+8:], uint32(len(entry.value)))
		putLE32(base[offset+12:], 0)
		copy(base[offset+xattrEntryHeader:offset+xattrEntryHeader+nameLen], entry.suffix)
		var valueOffset uint16
		if len(entry.value) > 0 {
			if valueOff-valueCost < 0 {
				return fail(KindInternal, "attribute values exceed the inode")
			}
			valueOff -= valueCost
			copy(base[valueOff:], entry.value)
			valueOffset = uint16(valueOff)
		}
		putLE16(base[offset+2:], valueOffset)
		offset += entryCost
	}
	if offset+4 > len(base) || valueOff < offset+4 {
		return fail(KindInternal, "attribute body layout overflow")
	}
	return nil
}

// sameXattrRecords reports whether the old decoded entries hold the same
// attributes in canonical order as entries.
func sameXattrRecords(records []xattrRecord, entries []xattrEntry) bool {
	if len(records) != len(entries) {
		return false
	}
	sorted := append([]xattrRecord(nil), records...)
	for index := 1; index < len(sorted); index++ {
		current := sorted[index]
		at := index
		for at > 0 && compareXattrKey(sorted[at-1].index, sorted[at-1].suffix,
			current.index, current.suffix) > 0 {
			sorted[at] = sorted[at-1]
			at--
		}
		sorted[at] = current
	}
	for index := range sorted {
		record := &sorted[index]
		entry := &entries[index]
		if record.inodeValue != 0 || record.index != entry.index ||
			!bytes.Equal(record.suffix, entry.suffix) || !bytes.Equal(record.value, entry.value) {
			return false
		}
	}
	return true
}

// xattrEntriesFromState merges body and block entries for the planner. It
// reports whether any value lives in an ea_inode; such inodes are refused
// for mutation, never rewritten.
func xattrEntriesFromState(state *xattrState) ([]xattrEntry, bool) {
	entries := make([]xattrEntry, 0, len(state.body)+len(state.block.entries))
	hasEAInode := false
	add := func(records []xattrRecord) {
		for index := range records {
			record := &records[index]
			if record.inodeValue != 0 {
				hasEAInode = true
			}
			entries = append(entries, xattrEntry{index: record.index, suffix: record.suffix, value: record.value})
		}
	}
	add(state.body)
	add(state.block.entries)
	return entries, hasEAInode
}

// stageOldXattrBlock stages an existing attribute block and rechecks its
// header and reference count before the operation relies on them.
func (fs *FS) stageOldXattrBlock(block uint64, wantRefs uint32) ([]byte, error) {
	data, err := fs.stage(block)
	if err != nil {
		return nil, err
	}
	if le32(data, 0) != xattrMagic || le32(data, 8) != 1 {
		return nil, corrupt("attribute block header invalid")
	}
	refs := le32(data, 4)
	if refs == 0 || refs != wantRefs {
		return nil, corrupt("attribute block refcount changed")
	}
	if fs.sb.HasMetadataCsum() && fs.xattrBlockChecksum(block, data) != le32(data, 0x10) {
		return nil, corrupt("attribute block checksum mismatch")
	}
	return data, nil
}

// applyXattrMutation plans and stages one complete attribute change. All
// failure-prone work (planning, reservation, allocation and block staging)
// happens before any inode field, ctime or dirty bit is changed.
func (fs *FS) applyXattrMutation(inode *Inode, state *xattrState, next []xattrEntry) error {
	plan, err := planXattrLayout(next, int(fs.blockSize), int(fs.sb.InodeSize), int(inode.ExtraIsize))
	if err != nil {
		return err
	}
	oldBlock := state.block.block
	oldRefs := state.block.refs
	newBlockEntries := plan.block
	perBlock := uint64(fs.blockSize / 512)
	oldHasBody := state.bodyPresent
	newHasBody := len(plan.body) > 0
	bodyChanged := oldHasBody != newHasBody || !sameXattrRecords(state.body, plan.body)
	if _, err := fs.reserve(xattrReserve, 0); err != nil {
		return err
	}
	if oldBlock != 0 {
		switch {
		case len(newBlockEntries) == 0:
			if inode.Blocks512 < perBlock {
				return corrupt("attribute block accounting underflow")
			}
			if oldRefs > 1 {
				data, err := fs.stageOldXattrBlock(oldBlock, oldRefs)
				if err != nil {
					return err
				}
				putLE32(data[4:], oldRefs-1)
				if fs.sb.HasMetadataCsum() {
					putLE32(data[0x10:], fs.xattrBlockChecksum(oldBlock, data))
				}
			} else if err := fs.freeBlocks(oldBlock, 1); err != nil {
				return err
			}
			inode.FileACL = 0
			inode.Blocks512 -= perBlock
		case sameXattrRecords(state.block.entries, newBlockEntries):
			// The external block already holds exactly the planned entries:
			// keep its block number, reference count and contents untouched.
		case oldRefs == 1:
			data, err := fs.stageOldXattrBlock(oldBlock, 1)
			if err != nil {
				return err
			}
			if err := writeXattrBlock(fs, oldBlock, data, newBlockEntries, 1); err != nil {
				return err
			}
		default:
			// A shared block is never edited: copy the new attribute set
			// into a fresh block and only drop the old block's reference.
			newBlock, _, err := fs.allocBlocks(fs.inodeGoal(inode), 1)
			if err != nil {
				return err
			}
			if newBlock == 0 || newBlock == oldBlock {
				return corrupt("attribute block allocation returned the old block")
			}
			fresh, err := fs.stageZero(newBlock, true)
			if err != nil {
				return err
			}
			if err := writeXattrBlock(fs, newBlock, fresh, newBlockEntries, 1); err != nil {
				return err
			}
			oldData, err := fs.stageOldXattrBlock(oldBlock, oldRefs)
			if err != nil {
				return err
			}
			putLE32(oldData[4:], oldRefs-1)
			if fs.sb.HasMetadataCsum() {
				putLE32(oldData[0x10:], fs.xattrBlockChecksum(oldBlock, oldData))
			}
			inode.FileACL = newBlock
		}
	} else if len(newBlockEntries) > 0 {
		newBlock, _, err := fs.allocBlocks(fs.inodeGoal(inode), 1)
		if err != nil {
			return err
		}
		if newBlock == 0 {
			return corrupt("attribute block allocation returned block zero")
		}
		fresh, err := fs.stageZero(newBlock, true)
		if err != nil {
			return err
		}
		if err := writeXattrBlock(fs, newBlock, fresh, newBlockEntries, 1); err != nil {
			return err
		}
		inode.FileACL = newBlock
		inode.Blocks512 += perBlock
	}
	if bodyChanged {
		if err := writeXattrBody(inode, plan.body, oldHasBody); err != nil {
			return err
		}
	}
	fs.touch(inode, "c")
	return nil
}

// XattrSet sets or replaces one attribute. Unknown flag bits are KindInvalid;
// both defined flags apply Linux's existence checks (Create wins on an
// existing name, Replace reports NoAttr on a missing one). Same-value sets
// are successful no-ops without a change time, dirty inode or pending
// transaction; Create on an existing name is KindExists even then.
func (fs *FS) XattrSet(given *Inode, name XattrName, value []byte, flags XattrFlags) error {
	if err := checkXattrName(name); err != nil {
		return err
	}
	if flags&^(XattrCreate|XattrReplace) != 0 {
		return fail(KindInvalid, "invalid attribute flags")
	}
	if len(value) > MaxXattrValue {
		return fail(KindInvalid, "attribute value above limit")
	}
	err := fs.mutate(func() error {
		inode, err := fs.liveMatch(given)
		if err != nil {
			return err
		}
		if fs.sb.Features.Compat&compatExtAttr == 0 {
			return fail(KindUnsupported, "extended attributes are not supported by this volume")
		}
		if err := fs.checkMutable(inode); err != nil {
			return err
		}
		state, err := fs.decodeXattrs(inode)
		if err != nil {
			return err
		}
		existing := fs.findXattrRecord(&state, name)
		if existing != nil && flags&XattrCreate != 0 {
			return fail(KindExists, "attribute exists")
		}
		if existing == nil && flags&XattrReplace != 0 {
			return fail(KindNoAttr, "attribute not found")
		}
		if existing != nil && existing.inodeValue == 0 && bytes.Equal(existing.value, value) {
			return attributesUnchanged{}
		}
		entries, hasEAInode := xattrEntriesFromState(&state)
		if hasEAInode {
			return fail(KindUnsupported, "inode holds attribute values in inodes")
		}
		next := make([]xattrEntry, 0, len(entries)+1)
		replaced := false
		for index := range entries {
			entry := entries[index]
			if entry.index == name.Index && bytes.Equal(entry.suffix, name.Suffix) {
				entry.value = append([]byte(nil), value...)
				replaced = true
			}
			next = append(next, entry)
		}
		if !replaced {
			next = append(next, xattrEntry{
				index:  name.Index,
				suffix: append([]byte(nil), name.Suffix...),
				value:  append([]byte(nil), value...),
			})
		}
		return fs.applyXattrMutation(inode, &state, next)
	})
	if _, unchanged := err.(attributesUnchanged); unchanged {
		return nil
	}
	return err
}

// XattrRemove removes one attribute. A missing attribute is KindNoAttr.
func (fs *FS) XattrRemove(given *Inode, name XattrName) error {
	if err := checkXattrName(name); err != nil {
		return err
	}
	return fs.mutate(func() error {
		inode, err := fs.liveMatch(given)
		if err != nil {
			return err
		}
		if fs.sb.Features.Compat&compatExtAttr == 0 {
			return fail(KindUnsupported, "extended attributes are not supported by this volume")
		}
		if err := fs.checkMutable(inode); err != nil {
			return err
		}
		state, err := fs.decodeXattrs(inode)
		if err != nil {
			return err
		}
		if fs.findXattrRecord(&state, name) == nil {
			return fail(KindNoAttr, "attribute not found")
		}
		entries, hasEAInode := xattrEntriesFromState(&state)
		if hasEAInode {
			return fail(KindUnsupported, "inode holds attribute values in inodes")
		}
		next := make([]xattrEntry, 0, len(entries)-1)
		for index := range entries {
			entry := entries[index]
			if entry.index == name.Index && bytes.Equal(entry.suffix, name.Suffix) {
				continue
			}
			next = append(next, entry)
		}
		return fs.applyXattrMutation(inode, &state, next)
	})
}
