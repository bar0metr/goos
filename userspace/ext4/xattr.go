package ext4

import "bytes"

const (
	xattrMagic       = 0xEA020000
	xattrBlockHeader = 32
	xattrEntryHeader = 16
	// maxXattrEntries bounds one attribute area; a 4 KiB block holds at
	// most 4096/16 entries, and Linux writes at most one block per inode.
	maxXattrEntries = 256
)

// Bounds of the ext4 extended attribute API. Linux's XATTR_NAME_MAX,
// XATTR_SIZE_MAX and XATTR_LIST_MAX are the same values.
const (
	MaxXattrName  = 255
	MaxXattrValue = 1 << 16
	MaxXattrList  = 1 << 16
)

// XattrIndex is the ext4 on-disk attribute name index.
type XattrIndex uint8

// The indexes this implementation can address by name. Others are valid on
// disk and preserved, but never decoded into a value or rewritten.
const (
	xattrIndexUser       XattrIndex = 1
	xattrIndexACLAccess  XattrIndex = 2
	xattrIndexACLDefault XattrIndex = 3
	xattrIndexTrusted    XattrIndex = 4
	xattrIndexSecurity   XattrIndex = 6
	xattrIndexSystem     XattrIndex = 7
	xattrIndexRichACL    XattrIndex = 8
)

// XattrName is one attribute name split into its on-disk index and the
// suffix after the namespace prefix. Suffix is an owned copy.
type XattrName struct {
	Index  uint8
	Suffix []byte
}

// XattrFlags carries the create and replace conditions of one set.
type XattrFlags uint8

const (
	XattrCreate  XattrFlags = 1
	XattrReplace XattrFlags = 2
)

var xattrPrefixes = [...]string{
	1: "user.",
	2: "system.posix_acl_access",
	3: "system.posix_acl_default",
	4: "trusted.",
	6: "security.",
	7: "system.",
	8: "system.richacl",
}

// xattrPrefixOf returns the full-name prefix of an addressable index.
func xattrPrefixOf(index uint8) (string, bool) {
	if index == 0 || int(index) >= len(xattrPrefixes) || xattrPrefixes[index] == "" {
		return "", false
	}
	return xattrPrefixes[index], true
}

// ParseXattrName splits a full Linux attribute name into its ext4 index and
// suffix. The ACL and richacl names are exact matches with an empty suffix.
func ParseXattrName(full []byte) (XattrName, error) {
	if len(full) > MaxXattrName {
		return XattrName{}, fail(KindNameTooLong, "attribute name too long")
	}
	if bytes.IndexByte(full, 0) >= 0 {
		return XattrName{}, fail(KindInvalid, "attribute name holds NUL")
	}
	if bytes.Equal(full, []byte("system.posix_acl_access")) {
		return XattrName{Index: uint8(xattrIndexACLAccess)}, nil
	}
	if bytes.Equal(full, []byte("system.posix_acl_default")) {
		return XattrName{Index: uint8(xattrIndexACLDefault)}, nil
	}
	if bytes.Equal(full, []byte("system.richacl")) {
		return XattrName{Index: uint8(xattrIndexRichACL)}, nil
	}
	for _, entry := range []struct {
		prefix string
		index  uint8
	}{
		{"user.", uint8(xattrIndexUser)},
		{"trusted.", uint8(xattrIndexTrusted)},
		{"security.", uint8(xattrIndexSecurity)},
		{"system.", uint8(xattrIndexSystem)},
	} {
		if len(full) == len(entry.prefix) {
			if bytes.Equal(full, []byte(entry.prefix)) {
				return XattrName{}, fail(KindInvalid, "empty attribute suffix")
			}
			continue
		}
		if len(full) > len(entry.prefix) && bytes.Equal(full[:len(entry.prefix)], []byte(entry.prefix)) {
			return XattrName{Index: entry.index, Suffix: append([]byte(nil), full[len(entry.prefix):]...)}, nil
		}
	}
	return XattrName{}, fail(KindUnsupported, "unknown attribute prefix")
}

