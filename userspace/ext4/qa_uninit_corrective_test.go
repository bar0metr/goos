package ext4

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The M8b corrective crash workload and its predeclared outcomes. These
// values are derived from the pinned uninit-32/uninit-wide fixtures and the
// independent QA design (dsh/runs/m8b/corrective-qa-design.md), never from
// a recovery under test.
const (
	qaUninitCrashPayload = "crash export payload\n"
	qaUninitCleanPayload = "GDT_CSUM export payload\n"
	qaUninitDirName      = "qa-crash-export"
	qaUninitCleanDirName = "qa-export-dir"
	qaUninitTargetSeq    = uint32(2)
	qaUninitBlockSize    = uint64(4096)
	qaUninitDirInodeNum  = uint32(4097)
	qaUninitFileInodeNum = uint32(4098)
	qaUninitDirBlockNum  = uint64(16384)
	qaUninitFileBlockNum = uint64(16385)
)

func qaUninitPayloadSHA(payload string) string {
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

func qaUninitSHA(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// qaUninitProfile holds the frozen facts of one uninit_bg fixture profile.
type qaUninitProfile struct {
	Name             string
	Label            string
	DescSize         int
	TagWidth         int
	JournalIncompat  uint32
	BlockBitmap      uint64
	InodeBitmap      uint64
	InodeTable       uint64
	RootBlock        uint64
	Group0InodeTable uint64
	TargetBlocks     []uint64
	PreSBFreeBlocks  uint64
	PostSBFreeBlocks uint64
	PreSBFreeInodes  uint32
	PostSBFreeInodes uint32
}

var qaUninitProfiles = []qaUninitProfile{
	{
		Name: "uninit-32", Label: "32", DescSize: 32, TagWidth: 8, JournalIncompat: 0x1,
		BlockBitmap: 64, InodeBitmap: 72, InodeTable: 332, RootBlock: 588, Group0InodeTable: 76,
		TargetBlocks:    []uint64{0, 1, 64, 72, 76, 332, 588, 16384},
		PreSBFreeBlocks: 28129, PostSBFreeBlocks: 28127, PreSBFreeInodes: 8168, PostSBFreeInodes: 8166,
	},
	{
		Name: "uninit-wide", Label: "wide", DescSize: 128, TagWidth: 12, JournalIncompat: 0x3,
		BlockBitmap: 240, InodeBitmap: 248, InodeTable: 508, RootBlock: 764, Group0InodeTable: 252,
		TargetBlocks:    []uint64{0, 1, 240, 248, 252, 508, 764, 16384},
		PreSBFreeBlocks: 27249, PostSBFreeBlocks: 27247, PreSBFreeInodes: 8168, PostSBFreeInodes: 8166,
	},
}

func qaUninitProfileFor(t testing.TB, name string) qaUninitProfile {
	t.Helper()
	for _, profile := range qaUninitProfiles {
		if profile.Name == name {
			return profile
		}
	}
	t.Fatalf("unknown uninit profile %q", name)
	return qaUninitProfile{}
}

// qaUninitManifestBaseLines is the pinned pre-operation tree of both fixtures,
// in the sorted format tools/ext4fixture/populate.sh and volumeManifest use.
func qaUninitManifestBaseLines() []string {
	return []string{
		"dir\t./dir",
		"file\t./dir/child.txt\t15\t53d77591f91c3f4da3e9655bb3a449c2c21e34783bbf7f79d8b26fed3217d476",
		"dir\t./dir/sub",
		"file\t./dir/sub/leaf.txt\t15\t4e7267fd5c54130fe83e69920d63e38117957e56f9172965b8db27c75a3c1a96",
		"file\t./file-0.txt\t13\t866149b0dc2a426431dfd2a347e17e637e11bdcbcca7e5bccb47af7f28d0d708",
		"file\t./file-1.txt\t13\t2840e3e634545b9fadac2b0c8438deee7c621cec19d9806cb75bfa89336fb4bf",
		"file\t./file-2.txt\t13\te6a1e06ca25c2d97f9b30875d8c9f0fcfe802a3e0aae1d947d8edf9a977ea976",
		"file\t./file-3.txt\t13\t191e492c5f7b5ff65e5f9793c2e3142863536ff642653f43772e4966b23d3014",
		"file\t./file-4.txt\t13\tb29934614a195cd46db55241f42dafa61fea9998eb277a99a9284062b3c6c81a",
		"file\t./file-5.txt\t13\t2a292f43fa37e82bb763f7417e18f111e2eb292007983242260b8ce166b42cbb",
		"file\t./file-6.txt\t13\t4a7e80f73b729fcd4a3509ec55081081dbc22dd3665b1252673e4aca3c3408bc",
		"file\t./file-7.txt\t13\t73686657a1e65eaaad8f7291975a1337f275f389d81a2bf8d1f4b200640a7cc0",
		"file\t./keep.txt\t16\t89a301d6cb2e471139480ddabebc33708273075691b5d53b5fe2f8429efeb030",
	}
}

// qaUninitExpectedManifest returns the predeclared manifest of one outcome:
// old/incomplete is the pre-operation baseline, committed/new adds the
// literal qa-crash-export directory and its 21-byte payload, and clean is the
// separate cleanly-unmounted control with qa-export-dir and its 24-byte
// payload.
func qaUninitExpectedManifest(kind string) string {
	lines := append([]string(nil), qaUninitManifestBaseLines()...)
	switch kind {
	case "old", "incomplete":
	case "new", "committed":
		lines = append(lines,
			"dir\t./"+qaUninitDirName,
			fmt.Sprintf("file\t./%s/payload\t21\t%s", qaUninitDirName, qaUninitPayloadSHA(qaUninitCrashPayload)))
	case "clean":
		lines = append(lines,
			"dir\t./"+qaUninitCleanDirName,
			fmt.Sprintf("file\t./%s/payload\t24\t%s", qaUninitCleanDirName, qaUninitPayloadSHA(qaUninitCleanPayload)))
	default:
		panic("unknown uninit manifest kind " + kind)
	}
	sort.Slice(lines, func(a, b int) bool { return manifestPath(lines[a]) < manifestPath(lines[b]) })
	return strings.Join(lines, "\n") + "\n"
}

// --- Independent raw structure readers -------------------------------------

type qaUninitExtent struct {
	Logical  uint64
	Length   uint64
	Physical uint64
}

type qaUninitRawInode struct {
	Mode     uint16
	UID      uint32
	GID      uint32
	Size     uint64
	Links    uint16
	Extents  []qaUninitExtent
	TableBlk uint64
	Index    uint64
}

type qaUninitDirEntry struct {
	Inode uint32
	Type  uint8
	Name  string
}

func qaUninitBlockBytes(data []byte, block uint64) ([]byte, error) {
	off := block * qaUninitBlockSize
	if off+qaUninitBlockSize > uint64(len(data)) {
		return nil, fmt.Errorf("block %d outside image", block)
	}
	return data[off : off+qaUninitBlockSize], nil
}

func qaUninitRawInodeAt(data []byte, image *qaUninitImage, number uint32) (qaUninitRawInode, error) {
	sb := image.SB
	var info qaUninitRawInode
	if number == 0 {
		return info, fmt.Errorf("inode zero requested")
	}
	bs := uint64(sb.BlockSize())
	ipg := uint64(sb.InodesPerGroup)
	if bs != qaUninitBlockSize || sb.InodeSize != 256 || ipg == 0 {
		return info, fmt.Errorf("unexpected geometry for raw inode: block=%d inode=%d ipg=%d", bs, sb.InodeSize, ipg)
	}
	group := uint64(number-1) / ipg
	index := uint64(number-1) % ipg
	if group >= uint64(len(image.Groups)) {
		return info, fmt.Errorf("inode %d group %d outside descriptor table", number, group)
	}
	table := image.Groups[group].InodeTable
	perBlock := bs / uint64(sb.InodeSize)
	block := table + index/perBlock
	offset := block*bs + (index%perBlock)*uint64(sb.InodeSize)
	if offset+uint64(sb.InodeSize) > uint64(len(data)) {
		return info, fmt.Errorf("inode %d table entry outside image", number)
	}
	raw := data[offset : offset+uint64(sb.InodeSize)]
	info = qaUninitRawInode{
		Mode:     le16(raw, 0),
		UID:      uint32(le16(raw, 2)) | uint32(le16(raw, 0x78))<<16,
		GID:      uint32(le16(raw, 0x18)) | uint32(le16(raw, 0x7A))<<16,
		Links:    le16(raw, 0x1A),
		TableBlk: table,
		Index:    index,
	}
	size := uint64(le32(raw, 4))
	if info.Mode&modeTypeMask == ModeRegular {
		size |= uint64(le32(raw, 0x6C)) << 32
	}
	info.Size = size
	if le16(raw, 0x28) != 0xF30A {
		return info, fmt.Errorf("inode %d has no extent header", number)
	}
	entries := int(le16(raw, 0x2A))
	depth := le16(raw, 0x2E)
	if depth != 0 {
		return info, fmt.Errorf("inode %d extent tree depth %d, want inline depth 0", number, depth)
	}
	if entries < 0 || entries > 4 {
		return info, fmt.Errorf("inode %d has %d inline extents", number, entries)
	}
	for i := 0; i < entries; i++ {
		base := 0x28 + 12 + i*12
		logical := uint64(le32(raw, base))
		length := uint64(le16(raw, base+4))
		hi := uint64(le16(raw, base+6))
		lo := uint64(le32(raw, base+8))
		if length > 32768 {
			return info, fmt.Errorf("inode %d extent %d is unwritten (len=%d)", number, i, length)
		}
		info.Extents = append(info.Extents, qaUninitExtent{Logical: logical, Length: length, Physical: (hi << 32) | lo})
	}
	return info, nil
}

func qaUninitParseDirBlock(block []byte) (map[string]qaUninitDirEntry, error) {
	entries := map[string]qaUninitDirEntry{}
	for off := 0; off+8 <= len(block); {
		inode := le32(block, off)
		rec := int(le16(block, off+4))
		nameLen := int(block[off+6])
		fileType := block[off+7]
		if rec < 8 || rec%4 != 0 || off+rec > len(block) || nameLen > rec-8 {
			return nil, fmt.Errorf("malformed directory entry at offset %d (rec_len=%d name_len=%d)", off, rec, nameLen)
		}
		if nameLen > 0 {
			name := string(block[off+8 : off+8+nameLen])
			entries[name] = qaUninitDirEntry{Inode: inode, Type: fileType, Name: name}
		}
		off += rec
	}
	return entries, nil
}

func qaUninitRootEntries(data []byte, image *qaUninitImage) (map[string]qaUninitDirEntry, error) {
	root, err := qaUninitRawInodeAt(data, image, RootInode)
	if err != nil {
		return nil, fmt.Errorf("root inode: %w", err)
	}
	if root.Mode&modeTypeMask != ModeDir {
		return nil, fmt.Errorf("root inode mode %#o is not a directory", root.Mode)
	}
	entries := map[string]qaUninitDirEntry{}
	for _, extent := range root.Extents {
		for i := uint64(0); i < extent.Length; i++ {
			block, err := qaUninitBlockBytes(data, extent.Physical+i)
			if err != nil {
				return nil, fmt.Errorf("root extent: %w", err)
			}
			got, err := qaUninitParseDirBlock(block)
			if err != nil {
				return nil, fmt.Errorf("root extent block %d: %w", extent.Physical+i, err)
			}
			for name, entry := range got {
				entries[name] = entry
			}
		}
	}
	return entries, nil
}

// qaUninitRawStateError verifies the raw group descriptors, superblock
// counts, lazy bitmaps and (for a committed outcome) the exact inode/block
// placement and payload of the predeclared target. It returns an error so
// the lost-update negative control can assert strict rejection without
// aborting the test. An old state requires the lazy flags and free counts,
// clear target bits and no qa directory in the root.
func qaUninitRawStateError(profile qaUninitProfile, data []byte, committed bool, payload []byte, dirName string) error {
	image, err := qaUninitSnapshot(data)
	if err != nil {
		return err
	}
	sb := image.SB
	if sb.BlockSize() != uint32(qaUninitBlockSize) || sb.BlocksCount != 30000 ||
		sb.BlocksPerGroup != 4096 || sb.InodesPerGroup != 1024 || sb.InodesCount != 8192 {
		return fmt.Errorf("geometry is not the pinned uninit fixture: block=%d blocks=%d bpg=%d ipg=%d inodes=%d",
			sb.BlockSize(), sb.BlocksCount, sb.BlocksPerGroup, sb.InodesPerGroup, sb.InodesCount)
	}
	if int(sb.DescriptorSize) != profile.DescSize {
		return fmt.Errorf("descriptor size %d, want %d", sb.DescriptorSize, profile.DescSize)
	}
	if len(image.Groups) != 8 {
		return fmt.Errorf("group count %d, want 8", len(image.Groups))
	}
	g4, g6 := image.Groups[4], image.Groups[6]
	if g4.BlockBitmap != profile.BlockBitmap || g4.InodeBitmap != profile.InodeBitmap || g4.InodeTable != profile.InodeTable {
		return fmt.Errorf("group 4 metadata blocks %d/%d/%d, want %d/%d/%d",
			g4.BlockBitmap, g4.InodeBitmap, g4.InodeTable, profile.BlockBitmap, profile.InodeBitmap, profile.InodeTable)
	}
	wantBlocks, wantInodes := profile.PreSBFreeBlocks, profile.PreSBFreeInodes
	if committed {
		wantBlocks, wantInodes = profile.PostSBFreeBlocks, profile.PostSBFreeInodes
		if g4.Flags != 0 || g4.FreeBlocks != 4094 || g4.FreeInodes != 1022 || g4.UsedDirs != 1 || g4.ItableUnused != 1022 {
			return fmt.Errorf("group 4 post-state is %s, want flags=0 freeBlocks=4094 freeInodes=1022 usedDirs=1 itableUnused=1022", g4.summary())
		}
	} else if g4.Flags != 0x3 || g4.FreeBlocks != 4096 || g4.FreeInodes != 1024 || g4.UsedDirs != 0 || g4.ItableUnused != 1024 {
		return fmt.Errorf("group 4 pre-state is %s, want flags=3 freeBlocks=4096 freeInodes=1024 usedDirs=0 itableUnused=1024", g4.summary())
	}
	if g6.Flags != 0x3 || g6.FreeBlocks != 4096 || g6.FreeInodes != 1024 || g6.UsedDirs != 0 || g6.ItableUnused != 1024 {
		return fmt.Errorf("group 6 changed from its lazy pre-state: %s", g6.summary())
	}
	if sb.FreeBlocks != wantBlocks || sb.FreeInodes != wantInodes {
		return fmt.Errorf("superblock free counts %d/%d, want %d/%d", sb.FreeBlocks, sb.FreeInodes, wantBlocks, wantInodes)
	}
	blockBitmap, err := qaUninitBlockBytes(data, profile.BlockBitmap)
	if err != nil {
		return err
	}
	inodeBitmap, err := qaUninitBlockBytes(data, profile.InodeBitmap)
	if err != nil {
		return err
	}
	root, err := qaUninitRootEntries(data, image)
	if err != nil {
		return err
	}
	if !committed {
		for _, bit := range []uint64{0, 1} {
			if testBit(blockBitmap, bit) {
				return fmt.Errorf("old state: block bitmap marks target block %d allocated", qaUninitDirBlockNum+bit)
			}
			if testBit(inodeBitmap, bit) {
				return fmt.Errorf("old state: inode bitmap marks target inode %d allocated", uint64(qaUninitDirInodeNum)+bit)
			}
		}
		if _, present := root[dirName]; present {
			return fmt.Errorf("old state: root directory already contains %q", dirName)
		}
		return nil
	}
	if len(payload) == 0 {
		return fmt.Errorf("committed state requires the expected payload bytes")
	}
	for _, bit := range []uint64{0, 1} {
		if !testBit(blockBitmap, bit) {
			return fmt.Errorf("committed state: block bitmap does not mark target block %d allocated", qaUninitDirBlockNum+bit)
		}
		if !testBit(inodeBitmap, bit) {
			return fmt.Errorf("committed state: inode bitmap does not mark target inode %d allocated", uint64(qaUninitDirInodeNum)+bit)
		}
	}
	for bit := uint64(2); bit < 4096; bit++ {
		if testBit(blockBitmap, bit) {
			return fmt.Errorf("committed state: block bitmap marks unexpected block %d allocated in group 4", qaUninitDirBlockNum+bit)
		}
	}
	for bit := uint64(2); bit < 1024; bit++ {
		if testBit(inodeBitmap, bit) {
			return fmt.Errorf("committed state: inode bitmap marks unexpected inode %d allocated in group 4", uint64(qaUninitDirInodeNum)+bit)
		}
	}
	for bit := uint64(4096); bit < 32768; bit++ {
		if !testBit(blockBitmap, bit) {
			return fmt.Errorf("committed state: block bitmap padding bit %d is clear", bit)
		}
	}
	for bit := uint64(1024); bit < 32768; bit++ {
		if !testBit(inodeBitmap, bit) {
			return fmt.Errorf("committed state: inode bitmap padding bit %d is clear", bit)
		}
	}
	dirInode, err := qaUninitRawInodeAt(data, image, qaUninitDirInodeNum)
	if err != nil {
		return fmt.Errorf("directory inode: %w", err)
	}
	if dirInode.Mode&modeTypeMask != ModeDir || dirInode.Mode&0o7777 != 0o755 || dirInode.Links != 2 || dirInode.UID != 0 || dirInode.GID != 0 {
		return fmt.Errorf("inode 4097 is mode=%#o links=%d uid=%d gid=%d, want directory 0755 links=2 uid=gid=0",
			dirInode.Mode, dirInode.Links, dirInode.UID, dirInode.GID)
	}
	if dirInode.TableBlk != profile.InodeTable || dirInode.Index != 0 {
		return fmt.Errorf("inode 4097 sits in table block %d index %d, want %d index 0", dirInode.TableBlk, dirInode.Index, profile.InodeTable)
	}
	if len(dirInode.Extents) != 1 || dirInode.Extents[0] != (qaUninitExtent{Logical: 0, Length: 1, Physical: qaUninitDirBlockNum}) {
		return fmt.Errorf("inode 4097 extents = %+v, want one block at 16384", dirInode.Extents)
	}
	fileInode, err := qaUninitRawInodeAt(data, image, qaUninitFileInodeNum)
	if err != nil {
		return fmt.Errorf("payload inode: %w", err)
	}
	if fileInode.Mode&modeTypeMask != ModeRegular || fileInode.Mode&0o7777 != 0o644 || fileInode.Links != 1 ||
		fileInode.UID != 0 || fileInode.GID != 0 || fileInode.Size != uint64(len(payload)) {
		return fmt.Errorf("inode 4098 is mode=%#o links=%d uid=%d gid=%d size=%d, want regular 0644 links=1 uid=gid=0 size=%d",
			fileInode.Mode, fileInode.Links, fileInode.UID, fileInode.GID, fileInode.Size, len(payload))
	}
	if fileInode.TableBlk != profile.InodeTable || fileInode.Index != 1 {
		return fmt.Errorf("inode 4098 sits in table block %d index %d, want %d index 1", fileInode.TableBlk, fileInode.Index, profile.InodeTable)
	}
	if len(fileInode.Extents) != 1 || fileInode.Extents[0] != (qaUninitExtent{Logical: 0, Length: 1, Physical: qaUninitFileBlockNum}) {
		return fmt.Errorf("inode 4098 extents = %+v, want one block at 16385", fileInode.Extents)
	}
	dirBlock, err := qaUninitBlockBytes(data, qaUninitDirBlockNum)
	if err != nil {
		return err
	}
	entries, err := qaUninitParseDirBlock(dirBlock)
	if err != nil {
		return fmt.Errorf("new directory block: %w", err)
	}
	if len(entries) != 3 {
		return fmt.Errorf("new directory has %d entries, want ., .., payload", len(entries))
	}
	if e, ok := entries["."]; !ok || e.Inode != qaUninitDirInodeNum || e.Type != 2 {
		return fmt.Errorf("new directory entry . = %+v, want inode 4097 type directory", e)
	}
	if e, ok := entries[".."]; !ok || e.Inode != RootInode || e.Type != 2 {
		return fmt.Errorf("new directory entry .. = %+v, want inode 2 type directory", e)
	}
	if e, ok := entries["payload"]; !ok || e.Inode != qaUninitFileInodeNum || e.Type != 1 {
		return fmt.Errorf("new directory entry payload = %+v, want inode 4098 type regular", e)
	}
	payloadBlock, err := qaUninitBlockBytes(data, qaUninitFileBlockNum)
	if err != nil {
		return err
	}
	if !bytes.Equal(payloadBlock[:len(payload)], payload) {
		return fmt.Errorf("payload block 16385 does not start with the predeclared %d bytes", len(payload))
	}
	for _, b := range payloadBlock[len(payload):] {
		if b != 0 {
			return fmt.Errorf("payload block 16385 has nonzero bytes after the %d-byte payload", len(payload))
		}
	}
	entry, ok := root[dirName]
	if !ok {
		return fmt.Errorf("committed state: root directory lacks %q", dirName)
	}
	if entry.Inode != qaUninitDirInodeNum || entry.Type != 2 {
		return fmt.Errorf("root entry %q = %+v, want inode 4097 type directory", dirName, entry)
	}
	return nil
}

// --- Filesystem-level checks used by the in-memory tests -------------------

func qaUninitCheckSentinels(t *testing.T, fs *FS) {
	t.Helper()
	sentinels := []struct{ path, data string }{
		{"/keep.txt", "uninit sentinel\n"},
		{"/dir/child.txt", "child sentinel\n"},
		{"/dir/sub/leaf.txt", "nested payload\n"},
		{"/file-0.txt", "small file 0\n"},
		{"/file-1.txt", "small file 1\n"},
		{"/file-2.txt", "small file 2\n"},
		{"/file-3.txt", "small file 3\n"},
		{"/file-4.txt", "small file 4\n"},
		{"/file-5.txt", "small file 5\n"},
		{"/file-6.txt", "small file 6\n"},
		{"/file-7.txt", "small file 7\n"},
	}
	for _, sentinel := range sentinels {
		inode := resolve(t, fs, sentinel.path)
		if got := string(readAll(t, fs, inode)); got != sentinel.data {
			t.Fatalf("sentinel %s = %q, want %q", sentinel.path, got, sentinel.data)
		}
	}
}

func qaUninitCheckNewFS(t *testing.T, fs *FS) {
	t.Helper()
	dir := resolve(t, fs, "/"+qaUninitDirName)
	if dir.Number != qaUninitDirInodeNum || !dir.IsDir() || dir.Mode&0o7777 != 0o755 || dir.Links != 2 || dir.UID != 0 || dir.GID != 0 {
		t.Fatalf("recovered directory inode %d mode=%#o links=%d uid=%d gid=%d, want inode 4097 dir 0755 links=2 uid=gid=0",
			dir.Number, dir.Mode, dir.Links, dir.UID, dir.GID)
	}
	file := resolve(t, fs, "/"+qaUninitDirName+"/payload")
	if file.Number != qaUninitFileInodeNum || !file.IsRegular() || file.Mode&0o7777 != 0o644 || file.Links != 1 ||
		file.UID != 0 || file.GID != 0 || file.Size != uint64(len(qaUninitCrashPayload)) {
		t.Fatalf("recovered payload inode %d mode=%#o links=%d uid=%d gid=%d size=%d, want inode 4098 regular 0644 links=1 size=21",
			file.Number, file.Mode, file.Links, file.UID, file.GID, file.Size)
	}
	if got := readAll(t, fs, file); !bytes.Equal(got, []byte(qaUninitCrashPayload)) {
		t.Fatalf("recovered payload bytes = %q, want %q (newline included)", got, qaUninitCrashPayload)
	}
	dirMap, err := fs.mapBlock(dir, 0)
	if err != nil || dirMap.Hole || dirMap.Unwritten || dirMap.Logical != 0 || dirMap.Physical != qaUninitDirBlockNum || dirMap.Length != 1 {
		t.Fatalf("recovered directory mapping = %+v, %v, want logical 0 physical 16384 length 1", dirMap, err)
	}
	fileMap, err := fs.mapBlock(file, 0)
	if err != nil || fileMap.Hole || fileMap.Unwritten || fileMap.Logical != 0 || fileMap.Physical != qaUninitFileBlockNum || fileMap.Length != 1 {
		t.Fatalf("recovered payload mapping = %+v, %v, want logical 0 physical 16385 length 1", fileMap, err)
	}
	qaUninitCheckSentinels(t, fs)
}

func qaUninitCheckOldFS(t *testing.T, fs *FS) {
	t.Helper()
	if _, _, err := fs.Lookup(root(t, fs), []byte(qaUninitDirName)); KindOf(err) != KindNotFound {
		t.Fatalf("old outcome: lookup %q = %v, want KindNotFound", qaUninitDirName, err)
	}
	qaUninitCheckSentinels(t, fs)
}

// qaUninitOutcomeError is the strict outcome predicate shared by positive
// crash-cut checks and the lost-update negative control. A committed
// expectation rejects the old tree or any missing/duplicate allocation; an
// incomplete expectation rejects a new tree or partial target state.
func qaUninitOutcomeError(profile qaUninitProfile, data []byte, manifest string, committed bool, wantManifest string, payload []byte, dirName string) error {
	label := "incomplete"
	if committed {
		label = "committed"
	}
	if manifest != wantManifest {
		return fmt.Errorf("%s outcome: recovered manifest does not match the predeclared %s tree (got %d bytes, want %d bytes)",
			label, label, len(manifest), len(wantManifest))
	}
	if err := qaUninitRawStateError(profile, data, committed, payload, dirName); err != nil {
		return fmt.Errorf("%s outcome: %w", label, err)
	}
	return nil
}

// --- Target workload, writer-order analysis and export metadata -----------

type qaUninitTargetRun struct {
	profile             qaUninitProfile
	device              *crashDevice
	fs                  *FS
	oldManifest         string
	newManifest         string
	targetSeq           uint32
	t0, t1              int
	firstFlush          int
	commitIndex         int
	secondFlush         int
	firstHome           int
	cutOld              int
	cutNew              int
	metaBlocks          []uint64
	preHomeBlocks       map[uint64][]byte
	newHomeBlocks       map[uint64][]byte
	oldCutImage         []byte
	committedCutImage   []byte
	descriptorBlock     uint64
	descriptorOffset    uint64
	descriptorData      []byte
	commitBlock         uint64
	commitOffset        uint64
	commitData          []byte
	journalSuperBlock   uint64
	initialJournalStart uint32
	tagWidth            int
	journalCsum         int
	tAfterSync          int
	tEnd                int
	reclaimStart        uint32
}

func qaUninitDescribeEvents(events []crashEvent, log *journalLog, from, to int, bs uint64) string {
	var parts []string
	if from < 0 {
		from = 0
	}
	if to > len(events) {
		to = len(events)
	}
	for i := from; i < to; i++ {
		ev := events[i]
		if ev.flush {
			parts = append(parts, fmt.Sprintf("%d:flush", i))
			continue
		}
		block := ev.offset / bs
		kind := "home"
		if log.inLog(block) {
			kind = "log"
			if be32(ev.data, 0) == jbd2Magic {
				kind = fmt.Sprintf("log(type=%d,seq=%d)", be32(ev.data, 4), be32(ev.data, 8))
			}
		}
		parts = append(parts, fmt.Sprintf("%d:%s(block=%d)", i, kind, block))
	}
	return strings.Join(parts, "; ")
}

func qaUninitDecodeTags(data []byte, tagWidth int, is64 bool) ([]uint64, error) {
	if tagWidth != 8 && tagWidth != 12 {
		return nil, fmt.Errorf("unsupported tag width %d", tagWidth)
	}
	var blocks []uint64
	last := false
	for offset := jbd2HeaderBytes; offset+tagWidth <= len(data); {
		block := uint64(be32(data, offset))
		flags := uint32(be16(data, offset+6))
		if is64 && tagWidth == 12 {
			block |= uint64(be32(data, offset+8)) << 32
		} else if tagWidth == 12 && be32(data, offset+8) != 0 {
			return nil, fmt.Errorf("32-bit tag carries a high block word")
		}
		blocks = append(blocks, block)
		offset += tagWidth
		if flags&jbd2FlagSameUUID == 0 {
			offset += jbd2UUIDBytes
		}
		if flags&jbd2FlagLastTag != 0 {
			last = true
			break
		}
	}
	if !last {
		return nil, fmt.Errorf("descriptor has no last tag")
	}
	return blocks, nil
}

func qaUninitCheckDescriptorFlags(data []byte, tagWidth int, is64 bool, count int) error {
	offset := jbd2HeaderBytes
	seenLast := false
	for index := 0; index < count; index++ {
		if offset+tagWidth > len(data) {
			return fmt.Errorf("descriptor tag %d outside block", index)
		}
		checksum := be16(data, offset+4)
		flags := uint32(be16(data, offset+6))
		if checksum != 0 {
			return fmt.Errorf("descriptor tag %d carries checksum %#x with journal checksum mode 0", index, checksum)
		}
		if index == 0 {
			if flags&jbd2FlagSameUUID != 0 {
				return fmt.Errorf("first descriptor tag unexpectedly sets same-UUID")
			}
		} else if flags&jbd2FlagSameUUID == 0 {
			return fmt.Errorf("descriptor tag %d lacks same-UUID", index)
		}
		if flags&jbd2FlagEscape != 0 {
			return fmt.Errorf("descriptor tag %d unexpectedly sets escape", index)
		}
		wantLast := index == count-1
		if (flags&jbd2FlagLastTag != 0) != wantLast {
			return fmt.Errorf("descriptor tag %d last-tag flag is wrong (flags=%#x)", index, flags)
		}
		if wantLast {
			seenLast = true
		}
		if tagWidth == 12 && !is64 {
			return fmt.Errorf("12-byte tags on a non-64bit journal")
		}
		offset += tagWidth
		if flags&jbd2FlagSameUUID == 0 {
			offset += jbd2UUIDBytes
		}
	}
	if !seenLast {
		return fmt.Errorf("descriptor did not end with a last tag")
	}
	return nil
}

func qaUninitEqualBlocks(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// qaUninitRawJournalFacts scans every journal block of a raw image for
// descriptor and commit headers of seq. Tags are decoded with the journal
// tag width the target used.
func qaUninitRawJournalFacts(log *journalLog, image []byte, seq uint32, tagWidth int) (descriptors int, tags []uint64, commits int, err error) {
	blocks := uint64(len(image)) / qaUninitBlockSize
	for pos := log.first; pos < log.last; pos++ {
		blk := log.physical(pos)
		if blk == 0 || blk >= blocks {
			continue
		}
		raw := image[blk*qaUninitBlockSize : (blk+1)*qaUninitBlockSize]
		if be32(raw, 0) != jbd2Magic || be32(raw, 8) != seq {
			continue
		}
		switch be32(raw, 4) {
		case jbd2Descriptor:
			descriptors++
			tags, err = qaUninitDecodeTags(raw, tagWidth, tagWidth == 12)
			if err != nil {
				return descriptors, nil, commits, fmt.Errorf("log block %d descriptor: %w", blk, err)
			}
		case jbd2Commit:
			commits++
		}
	}
	return descriptors, tags, commits, nil
}

func qaUninitAnalyzeWindow(t *testing.T, run *qaUninitTargetRun) {
	t.Helper()
	profile := run.profile
	log := run.fs.log
	events := run.device.events
	bs := qaUninitBlockSize
	start, end := run.t0, run.t1
	if start < 0 || end > len(events) || start >= end {
		t.Fatalf("invalid target event window [%d,%d) of %d events", start, end, len(events))
	}
	isFlush := func(i int) bool { return events[i].flush }
	blockAt := func(i int) uint64 { return events[i].offset / bs }
	inventory := func() string { return qaUninitDescribeEvents(events, log, start, end, bs) }

	var descriptorIndexes, commitIndexes, flushIndexes []int
	for i := start; i < end; i++ {
		if isFlush(i) {
			flushIndexes = append(flushIndexes, i)
			continue
		}
		if !log.inLog(blockAt(i)) {
			continue
		}
		data := events[i].data
		if be32(data, 0) != jbd2Magic {
			continue
		}
		switch be32(data, 4) {
		case jbd2Descriptor:
			if be32(data, 8) == run.targetSeq {
				descriptorIndexes = append(descriptorIndexes, i)
			}
		case jbd2Commit:
			if be32(data, 8) == run.targetSeq {
				commitIndexes = append(commitIndexes, i)
			}
		}
	}
	if len(descriptorIndexes) != 1 {
		t.Fatalf("target descriptor events in [%d,%d) = %d (%v), want exactly 1; events: %s", start, end, len(descriptorIndexes), descriptorIndexes, inventory())
	}
	descIndex := descriptorIndexes[0]
	// The ordered data write is the first event of the target window.
	if isFlush(start) || log.inLog(blockAt(start)) || blockAt(start) != qaUninitFileBlockNum {
		t.Fatalf("first target event is not the home data write of block %d: %s", qaUninitFileBlockNum, qaUninitDescribeEvents(events, log, start, start+1, bs))
	}
	dataEvent := events[start].data
	if len(dataEvent) != int(bs) || !bytes.HasPrefix(dataEvent, []byte(qaUninitCrashPayload)) {
		t.Fatalf("target data event does not start with the predeclared %d-byte payload", len(qaUninitCrashPayload))
	}
	for _, b := range dataEvent[len(qaUninitCrashPayload):] {
		if b != 0 {
			t.Fatalf("target data block has nonzero bytes after the payload")
		}
	}
	if descIndex != start+1 {
		t.Fatalf("target descriptor at event %d, want %d immediately after the home data write; events: %s", descIndex, start+1, inventory())
	}
	if run.tagWidth != profile.TagWidth || run.journalCsum != 0 {
		t.Fatalf("journal tag width/csum = %d/%d, want %d/0", run.tagWidth, run.journalCsum, profile.TagWidth)
	}
	if err := qaUninitCheckDescriptorFlags(events[descIndex].data, run.tagWidth, profile.TagWidth == 12, len(run.metaBlocks)); err != nil {
		t.Fatalf("target descriptor tags: %v", err)
	}
	tags, err := qaUninitDecodeTags(events[descIndex].data, run.tagWidth, profile.TagWidth == 12)
	if err != nil {
		t.Fatalf("target descriptor tags: %v", err)
	}
	if !qaUninitEqualBlocks(tags, run.metaBlocks) {
		t.Fatalf("target descriptor tags = %v, want the eight predeclared metadata blocks %v", tags, run.metaBlocks)
	}
	// The eight metadata copies follow the descriptor and carry the new home content.
	for i, block := range run.metaBlocks {
		idx := descIndex + 1 + i
		if idx >= end {
			t.Fatalf("target metadata copy %d for block %d missing from the window", i, block)
		}
		ev := events[idx]
		if ev.flush || !log.inLog(ev.offset/bs) {
			t.Fatalf("target copy %d at event %d is not a journal block write; events: %s", i, idx, inventory())
		}
		if !bytes.Equal(ev.data, run.newHomeBlocks[block]) {
			t.Fatalf("journal copy %d of target block %d does not equal the committed new home content", i, block)
		}
	}
	copiesEnd := descIndex + 1 + len(run.metaBlocks)
	if len(flushIndexes) != 2 {
		t.Fatalf("flushes in target window = %d (%v), want exactly F1 and F2; events: %s", len(flushIndexes), flushIndexes, inventory())
	}
	f1, f2 := flushIndexes[0], flushIndexes[1]
	if f1 != copiesEnd {
		t.Fatalf("first fence at event %d, want %d immediately after the descriptor and its copies; events: %s", f1, copiesEnd, inventory())
	}
	if len(commitIndexes) != 1 {
		t.Fatalf("target commit events in window = %d (%v), want exactly one; events: %s", len(commitIndexes), commitIndexes, inventory())
	}
	c := commitIndexes[0]
	if c != f1+1 {
		t.Fatalf("target commit at event %d, want %d immediately after the first fence; events: %s", c, f1+1, inventory())
	}
	if f2 != c+1 {
		t.Fatalf("second fence at event %d, want %d immediately after the target commit block; events: %s", f2, c+1, inventory())
	}
	commitData := events[c].data
	if len(commitData) != int(bs) || be32(commitData, 0) != jbd2Magic || be32(commitData, 4) != jbd2Commit || be32(commitData, 8) != run.targetSeq {
		t.Fatalf("target commit event %d is not a well-formed commit for sequence %d", c, run.targetSeq)
	}
	firstHome := f2 + 1
	if firstHome+len(run.metaBlocks) != end {
		t.Fatalf("target Sync window ends at event %d, want %d after the eight home metadata writes; events: %s", end, firstHome+len(run.metaBlocks), inventory())
	}
	for i, block := range run.metaBlocks {
		idx := firstHome + i
		ev := events[idx]
		if ev.flush || log.inLog(ev.offset/bs) || ev.offset != block*bs {
			t.Fatalf("home metadata event %d is not the write of block %d (offset=%d flush=%v inLog=%v)", idx, block, ev.offset, ev.flush, log.inLog(ev.offset/bs))
		}
		if !bytes.Equal(ev.data, run.newHomeBlocks[block]) {
			t.Fatalf("home metadata write of block %d does not carry the committed new content", block)
		}
		if i == 0 && block != 0 {
			t.Fatalf("first home metadata block = %d, want block 0", block)
		}
	}
	for _, block := range run.metaBlocks {
		if bytes.Equal(run.newHomeBlocks[block], run.preHomeBlocks[block]) {
			t.Fatalf("target metadata block %d did not change from its pre-operation value", block)
		}
	}
	run.firstFlush = f1
	run.commitIndex = c
	run.secondFlush = f2
	run.firstHome = firstHome
	run.cutOld = f1 + 1
	run.cutNew = f2 + 1
	if run.cutOld != c || run.cutNew != firstHome {
		t.Fatalf("declared cut bookkeeping: old=%d (commit %d) new=%d (first home %d)", run.cutOld, c, run.cutNew, firstHome)
	}
	if events[run.cutOld].flush || be32(events[run.cutOld].data, 0) != jbd2Magic || be32(events[run.cutOld].data, 4) != jbd2Commit || be32(events[run.cutOld].data, 8) != run.targetSeq {
		t.Fatalf("event at the incomplete cut index %d is not the target commit block", run.cutOld)
	}
	if events[run.cutNew].flush || events[run.cutNew].offset != 0 || log.inLog(0) {
		t.Fatalf("event at the committed cut index %d is not the first home metadata write to block 0", run.cutNew)
	}
	run.descriptorBlock = blockAt(descIndex)
	run.descriptorOffset = events[descIndex].offset
	run.descriptorData = qaUninitCopy(events[descIndex].data)
	run.commitBlock = blockAt(c)
	run.commitOffset = events[c].offset
	run.commitData = qaUninitCopy(commitData)
}

func qaUninitCheckUniqueTargetCommit(t *testing.T, run *qaUninitTargetRun) {
	t.Helper()
	log := run.fs.log
	count, last := 0, -1
	for i, ev := range run.device.events {
		if ev.flush || !log.inLog(ev.offset/qaUninitBlockSize) {
			continue
		}
		if be32(ev.data, 0) == jbd2Magic && be32(ev.data, 4) == jbd2Commit && be32(ev.data, 8) == run.targetSeq {
			count++
			last = i
		}
	}
	if count != 1 || last != run.commitIndex {
		t.Fatalf("target sequence %d commit events in the full trace = %d (last at %d), want exactly one at the target window index %d", run.targetSeq, count, last, run.commitIndex)
	}
}

func qaUninitCheckReclaim(t *testing.T, run *qaUninitTargetRun) {
	t.Helper()
	events := run.device.events
	from, to := run.tAfterSync, run.tEnd
	if to <= from {
		t.Fatalf("unmount produced no events after the target Sync (from=%d to=%d)", from, to)
	}
	superOffset := run.journalSuperBlock * qaUninitBlockSize
	var flushBefore, flushBetween, flushAfter bool
	var advance, clear = -1, -1
	for i := from; i < to; i++ {
		ev := events[i]
		if ev.flush {
			if advance < 0 {
				flushBefore = true
			} else if clear < 0 {
				flushBetween = true
			} else {
				flushAfter = true
			}
			continue
		}
		if ev.offset == superOffset {
			if be32(ev.data, 0) != jbd2Magic || be32(ev.data, 4) != jbd2SuperblockV2 {
				t.Fatalf("post-Sync journal superblock event %d has bad header", i)
			}
			start := be32(ev.data, 0x1C)
			switch {
			case advance < 0 && start == run.reclaimStart && run.reclaimStart != 0:
				advance = i
			case clear < 0 && start == 0:
				clear = i
			default:
				if advance < 0 {
					t.Fatalf("reclaim journal-superblock advance at event %d records start=%d, want log head %d", i, start, run.reclaimStart)
				}
			}
			continue
		}
	}
	if advance < 0 || clear < 0 || clear <= advance {
		t.Fatalf("reclaim boundaries missing or out of order after Sync window: advance=%d clear=%d (events %s)", advance, clear, qaUninitDescribeEvents(events, run.fs.log, from, to, qaUninitBlockSize))
	}
	if !flushBefore || !flushBetween || !flushAfter {
		t.Fatalf("reclaim flush boundaries missing after Sync window: before-advance=%v between=%v after-clear=%v (advance=%d clear=%d)", flushBefore, flushBetween, flushAfter, advance, clear)
	}
	for i := run.t0; i < run.t1; i++ {
		ev := events[i]
		if !ev.flush && ev.offset == superOffset {
			t.Fatalf("journal-superblock write at event %d falls inside the target window [%d,%d)", i, run.t0, run.t1)
		}
	}
}

func qaUninitRunTarget(t *testing.T, profileName string) *qaUninitTargetRun {
	t.Helper()
	profile := qaUninitProfileFor(t, profileName)
	run := &qaUninitTargetRun{
		profile:     profile,
		oldManifest: qaUninitExpectedManifest("old"),
		newManifest: qaUninitExpectedManifest("new"),
		metaBlocks:  append([]uint64(nil), profile.TargetBlocks...),
	}
	device := newCrashDevice(fixture(t, profileName).data)
	run.device = device
	fs := ok(mountScratch(device, testClock()))
	run.fs = fs
	if err := fs.Sync(); err != nil {
		t.Fatalf("%s: baseline Sync: %v", profileName, err)
	}
	// Pre-operation writer snapshot: lazy group 4/6 flags and the baseline tree.
	if err := qaUninitRawStateError(profile, device.current, false, nil, qaUninitDirName); err != nil {
		t.Fatalf("%s: pre-operation raw state: %v", profileName, err)
	}
	if got := volumeManifest(t, fs); got != run.oldManifest {
		t.Fatalf("%s: pre-operation writer manifest is not the predeclared baseline:\ngot:\n%swant:\n%s", profileName, got, run.oldManifest)
	}
	qaUninitCheckSentinels(t, fs)
	run.preHomeBlocks = map[uint64][]byte{}
	for _, block := range run.metaBlocks {
		raw, err := qaUninitBlockBytes(device.current, block)
		if err != nil {
			t.Fatal(err)
		}
		run.preHomeBlocks[block] = qaUninitCopy(raw)
	}
	run.targetSeq = fs.log.seq
	if run.targetSeq != qaUninitTargetSeq {
		t.Fatalf("%s: target sequence before Sync = %d, want %d (mount transaction sequence)", profileName, run.targetSeq, qaUninitTargetSeq)
	}
	if run.tagWidth = fs.log.tagBytes(); run.tagWidth != profile.TagWidth {
		t.Fatalf("%s: journal tag width = %d, want %d", profileName, run.tagWidth, profile.TagWidth)
	}
	if run.journalCsum = fs.log.csum; run.journalCsum != 0 {
		t.Fatalf("%s: journal checksum mode = %d, want 0", profileName, run.journalCsum)
	}
	run.journalSuperBlock = fs.log.superBlock
	journalSuper, err := qaUninitBlockBytes(device.current, run.journalSuperBlock)
	if err != nil {
		t.Fatal(err)
	}
	if be32(journalSuper, 0) != jbd2Magic || be32(journalSuper, 4) != jbd2SuperblockV2 {
		t.Fatalf("%s: raw journal superblock at block %d has bad header", profileName, run.journalSuperBlock)
	}
	if got := be32(journalSuper, 0x28); got != profile.JournalIncompat {
		t.Fatalf("%s: raw journal incompat features = %#x, want %#x", profileName, got, profile.JournalIncompat)
	}
	run.initialJournalStart = be32(journalSuper, 0x1C)
	if run.initialJournalStart == 0 {
		t.Fatalf("%s: raw journal superblock has s_start=0 before the target; want an active log", profileName)
	}
	run.t0 = len(device.events)
	dir, err := fs.Mkdir(root(t, fs), []byte(qaUninitDirName), 0o755, 0, 0)
	if err != nil {
		t.Fatalf("%s: Mkdir %s: %v", profileName, qaUninitDirName, err)
	}
	if dir.Number != qaUninitDirInodeNum || !dir.IsDir() || dir.Mode&0o7777 != 0o755 || dir.Links != 2 {
		t.Fatalf("%s: new directory inode %d mode=%#o links=%d, want inode 4097 dir 0755 links=2", profileName, dir.Number, dir.Mode, dir.Links)
	}
	file, err := fs.Create(dir, []byte("payload"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("%s: Create payload: %v", profileName, err)
	}
	if file.Number != qaUninitFileInodeNum || !file.IsRegular() {
		t.Fatalf("%s: payload inode %d mode=%#o, want inode 4098 regular", profileName, file.Number, file.Mode)
	}
	if n, err := fs.WriteFile(file, 0, []byte(qaUninitCrashPayload)); err != nil || n != len(qaUninitCrashPayload) {
		t.Fatalf("%s: WriteFile payload = %d, %v; want %d bytes", profileName, n, err, len(qaUninitCrashPayload))
	}
	if len(device.events) != run.t0 {
		t.Fatalf("%s: target operations wrote %d device events before Sync, want 0", profileName, len(device.events)-run.t0)
	}
	if fs.log.seq != run.targetSeq {
		t.Fatalf("%s: log sequence changed during staging: %d -> %d", profileName, run.targetSeq, fs.log.seq)
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("%s: target Sync: %v", profileName, err)
	}
	run.t1 = len(device.events)
	run.tAfterSync = run.t1
	run.reclaimStart = fs.log.head
	if got := volumeManifest(t, fs); got != run.newManifest {
		t.Fatalf("%s: writer manifest after successful target Sync is not the predeclared new tree:\ngot:\n%swant:\n%s", profileName, got, run.newManifest)
	}
	run.newHomeBlocks = map[uint64][]byte{}
	for _, block := range run.metaBlocks {
		raw, err := qaUninitBlockBytes(device.current, block)
		if err != nil {
			t.Fatal(err)
		}
		run.newHomeBlocks[block] = qaUninitCopy(raw)
	}
	if err := qaUninitRawStateError(profile, device.current, true, []byte(qaUninitCrashPayload), qaUninitDirName); err != nil {
		t.Fatalf("%s: writer raw state after successful target Sync: %v", profileName, err)
	}
	qaUninitCheckNewFS(t, fs)
	// Defaults to check: cutOld/cutNew are set at the end of the analysis.
	run.cutOld = -1
	run.cutNew = -1
	qaUninitAnalyzeWindow(t, run)
	run.oldCutImage = device.landed(run.cutOld)
	run.committedCutImage = device.landed(run.cutNew)
	if len(run.oldCutImage) != len(device.current) || len(run.committedCutImage) != len(device.current) {
		t.Fatalf("%s: landed cut images have the wrong size", profileName)
	}
	// Incomplete cut: body and first fence durable, no target commit.
	descs, tags, commits, err := qaUninitRawJournalFacts(fs.log, run.oldCutImage, run.targetSeq, run.tagWidth)
	if err != nil {
		t.Fatalf("%s: incomplete cut journal: %v", profileName, err)
	}
	if descs != 1 || !qaUninitEqualBlocks(tags, run.metaBlocks) || commits != 0 {
		t.Fatalf("%s: incomplete cut journal = descriptors=%d tags=%v commits=%d, want one target descriptor with the eight tags and no target commit", profileName, descs, tags, commits)
	}
	if err := qaUninitRawStateError(profile, run.oldCutImage, false, nil, qaUninitDirName); err != nil {
		t.Fatalf("%s: incomplete cut raw home state: %v", profileName, err)
	}
	// Committed cut: target commit durable, every target home block still old.
	descs, tags, commits, err = qaUninitRawJournalFacts(fs.log, run.committedCutImage, run.targetSeq, run.tagWidth)
	if err != nil {
		t.Fatalf("%s: committed cut journal: %v", profileName, err)
	}
	if descs != 1 || !qaUninitEqualBlocks(tags, run.metaBlocks) || commits != 1 {
		t.Fatalf("%s: committed cut journal = descriptors=%d tags=%v commits=%d, want one target descriptor with the eight tags and one target commit", profileName, descs, tags, commits)
	}
	if err := qaUninitRawStateError(profile, run.committedCutImage, false, nil, qaUninitDirName); err != nil {
		t.Fatalf("%s: committed cut raw home state: %v", profileName, err)
	}
	for _, block := range run.metaBlocks {
		got, err := qaUninitBlockBytes(run.committedCutImage, block)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, run.preHomeBlocks[block]) {
			t.Fatalf("%s: committed cut already applied home metadata block %d before the first home event", profileName, block)
		}
		if bytes.Equal(got, run.newHomeBlocks[block]) {
			t.Fatalf("%s: committed cut home block %d already equals its final new value", profileName, block)
		}
	}
	for name, image := range map[string][]byte{"incomplete": run.oldCutImage, "committed": run.committedCutImage} {
		payloadBlock, err := qaUninitBlockBytes(image, qaUninitFileBlockNum)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(payloadBlock, []byte(qaUninitCrashPayload)) {
			t.Fatalf("%s: %s cut home data block 16385 does not hold the durable payload", profileName, name)
		}
	}
	// Unmount/reclaim is a separate phase after the target and Sync.
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s: unmount after target Sync: %v", profileName, err)
	}
	run.tEnd = len(device.events)
	qaUninitCheckUniqueTargetCommit(t, run)
	qaUninitCheckReclaim(t, run)
	if err := qaUninitRawStateError(profile, device.current, true, []byte(qaUninitCrashPayload), qaUninitDirName); err != nil {
		t.Fatalf("%s: clean unmount raw state: %v", profileName, err)
	}
	after, err := qaUninitSnapshot(device.current)
	if err != nil {
		t.Fatal(err)
	}
	if after.SB.NeedsRecovery() || after.SB.State&stateValid == 0 {
		t.Fatalf("%s: clean unmount left superblock incompat=%#x state=%#x, want no needs_recovery and valid state", profileName, after.SB.Features.Incompat, after.SB.State)
	}
	// Distinct clean remount check: no recovery is involved here.
	roDevice := &scratchDevice{data: qaUninitCopy(device.current)}
	roFS, err := Mount(roDevice, Options{})
	if err != nil {
		t.Fatalf("%s: clean read-only remount after unmount: %v", profileName, err)
	}
	if got := volumeManifest(t, roFS); got != run.newManifest {
		t.Fatalf("%s: clean remount manifest differs from the predeclared new tree", profileName)
	}
	if roDevice.writes != 0 {
		t.Fatalf("%s: clean read-only remount wrote %d times", profileName, roDevice.writes)
	}
	if err := roFS.Unmount(); err != nil {
		t.Fatalf("%s: clean remount unmount: %v", profileName, err)
	}
	if err := verifyVolume(device); err != nil {
		t.Fatalf("%s: volume accounting/ownership after clean unmount: %v", profileName, err)
	}
	// GoOS recovery of both declared cuts against the predeclared outcomes.
	qaUninitCheckRecovery(t, run, run.oldCutImage, false, "incomplete cut at F1+1", true)
	qaUninitCheckRecovery(t, run, run.committedCutImage, true, "committed cut at F2+1", true)
	return run
}

func qaUninitCheckRecovery(t *testing.T, run *qaUninitTargetRun, image []byte, committed bool, label string, idempotent bool) {
	t.Helper()
	var payload []byte
	wantManifest := run.oldManifest
	kind := "incomplete"
	if committed {
		payload = []byte(qaUninitCrashPayload)
		wantManifest = run.newManifest
		kind = "committed"
	}
	dev, fs := recoverAt(t, qaUninitCopy(image))
	manifest := volumeManifest(t, fs)
	recovery := fs.Recovery()
	if err := qaUninitOutcomeError(run.profile, dev.data, manifest, committed, wantManifest, payload, qaUninitDirName); err != nil {
		t.Fatalf("%s: %v (GoOS recovery record %+v)", label, err, recovery)
	}
	if committed {
		qaUninitCheckNewFS(t, fs)
	} else {
		qaUninitCheckOldFS(t, fs)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s: clean unmount after recovery: %v", label, err)
	}
	if err := verifyVolume(dev); err != nil {
		t.Fatalf("%s: volume accounting/ownership after GoOS recovery: %v", label, err)
	}
	if idempotent {
		again, second := recoverAt(t, qaUninitCopy(dev.data))
		secondManifest := volumeManifest(t, second)
		if err := qaUninitOutcomeError(run.profile, again.data, secondManifest, committed, wantManifest, payload, qaUninitDirName); err != nil {
			t.Fatalf("%s: repeated recovery changed the outcome: %v", label, err)
		}
		if err := second.Unmount(); err != nil {
			t.Fatalf("%s: repeated recovery clean unmount: %v", label, err)
		}
		if err := verifyVolume(again); err != nil {
			t.Fatalf("%s: repeated recovery volume accounting/ownership: %v", label, err)
		}
	}
	t.Logf("%s (%s): GoOS recovery yielded the predeclared %s outcome; recovery record %+v; idempotent=%v",
		label, run.profile.Name, kind, recovery, idempotent)
}

// --- R1 export files -------------------------------------------------------

func qaUninitBlocksList(blocks []uint64) string {
	var parts []string
	for _, block := range blocks {
		parts = append(parts, fmt.Sprintf("%d", block))
	}
	return strings.Join(parts, ",")
}

func qaUninitWriteExport(t *testing.T, out, name, kind string, run *qaUninitTargetRun, image []byte, cutIndex int, manifest string) {
	t.Helper()
	profile := run.profile
	lines := []string{
		"case=" + name,
		"kind=" + kind,
		"profile=" + profile.Name,
		fmt.Sprintf("descriptor_size=%d", profile.DescSize),
		fmt.Sprintf("tag_width=%d", profile.TagWidth),
		fmt.Sprintf("journal_incompat=%d", profile.JournalIncompat),
		fmt.Sprintf("journal_csum=%d", run.journalCsum),
		fmt.Sprintf("target_seq=%d", run.targetSeq),
		fmt.Sprintf("data_block=%d", qaUninitFileBlockNum),
		"target_blocks=" + qaUninitBlocksList(profile.TargetBlocks),
		"group=4",
		"group6=6",
		fmt.Sprintf("window_start=%d", run.t0),
		fmt.Sprintf("window_end=%d", run.t1),
		fmt.Sprintf("first_flush_index=%d", run.firstFlush),
		fmt.Sprintf("commit_index=%d", run.commitIndex),
		fmt.Sprintf("second_flush_index=%d", run.secondFlush),
		fmt.Sprintf("first_home_index=%d", run.firstHome),
		fmt.Sprintf("cut_index=%d", cutIndex),
		fmt.Sprintf("journal_super_block=%d", run.journalSuperBlock),
		fmt.Sprintf("journal_start=%d", run.initialJournalStart),
		fmt.Sprintf("descriptor_physical=%d", run.descriptorBlock),
		"descriptor_sha256=" + qaUninitSHA(run.descriptorData),
		fmt.Sprintf("commit_physical=%d", run.commitBlock),
		"commit_sha256=" + qaUninitSHA(run.commitData),
		"commit_header=" + hex.EncodeToString(run.commitData[:12]),
		"group4_pre_flags=3",
		"group4_pre_free_blocks=4096",
		"group4_pre_free_inodes=1024",
		"group4_pre_used_dirs=0",
		"group4_pre_itable_unused=1024",
		"group4_post_flags=0",
		"group4_post_free_blocks=4094",
		"group4_post_free_inodes=1022",
		"group4_post_used_dirs=1",
		"group4_post_itable_unused=1022",
		"group6_flags=3",
		"group6_free_blocks=4096",
		"group6_free_inodes=1024",
		"group6_used_dirs=0",
		"group6_itable_unused=1024",
		fmt.Sprintf("sb_pre_free_blocks=%d", profile.PreSBFreeBlocks),
		fmt.Sprintf("sb_post_free_blocks=%d", profile.PostSBFreeBlocks),
		fmt.Sprintf("sb_pre_free_inodes=%d", profile.PreSBFreeInodes),
		fmt.Sprintf("sb_post_free_inodes=%d", profile.PostSBFreeInodes),
		fmt.Sprintf("block_bitmap_block=%d", profile.BlockBitmap),
		fmt.Sprintf("inode_bitmap_block=%d", profile.InodeBitmap),
		fmt.Sprintf("inode_table_block=%d", profile.InodeTable),
		"dir_inode=4097",
		"file_inode=4098",
		"dir_block=16384",
		"file_block=16385",
		"payload_path=/" + qaUninitDirName + "/payload",
		fmt.Sprintf("payload_size=%d", len(qaUninitCrashPayload)),
		"payload_sha256=" + qaUninitPayloadSHA(qaUninitCrashPayload),
	}
	if err := os.WriteFile(filepath.Join(out, name+".img"), image, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, name+".manifest.tsv"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, name+".meta"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func qaUninitWriteCleanExport(t *testing.T, out string, image []byte, manifest string, journalSuperBlock uint64) {
	t.Helper()
	profile := qaUninitProfileFor(t, "uninit-32")
	lines := []string{
		"case=clean-uninit",
		"kind=clean",
		"profile=" + profile.Name,
		fmt.Sprintf("descriptor_size=%d", profile.DescSize),
		fmt.Sprintf("tag_width=%d", profile.TagWidth),
		fmt.Sprintf("journal_incompat=%d", profile.JournalIncompat),
		"journal_csum=0",
		"group=4",
		"group6=6",
		"group4_post_flags=0",
		"group4_post_free_blocks=4094",
		"group4_post_free_inodes=1022",
		"group4_post_used_dirs=1",
		"group4_post_itable_unused=1022",
		"group6_flags=3",
		"group6_free_blocks=4096",
		"group6_free_inodes=1024",
		"group6_used_dirs=0",
		"group6_itable_unused=1024",
		fmt.Sprintf("sb_post_free_blocks=%d", profile.PostSBFreeBlocks),
		fmt.Sprintf("sb_post_free_inodes=%d", profile.PostSBFreeInodes),
		fmt.Sprintf("block_bitmap_block=%d", profile.BlockBitmap),
		fmt.Sprintf("inode_bitmap_block=%d", profile.InodeBitmap),
		fmt.Sprintf("inode_table_block=%d", profile.InodeTable),
		fmt.Sprintf("journal_super_block=%d", journalSuperBlock),
		"dir_inode=4097",
		"file_inode=4098",
		"dir_block=16384",
		"file_block=16385",
		"payload_path=/" + qaUninitCleanDirName + "/payload",
		fmt.Sprintf("payload_size=%d", len(qaUninitCleanPayload)),
		"payload_sha256=" + qaUninitPayloadSHA(qaUninitCleanPayload),
	}
	if err := os.WriteFile(filepath.Join(out, "clean-uninit.img"), image, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "clean-uninit.manifest.tsv"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "clean-uninit.meta"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