// checkXattrName refuses names the API cannot address: unknown indexes,
// malformed suffixes and suffixes that do not fit the Linux name bound.
func checkXattrName(name XattrName) error {
	prefix, known := xattrPrefixOf(name.Index)
	if !known {
		return fail(KindUnsupported, "unknown attribute index")
	}
	suffix := name.Suffix
	if len(suffix) > 0xff {
		return fail(KindNameTooLong, "attribute suffix too long")
	}
	if bytes.IndexByte(suffix, 0) >= 0 {
		return fail(KindInvalid, "attribute suffix holds NUL")
	}
	switch XattrIndex(name.Index) {
	case xattrIndexACLAccess, xattrIndexACLDefault, xattrIndexRichACL:
		if len(suffix) != 0 {
			return fail(KindInvalid, "ACL attribute name has a suffix")
		}
	default:
		if len(suffix) == 0 {
			return fail(KindInvalid, "empty attribute suffix")
		}
		if len(prefix)+len(suffix) > MaxXattrName {
			return fail(KindNameTooLong, "attribute name too long")
		}
	}
	return nil
}

// compareXattrKey orders attribute entries the way Linux's sorted xattr
// blocks are searched: index, then name length, then name bytes. An inode
// body is not required to be sorted, but our normalized planner keeps both
// areas in this order.
func compareXattrKey(aIndex uint8, aSuffix []byte, bIndex uint8, bSuffix []byte) int {
	if aIndex != bIndex {
		if aIndex < bIndex {
			return -1
		}
		return 1
	}
	if len(aSuffix) != len(bSuffix) {
		if len(aSuffix) < len(bSuffix) {
			return -1
		}
		return 1
	}
	return bytes.Compare(aSuffix, bSuffix)
}

// Xattr is one extended attribute: its full name (prefix included) and
// value, both copied out of the volume.
type Xattr struct {
	Name  []byte
	Value []byte
	// InodeValue is set when the value lives in a separate inode
	// (ea_inode); Value is then empty.
	InodeValue uint32
}

// Xattrs returns the attributes of inode, in-inode ones first. Unknown name
// prefixes are refused rather than dropped, so a caller that rewrites the
// set never loses one silently.
func (fs *FS) Xattrs(inode *Inode) ([]Xattr, error) {
	if fs.sb.Features.Compat&compatExtAttr == 0 {
		return nil, nil
	}
	state, err := fs.decodeXattrs(inode)
	if err != nil {
		return nil, err
	}
	var out []Xattr
	add := func(record *xattrRecord) error {
		prefix, known := xattrPrefixOf(record.index)
		if !known {
			return fail(KindUnsupported, "attribute name prefix unknown")
		}
		name := make([]byte, 0, len(prefix)+len(record.suffix))
		name = append(name, prefix...)
		name = append(name, record.suffix...)
		attr := Xattr{Name: name, InodeValue: record.inodeValue}
		if record.inodeValue == 0 {
			attr.Value = append([]byte(nil), record.value...)
		}
		out = append(out, attr)
		return nil
	}
	for index := range state.body {
		if err := add(&state.body[index]); err != nil {
			return nil, err
		}
	}
	for index := range state.block.entries {
		if err := add(&state.block.entries[index]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// xattrWhere names the area an attribute entry was decoded from.
type xattrWhere uint8

const (
	xattrWhereInode xattrWhere = iota
	xattrWhereBlock
)

// xattrRecord is one normalized attribute entry: suffix and value are owned
// copies, hash is the stored e_hash and inodeValue the ea_inode number.
type xattrRecord struct {
	index      uint8
	suffix     []byte
	value      []byte
	inodeValue uint32
	hash       uint32
	where      xattrWhere
}

type xattrBlockState struct {
	block      uint64
	refs       uint32
	headerHash uint32
	entries    []xattrRecord
}

// xattrState is the normalized content of one inode's body and external
// attribute block.
type xattrState struct {
	bodyPresent bool
	body        []xattrRecord
	block       xattrBlockState
}

// decodeXattrs reads and validates the inode body and external block of
// inode. It accepts unknown valid indexes and ea_inode entries without
// interpreting their values; callers decide whether they can serve them.
func (fs *FS) decodeXattrs(inode *Inode) (xattrState, error) {
	var state xattrState
	start := goodOldIsize + int(inode.ExtraIsize)
	if len(inode.raw) > goodOldIsize && start+4 <= len(inode.raw) && le32(inode.raw, start) == xattrMagic {
		state.bodyPresent = true
		area := inode.raw[start+4:]
		records, err := parseXattrEntries(area, area, 0, xattrWhereInode)
		if err != nil {
			return state, err
		}
		if err := validateXattrRecords(records, xattrWhereInode); err != nil {
			return xattrState{}, err
		}
		state.body = records
	}
	if inode.FileACL != 0 {
		if inode.FileACL <= uint64(fs.sb.FirstDataBlock) || inode.FileACL >= fs.sb.BlocksCount {
			return xattrState{}, corrupt("attribute block outside the volume")
		}
		data, unlock, err := fs.cache.get(inode.FileACL)
		if err != nil {
			return xattrState{}, err
		}
		refs, headerHash, records, err := fs.decodeXattrBlock(inode.FileACL, data)
		unlock()
		if err != nil {
			return xattrState{}, err
		}
		state.block = xattrBlockState{block: inode.FileACL, refs: refs, headerHash: headerHash, entries: records}
	}
	seen := make(map[string]bool, len(state.body)+len(state.block.entries))
	check := func(records []xattrRecord) error {
		for index := range records {
			record := &records[index]
			key := string([]byte{record.index}) + string(record.suffix)
			if seen[key] {
				return corrupt("duplicate attribute name")
			}
			seen[key] = true
		}
		return nil
	}
	if err := check(state.body); err != nil {
		return xattrState{}, err
	}
	if err := check(state.block.entries); err != nil {
		return xattrState{}, err
	}
	return state, nil
}

// decodeXattrBlock validates one external attribute block and returns its
// reference count, header hash and normalized entries.
func (fs *FS) decodeXattrBlock(block uint64, data []byte) (uint32, uint32, []xattrRecord, error) {
	if len(data) < xattrBlockHeader || len(data) != int(fs.blockSize) {
		return 0, 0, nil, corrupt("attribute block size invalid")
	}
	if le32(data, 0) != xattrMagic || le32(data, 8) != 1 {
		return 0, 0, nil, corrupt("attribute block header invalid")
	}
	refs := le32(data, 4)
	if refs == 0 {
		return 0, 0, nil, corrupt("attribute block refcount zero")
	}
	if fs.sb.HasMetadataCsum() && fs.xattrBlockChecksum(block, data) != le32(data, 0x10) {
		return 0, 0, nil, corrupt("attribute block checksum mismatch")
	}
	records, err := parseXattrEntries(data[xattrBlockHeader:], data, xattrBlockHeader, xattrWhereBlock)
	if err != nil {
		return 0, 0, nil, err
	}
	if err := validateXattrRecords(records, xattrWhereBlock); err != nil {
		return 0, 0, nil, err
	}
	headerHash := le32(data, 0x0c)
	hashes := make([]uint32, len(records))
	for index := range records {
		hashes[index] = records[index].hash
	}
	if headerHash != 0 && headerHash != xattrBlockHash(hashes) {
		return 0, 0, nil, corrupt("attribute block hash mismatch")
	}
	return refs, headerHash, records, nil
}

// validateXattrRecords applies the on-disk entry rules shared by every read
// and mutation path. External entries are strictly sorted by key and carry
// the unsigned or legacy signed hash, except ea_inode entries whose hash is
// not computed. Body entries may be unsorted and must leave e_hash zero
// unless the value lives in an inode.
func validateXattrRecords(records []xattrRecord, where xattrWhere) error {
	if where == xattrWhereBlock {
		for index := 1; index < len(records); index++ {
			previous, current := &records[index-1], &records[index]
			if compareXattrKey(previous.index, previous.suffix, current.index, current.suffix) >= 0 {
				return corrupt("attribute block entries out of order")
			}
		}
	}
	for index := range records {
		record := &records[index]
		if record.inodeValue != 0 {
			continue
		}
		if where == xattrWhereInode {
			if record.hash != 0 {
				return corrupt("inode attribute entry hash nonzero")
			}
			continue
		}
		unsigned := xattrEntryHash(record.suffix, record.value)
		signed := xattrEntryHashSigned(record.suffix, record.value)
		if record.hash == 0 {
			if unsigned != 0 && signed != 0 {
				return corrupt("attribute block entry hash zero")
			}
			continue
		}
		if record.hash != unsigned && record.hash != signed {
			return corrupt("attribute block entry hash mismatch")
		}
	}
	return nil
}

// parseXattrEntries decodes one entry area. entries starts at entryStart
// bytes into base; value offsets count from base and the name list ends
// with a four-byte zero terminator.
func parseXattrEntries(entries []byte, base []byte, entryStart int, where xattrWhere) ([]xattrRecord, error) {
	if entryStart < 0 || len(entries) > len(base) || len(base)-len(entries) != entryStart {
		return nil, corrupt("attribute area bounds invalid")
	}
	type rawEntry struct {
		record      xattrRecord
		valueOffset int
		valueSize   int
	}
	var raw []rawEntry
	offset := 0
	entriesEnd := 0
	for {
		if offset+4 > len(entries) {
			return nil, corrupt("attribute list not terminated")
		}
		if le32(entries, offset) == 0 {
			entriesEnd = entryStart + offset + 4
			break
		}
		if len(raw) >= maxXattrEntries {
			return nil, corrupt("too many attribute entries")
		}
		if offset+xattrEntryHeader > len(entries) {
			return nil, corrupt("attribute entry truncated")
		}
		nameLen := int(entries[offset])
		index := entries[offset+1]
		valueOffset := int(le16(entries, offset+2))
		valueInode := le32(entries, offset+4)
		valueSize := le32(entries, offset+8)
		entryCost := xattrEntryHeader + round4(nameLen)
		if offset+entryCost > len(entries) {
			return nil, corrupt("attribute name truncated")
		}
		if index == 0 {
			return nil, corrupt("attribute index zero")
		}
		isACL := index == uint8(xattrIndexACLAccess) ||
			index == uint8(xattrIndexACLDefault) || index == uint8(xattrIndexRichACL)
		if isACL {
			if nameLen != 0 {
				return nil, corrupt("ACL attribute name has a suffix")
			}
		} else if nameLen == 0 {
			return nil, corrupt("empty attribute name for non-ACL index")
		}
		suffix := entries[offset+xattrEntryHeader : offset+xattrEntryHeader+nameLen]
		if bytes.IndexByte(suffix, 0) >= 0 {
			return nil, corrupt("attribute name holds NUL")
		}
		if valueSize > MaxXattrValue {
			return nil, corrupt("attribute value size above limit")
		}
		raw = append(raw, rawEntry{
			record: xattrRecord{
				index:      index,
				suffix:     append([]byte(nil), suffix...),
				inodeValue: valueInode,
				hash:       le32(entries, offset+12),
				where:      where,
			},
			valueOffset: valueOffset,
			valueSize:   int(valueSize),
		})
		offset += entryCost
	}
	type span struct{ start, end int }
	var spans []span
	out := make([]xattrRecord, 0, len(raw))
	for index := range raw {
		item := &raw[index]
		record := item.record
		if record.inodeValue == 0 && item.valueSize > 0 {
			padded := round4(item.valueSize)
			if item.valueOffset < entriesEnd || item.valueOffset > len(base) ||
				item.valueSize > len(base)-item.valueOffset || padded > len(base)-item.valueOffset {
				return nil, corrupt("attribute value outside its area")
			}
			start := item.valueOffset
			end := start + padded
			for _, previous := range spans {
				if start < previous.end && previous.start < end {
					return nil, corrupt("attribute values overlap")
				}
			}
			spans = append(spans, span{start: start, end: end})
			record.value = append([]byte(nil), base[start:start+item.valueSize]...)
		}
		out = append(out, record)
	}
	return out, nil
}

// XattrList returns every decodable attribute name, including unknown valid
// indexes, in canonical (index, suffix) order. Suffixes are owned copies.
func (fs *FS) XattrList(inode *Inode) ([]XattrName, error) {
	if fs.sb.Features.Compat&compatExtAttr == 0 {
		return nil, nil
	}
	state, err := fs.decodeXattrs(inode)
	if err != nil {
		return nil, err
	}
	names := make([]XattrName, 0, len(state.body)+len(state.block.entries))
	add := func(records []xattrRecord) {
		for index := range records {
			record := &records[index]
			names = append(names, XattrName{Index: record.index, Suffix: append([]byte(nil), record.suffix...)})
		}
	}
	add(state.body)
	add(state.block.entries)
	// Insertion sort keeps TinyGo builds free of reflection.
	for index := 1; index < len(names); index++ {
		current := names[index]
		at := index
		for at > 0 && compareXattrKey(names[at-1].Index, names[at-1].Suffix, current.Index, current.Suffix) > 0 {
			names[at] = names[at-1]
			at--
		}
		names[at] = current
	}
	return names, nil
}

// findXattrRecord returns the attribute matching name, if any.
func (fs *FS) findXattrRecord(state *xattrState, name XattrName) *xattrRecord {
	match := func(records []xattrRecord) *xattrRecord {
		for index := range records {
			record := &records[index]
			if record.index == name.Index && bytes.Equal(record.suffix, name.Suffix) {
				return record
			}
		}
		return nil
	}
	if record := match(state.body); record != nil {
		return record
	}
	return match(state.block.entries)
}

// XattrGet returns a copy of the value of one attribute. A missing
// attribute is KindNoAttr; a value kept in an ea_inode is KindUnsupported.
func (fs *FS) XattrGet(inode *Inode, name XattrName) ([]byte, error) {
	if err := checkXattrName(name); err != nil {
		return nil, err
	}
	if fs.sb.Features.Compat&compatExtAttr == 0 {
		return nil, fail(KindNoAttr, "attribute not found")
	}
	state, err := fs.decodeXattrs(inode)
	if err != nil {
		return nil, err
	}
	record := fs.findXattrRecord(&state, name)
	if record == nil {
		return nil, fail(KindNoAttr, "attribute not found")
	}
	if record.inodeValue != 0 {
		return nil, fail(KindUnsupported, "attribute value stored in an inode")
	}
	return append([]byte(nil), record.value...), nil
}

// xattrBlockChecksum is the CRC32C an attribute block should carry: the
// filesystem seed, the block number, and the block with its checksum field
// zeroed.
func (fs *FS) xattrBlockChecksum(block uint64, data []byte) uint32 {
	var number [8]byte
	putLE32(number[:4], uint32(block))
	putLE32(number[4:], uint32(block>>32))
	crc := crc32c(fs.seed, number[:])
	crc = crc32c(crc, data[:0x10])
	crc = crc32cZeros(crc, 4)
	return crc32c(crc, data[0x14:])
}

// verifyXattrs is the strict checker used by verifyVolume: decodeXattrs
// validates body and block hashes and the block's canonical order, and an
// external block must carry at least one entry.
func (fs *FS) verifyXattrs(inode *Inode) error {
	state, err := fs.decodeXattrs(inode)
	if err != nil {
		return err
	}
	if state.block.block != 0 && len(state.block.entries) == 0 {
		return corrupt("attribute block has no entries")
	}
	return nil
}

// dropXattrBlock releases an inode's reference to its attribute block,
// freeing the block with its last reference. Attribute blocks are shared
// between inodes with equal attribute sets.
func (fs *FS) dropXattrBlock(inode *Inode) error {
	block := inode.FileACL
	if block <= uint64(fs.sb.FirstDataBlock) || block >= fs.sb.BlocksCount {
		return corrupt("attribute block outside the volume")
	}
	if _, err := fs.decodeXattrs(inode); err != nil {
		return err
	}
	data, err := fs.stage(block)
	if err != nil {
		return err
	}
	refs, _, _, err := fs.decodeXattrBlock(block, data)
	if err != nil {
		return err
	}
	perBlock := uint64(fs.blockSize / 512)
	if inode.Blocks512 < perBlock {
		return corrupt("attribute block accounting underflow")
	}
	if refs > 1 {
		putLE32(data[4:], refs-1)
		if fs.sb.HasMetadataCsum() {
			putLE32(data[0x10:], fs.xattrBlockChecksum(block, data))
		}
	} else if err := fs.freeBlocks(block, 1); err != nil {
		return err
	}
	inode.FileACL = 0
	inode.Blocks512 -= perBlock
	inode.dirty = true
	return nil
}
