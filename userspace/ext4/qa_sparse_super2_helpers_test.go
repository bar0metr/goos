package ext4

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// Independent sparse_super2 raw oracle and fixture helpers. Nothing here
// calls the production placement or group-decoding helpers: the geometry,
// backup slots, reserved spans and checksum formulas come from the pinned
// Linux 6.12 / e2fsprogs 1.47.2 contract.
const (
	qaSparseBlockSize   = uint64(4096)
	qaSparseCleanDir    = "qa-sparse-clean"
	qaSparseCrashDir    = "qa-sparse-crash"
	qaSparsePayloadName = "payload"
	qaSparseCleanData   = "sparse_super2 clean payload\n"
	qaSparseCrashData   = "sparse_super2 crash payload\n"
)

var qaSparseFixtureNames = []string{
	"sparse-super2", "sparse-super2-gdt",
	"sparse2-single", "sparse2-pair",
	"sparse2-zero", "sparse2-zero-gdt",
	"sparse2-one", "sparse2-one-gdt",
	"sparse2-two-diff", "sparse2-two-diff-gdt",
	"sparse2-both", "sparse2-both-gdt",
	"nonsparse", "nonsparse-gdt",
	"sparse2-flex", "sparse2-orphan",
}

type qaSparseImage struct {
	Raw            []byte
	BlockSize      uint64
	BlocksCount    uint64
	FirstDataBlock uint64
	BlocksPerGroup uint64
	InodesCount    uint32
	InodesPerGroup uint32
	InodeSize      uint32
	Groups         int
	DescriptorSize int
	DescBlocks     uint64
	ReservedGDT    uint64
	Compat         uint32
	Incompat       uint32
	ROCompat       uint32
	BackupGroups   [2]uint32
	UUID           [16]byte
	ChecksumSeed   uint32
	GDTStart       uint64
	Group          []qaSparseGroup
}

type qaSparseGroup struct {
	BlockBitmap     uint64
	InodeBitmap     uint64
	InodeTable      uint64
	FreeBlocks      uint32
	FreeInodes      uint32
	UsedDirs        uint32
	Flags           uint16
	ItableUnused    uint32
	BlockBitmapCsum uint32
	InodeBitmapCsum uint32
	Checksum        uint16
}

func qaSparseCopy(data []byte) []byte { return append([]byte(nil), data...) }

func qaSparseU16(raw []byte, offset int) uint16 {
	return binary.LittleEndian.Uint16(raw[offset:])
}

func qaSparseU32(raw []byte, offset int) uint32 {
	return binary.LittleEndian.Uint32(raw[offset:])
}

func qaSparsePutU16(raw []byte, offset int, value uint16) {
	binary.LittleEndian.PutUint16(raw[offset:], value)
}

func qaSparsePutU32(raw []byte, offset int, value uint32) {
	binary.LittleEndian.PutUint32(raw[offset:], value)
}

func qaSparseSHA(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func qaSparsePayloadSHA(payload string) string { return qaSparseSHA([]byte(payload)) }

func qaSparseDecode(data []byte) (*qaSparseImage, error) {
	if len(data) < superblockOffset+superblockSize {
		return nil, fmt.Errorf("image shorter than the superblock")
	}
	sb := data[superblockOffset : superblockOffset+superblockSize]
	if qaSparseU16(sb, 0x38) != superMagic {
		return nil, fmt.Errorf("bad ext4 superblock magic")
	}
	image := &qaSparseImage{
		Raw:            data,
		BlockSize:      uint64(1024) << qaSparseU32(sb, 0x18),
		BlocksCount:    uint64(qaSparseU32(sb, 0x4)),
		FirstDataBlock: uint64(qaSparseU32(sb, 0x14)),
		BlocksPerGroup: uint64(qaSparseU32(sb, 0x20)),
		InodesCount:    qaSparseU32(sb, 0x0),
		InodesPerGroup: qaSparseU32(sb, 0x28),
		Compat:         qaSparseU32(sb, 0x5C),
		Incompat:       qaSparseU32(sb, 0x60),
		ROCompat:       qaSparseU32(sb, 0x64),
		BackupGroups:   [2]uint32{qaSparseU32(sb, 0x24C), qaSparseU32(sb, 0x250)},
		ChecksumSeed:   qaSparseU32(sb, 0x270),
		ReservedGDT:    uint64(qaSparseU16(sb, 0xCE)),
	}
	copy(image.UUID[:], sb[0x68:0x78])
	if image.BlockSize != qaSparseBlockSize {
		return nil, fmt.Errorf("block size %d, want the 4 KiB writable fixture profile", image.BlockSize)
	}
	if image.BlocksPerGroup == 0 || image.BlocksCount <= image.FirstDataBlock {
		return nil, fmt.Errorf("invalid blocks/group geometry")
	}
	image.InodeSize = uint32(qaSparseU16(sb, 0x58))
	image.DescriptorSize = 32
	if image.Incompat&incompat64Bit != 0 {
		image.BlocksCount |= uint64(qaSparseU32(sb, 0x150)) << 32
		image.DescriptorSize = int(qaSparseU16(sb, 0xFE))
		if image.DescriptorSize < 32 {
			return nil, fmt.Errorf("invalid descriptor size %d", image.DescriptorSize)
		}
	}
	groups := (image.BlocksCount - image.FirstDataBlock + image.BlocksPerGroup - 1) / image.BlocksPerGroup
	if groups == 0 || groups > maxGroups {
		return nil, fmt.Errorf("group count %d outside the supported bound", groups)
	}
	image.Groups = int(groups)
	image.DescBlocks = (groups*uint64(image.DescriptorSize) + image.BlockSize - 1) / image.BlockSize
	image.GDTStart = image.FirstDataBlock + 1
	for group := 0; group < image.Groups; group++ {
		offset := int(image.GDTStart*image.BlockSize) + group*image.DescriptorSize
		if offset < 0 || offset+image.DescriptorSize > len(data) {
			return nil, fmt.Errorf("group %d descriptor outside image", group)
		}
		raw := data[offset : offset+image.DescriptorSize]
		desc := qaSparseGroup{
			BlockBitmap:     uint64(qaSparseU32(raw, 0)),
			InodeBitmap:     uint64(qaSparseU32(raw, 4)),
			InodeTable:      uint64(qaSparseU32(raw, 8)),
			FreeBlocks:      uint32(qaSparseU16(raw, 0xC)),
			FreeInodes:      uint32(qaSparseU16(raw, 0xE)),
			UsedDirs:        uint32(qaSparseU16(raw, 0x10)),
			Flags:           qaSparseU16(raw, 0x12),
			BlockBitmapCsum: uint32(qaSparseU16(raw, 0x18)),
			InodeBitmapCsum: uint32(qaSparseU16(raw, 0x1A)),
			ItableUnused:    uint32(qaSparseU16(raw, 0x1C)),
			Checksum:        qaSparseU16(raw, 0x1E),
		}
		if image.DescriptorSize >= 64 {
			desc.BlockBitmap |= uint64(qaSparseU32(raw, 0x20)) << 32
			desc.InodeBitmap |= uint64(qaSparseU32(raw, 0x24)) << 32
			desc.InodeTable |= uint64(qaSparseU32(raw, 0x28)) << 32
			desc.FreeBlocks |= uint32(qaSparseU16(raw, 0x2C)) << 16
			desc.FreeInodes |= uint32(qaSparseU16(raw, 0x2E)) << 16
			desc.UsedDirs |= uint32(qaSparseU16(raw, 0x30)) << 16
			desc.ItableUnused |= uint32(qaSparseU16(raw, 0x32)) << 16
			desc.BlockBitmapCsum |= uint32(qaSparseU16(raw, 0x38)) << 16
			desc.InodeBitmapCsum |= uint32(qaSparseU16(raw, 0x3A)) << 16
		}
		image.Group = append(image.Group, desc)
	}
	return image, nil
}

func qaSparseLoad(t testing.TB, data []byte) *qaSparseImage {
	t.Helper()
	image, err := qaSparseDecode(data)
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func (image *qaSparseImage) blockBytes(data []byte, block uint64) ([]byte, error) {
	offset := block * image.BlockSize
	if block >= image.BlocksCount || offset+image.BlockSize > uint64(len(data)) {
		return nil, fmt.Errorf("block %d outside the %d-block image", block, image.BlocksCount)
	}
	return data[offset : offset+image.BlockSize], nil
}

func (image *qaSparseImage) groupStart(group int) uint64 {
	return image.FirstDataBlock + uint64(group)*image.BlocksPerGroup
}

func (image *qaSparseImage) groupBlocks(group int) uint64 {
	start := image.groupStart(group)
	if start >= image.BlocksCount {
		return 0
	}
	remain := image.BlocksCount - start
	if remain > image.BlocksPerGroup {
		return image.BlocksPerGroup
	}
	return remain
}

func qaSparsePowerOf(value uint64, base uint64) bool {
	if value == 0 {
		return false
	}
	for value%base == 0 {
		value /= base
	}
	return value == 1
}

// qaSparseClassicSuper reports whether the classic sparse_super rule places
// a superblock copy in group. It is used only to show which groups differ
// under the explicit sparse_super2 slots.
func qaSparseClassicSuper(group uint64) bool {
	if group <= 1 {
		return true
	}
	if group&1 == 0 {
		return false
	}
	return qaSparsePowerOf(group, 3) || qaSparsePowerOf(group, 5) || qaSparsePowerOf(group, 7)
}

// qaSparseHasSuper is the pinned Linux/ext2fs placement rule, implemented
// directly from raw feature bits and slots.
func qaSparseHasSuper(image *qaSparseImage, group uint64) bool {
	if group == 0 {
		return true
	}
	if image.Compat&compatSparseSuper2 != 0 {
		return group == uint64(image.BackupGroups[0]) || group == uint64(image.BackupGroups[1])
	}
	if group <= 1 || image.ROCompat&roCompatSparseSuper == 0 {
		return true
	}
	return qaSparseClassicSuper(group)
}

// qaSparseSpan returns the checked [first,last) range reserved for the
// superblock, descriptor-table copy and reserved GDT blocks in group.
func qaSparseSpan(image *qaSparseImage, group int) (uint64, uint64, bool) {
	if group < 0 || group >= image.Groups {
		return 0, 0, false
	}
	start := image.groupStart(group)
	length, ok := qaSparseAddOK(1, image.DescBlocks)
	if !ok {
		return 0, 0, false
	}
	if length, ok = qaSparseAddOK(length, image.ReservedGDT); !ok {
		return 0, 0, false
	}
	end, ok := qaSparseAddOK(start, length)
	if !ok || end > image.BlocksCount {
		return 0, 0, false
	}
	if group != 0 && end-start > image.groupBlocks(group) {
		return 0, 0, false
	}
	return start, end, true
}

func qaSparseAddOK(a, b uint64) (uint64, bool) {
	sum := a + b
	if sum < a {
		return 0, false
	}
	return sum, true
}

func qaSparseExpectedSlots(t testing.TB, name string, groups int) ([2]uint32, bool) {
	t.Helper()
	switch name {
	case "sparse-super2", "sparse-super2-gdt":
		return [2]uint32{1, 7}, true
	case "sparse2-single":
		return [2]uint32{0, 0}, true
	case "sparse2-pair", "sparse2-one", "sparse2-one-gdt":
		return [2]uint32{0, 1}, true
	case "sparse2-zero", "sparse2-zero-gdt":
		return [2]uint32{0, 0}, true
	case "sparse2-two-diff", "sparse2-two-diff-gdt",
		"sparse2-both", "sparse2-both-gdt", "sparse2-flex", "sparse2-orphan":
		if groups < 3 {
			t.Fatalf("%s: %d groups cannot carry two distinct backup groups", name, groups)
		}
		return [2]uint32{1, uint32(groups - 1)}, true
	case "nonsparse", "nonsparse-gdt":
		return [2]uint32{}, false
	default:
		t.Fatalf("unknown sparse_super2 fixture %q", name)
		return [2]uint32{}, false
	}
}

func qaSparseIsGDT(name string) bool {
	switch name {
	case "sparse-super2-gdt", "sparse2-zero-gdt", "sparse2-one-gdt",
		"sparse2-two-diff-gdt", "sparse2-both-gdt", "nonsparse-gdt", "sparse2-orphan":
		return true
	}
	return false
}

// --- Independent checksum formulas ----------------------------------------

func qaSparseCRC32C(crc uint32, data []byte) uint32 {
	for _, value := range data {
		crc ^= uint32(value)
		for bit := 0; bit < 8; bit++ {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0x82F63B78
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

func qaSparseCRC16(crc uint16, data []byte) uint16 {
	for _, value := range data {
		crc ^= uint16(value)
		for bit := 0; bit < 8; bit++ {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0xA001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

func qaSparseHasMetadataCsum(image *qaSparseImage) bool {
	return image.ROCompat&roCompatMetadataCsum != 0
}

func qaSparseHasGDTCsum(image *qaSparseImage) bool {
	return image.ROCompat&roCompatGDTCsum != 0
}

func qaSparseSeed(image *qaSparseImage) uint32 {
	if image.Incompat&incompatCsumSeed != 0 {
		return image.ChecksumSeed
	}
	return qaSparseCRC32C(^uint32(0), image.UUID[:])
}

func qaSparseDescriptorChecksum(image *qaSparseImage, group int, raw []byte) uint16 {
	number := make([]byte, 4)
	binary.LittleEndian.PutUint32(number, uint32(group))
	if qaSparseHasMetadataCsum(image) {
		crc := qaSparseCRC32C(qaSparseSeed(image), number)
		crc = qaSparseCRC32C(crc, raw[:0x1E])
		crc = qaSparseCRC32C(crc, []byte{0, 0})
		crc = qaSparseCRC32C(crc, raw[0x20:])
		return uint16(crc)
	}
	if qaSparseHasGDTCsum(image) {
		crc := qaSparseCRC16(0xFFFF, image.UUID[:])
		crc = qaSparseCRC16(crc, number)
		crc = qaSparseCRC16(crc, raw[:0x1E])
		if len(raw) > 0x20 {
			crc = qaSparseCRC16(crc, raw[0x20:])
		}
		return crc
	}
	return 0
}

func (image *qaSparseImage) descriptorRaw(data []byte, group int) ([]byte, error) {
	if group < 0 || group >= image.Groups {
		return nil, fmt.Errorf("group %d outside image", group)
	}
	offset := int(image.GDTStart*image.BlockSize) + group*image.DescriptorSize
	return data[offset : offset+image.DescriptorSize], nil
}

// qaSparseResealDescriptor recomputes one descriptor checksum from the
// pinned formulas. Bitmap checksums are not touched.
func qaSparseResealDescriptor(t testing.TB, data []byte, group int) {
	t.Helper()
	image := qaSparseLoad(t, data)
	raw, err := image.descriptorRaw(data, group)
	if err != nil {
		t.Fatal(err)
	}
	qaSparsePutU16(raw, 0x1E, qaSparseDescriptorChecksum(image, group, raw))
}

func qaSparseResealAllDescriptors(t testing.TB, data []byte) {
	t.Helper()
	image := qaSparseLoad(t, data)
	for group := 0; group < image.Groups; group++ {
		raw, err := image.descriptorRaw(data, group)
		if err != nil {
			t.Fatal(err)
		}
		qaSparsePutU16(raw, 0x1E, qaSparseDescriptorChecksum(image, group, raw))
	}
}

func qaSparseResealSB(t testing.TB, data []byte) {
	t.Helper()
	image := qaSparseLoad(t, data)
	sb := data[superblockOffset : superblockOffset+superblockSize]
	if qaSparseHasMetadataCsum(image) {
		qaSparsePutU32(sb, 0x3FC, qaSparseCRC32C(^uint32(0), sb[:0x3FC]))
	}
}

func qaSparseSetSlots(t testing.TB, data []byte, slots [2]uint32) {
	t.Helper()
	image := qaSparseLoad(t, data)
	if qaSparseHasMetadataCsum(image) {
		sb := data[superblockOffset : superblockOffset+superblockSize]
		qaSparsePutU32(sb, 0x24C, slots[0])
		qaSparsePutU32(sb, 0x250, slots[1])
		qaSparseResealSB(t, data)
		return
	}
	sb := data[superblockOffset : superblockOffset+superblockSize]
	qaSparsePutU32(sb, 0x24C, slots[0])
	qaSparsePutU32(sb, 0x250, slots[1])
}

func qaSparseSetPrimarySBFields(t testing.TB, data []byte, fields func(sb []byte)) {
	t.Helper()
	qaSparseLoad(t, data)
	sb := data[superblockOffset : superblockOffset+superblockSize]
	fields(sb)
	qaSparseResealSB(t, data)
}

// qaSparseBitmap reads the raw block bitmap of group.
func qaSparseBitmap(t testing.TB, data []byte, image *qaSparseImage, group int) []byte {
	t.Helper()
	if group < 0 || group >= image.Groups {
		t.Fatalf("group %d outside image", group)
	}
	block := image.Group[group].BlockBitmap
	raw, err := image.blockBytes(data, block)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func qaSparseBitmapBits(t testing.TB, data []byte, image *qaSparseImage, group int) []byte {
	t.Helper()
	bits := make([]byte, int(image.BlockSize))
	copy(bits, qaSparseBitmap(t, data, image, group))
	return bits
}

func qaSparseBit(bitmap []byte, bit uint64) bool {
	return bitmap[bit/8]&(1<<(bit%8)) != 0
}

func qaSparseSetBit(bitmap []byte, bit uint64)   { bitmap[bit/8] |= 1 << (bit % 8) }
func qaSparseClearBit(bitmap []byte, bit uint64) { bitmap[bit/8] &^= 1 << (bit % 8) }

// qaSparseClearBlockBitmapBit clears one relative bit of a group's block
// bitmap and keeps the descriptor and bitmap CRC32C fields valid.
func qaSparseClearBlockBitmapBit(t testing.TB, data []byte, group int, bit uint64) {
	t.Helper()
	image := qaSparseLoad(t, data)
	bitmap := qaSparseBitmap(t, data, image, group)
	if !qaSparseBit(bitmap, bit) {
		t.Fatalf("group %d block bitmap bit %d is already clear", group, bit)
	}
	qaSparseClearBit(bitmap, bit)
	raw, err := image.descriptorRaw(data, group)
	if err != nil {
		t.Fatal(err)
	}
	if qaSparseHasMetadataCsum(image) {
		crc := qaSparseCRC32C(qaSparseSeed(image), bitmap[:image.BlocksPerGroup/8])
		qaSparsePutU16(raw, 0x18, uint16(crc))
		if image.DescriptorSize >= 64 {
			qaSparsePutU16(raw, 0x38, uint16(crc>>16))
		}
	}
	qaSparsePutU16(raw, 0x1E, qaSparseDescriptorChecksum(image, group, raw))
}

// qaSparseSwapBlockBitmapBits moves one allocated bit to a free bit so the
// free count stays consistent and a deeper protected-metadata check is
// reached. It keeps the bitmap CRC32C and descriptor checksum valid.
func qaSparseSwapBlockBitmapBits(t testing.TB, data []byte, group int, allocated, free uint64) {
	t.Helper()
	image := qaSparseLoad(t, data)
	bitmap := qaSparseBitmap(t, data, image, group)
	if !qaSparseBit(bitmap, allocated) {
		t.Fatalf("group %d block bitmap bit %d is not allocated", group, allocated)
	}
	if qaSparseBit(bitmap, free) {
		t.Fatalf("group %d block bitmap replacement bit %d is already allocated", group, free)
	}
	qaSparseClearBit(bitmap, allocated)
	qaSparseSetBit(bitmap, free)
	raw, err := image.descriptorRaw(data, group)
	if err != nil {
		t.Fatal(err)
	}
	if qaSparseHasMetadataCsum(image) {
		crc := qaSparseCRC32C(qaSparseSeed(image), bitmap[:image.BlocksPerGroup/8])
		qaSparsePutU16(raw, 0x18, uint16(crc))
		if image.DescriptorSize >= 64 {
			qaSparsePutU16(raw, 0x38, uint16(crc>>16))
		}
	}
	qaSparsePutU16(raw, 0x1E, qaSparseDescriptorChecksum(image, group, raw))
}

// qaSparseChecksums validates every checksum family of the 4 KiB profiles
// directly from raw bytes.
func qaSparseChecksums(t testing.TB, data []byte) {
	t.Helper()
	image := qaSparseLoad(t, data)
	sb := data[superblockOffset : superblockOffset+superblockSize]
	if qaSparseU16(sb, 0x5A) != 0 {
		t.Fatalf("primary superblock s_block_group_nr=%d, want 0", qaSparseU16(sb, 0x5A))
	}
	if qaSparseHasMetadataCsum(image) {
		if got, want := qaSparseU32(sb, 0x3FC), qaSparseCRC32C(^uint32(0), sb[:0x3FC]); got != want {
			t.Fatalf("primary superblock checksum %#x, want %#x", got, want)
		}
	} else if qaSparseHasGDTCsum(image) {
		if got := qaSparseU32(sb, 0x3FC); got != 0 {
			t.Fatalf("GDT_CSUM-only primary superblock checksum field %#x is not zero", got)
		}
	}
	for group := 0; group < image.Groups; group++ {
		desc := image.Group[group]
		raw, err := image.descriptorRaw(data, group)
		if err != nil {
			t.Fatal(err)
		}
		if qaSparseHasMetadataCsum(image) || qaSparseHasGDTCsum(image) {
			want := qaSparseDescriptorChecksum(image, group, raw)
			if desc.Checksum != want {
				t.Fatalf("group %d descriptor checksum %#x, want %#x", group, desc.Checksum, want)
			}
		}
		if qaSparseHasMetadataCsum(image) {
			if desc.Flags&groupBlockUninit == 0 {
				bitmap := qaSparseBitmap(t, data, image, group)
				want := qaSparseCRC32C(qaSparseSeed(image), bitmap[:image.BlocksPerGroup/8])
				if desc.BlockBitmapCsum != want {
					t.Fatalf("group %d block bitmap checksum %#x, want %#x", group, desc.BlockBitmapCsum, want)
				}
			}
			if desc.Flags&groupInodeUninit == 0 {
				raw, err := image.blockBytes(data, desc.InodeBitmap)
				if err != nil {
					t.Fatal(err)
				}
				want := qaSparseCRC32C(qaSparseSeed(image), raw[:image.InodesPerGroup/8])
				if desc.InodeBitmapCsum != want {
					t.Fatalf("group %d inode bitmap checksum %#x, want %#x", group, desc.InodeBitmapCsum, want)
				}
			}
		} else if desc.BlockBitmapCsum != 0 || desc.InodeBitmapCsum != 0 {
			t.Fatalf("GDT_CSUM-only group %d carries CRC32C bitmap checksum fields %#x/%#x", group, desc.BlockBitmapCsum, desc.InodeBitmapCsum)
		}
	}
	for group := 1; group < image.Groups; group++ {
		if !qaSparseHasSuper(image, uint64(group)) {
			continue
		}
		raw, err := image.blockBytes(data, image.groupStart(group))
		if err != nil {
			t.Fatal(err)
		}
		sb := raw[:superblockSize]
		if qaSparseU16(sb, 0x38) != superMagic {
			t.Fatalf("group %d backup superblock magic missing", group)
		}
		if got := qaSparseU16(sb, 0x5A); got != uint16(group) {
			t.Fatalf("group %d backup superblock s_block_group_nr=%d", group, got)
		}
		if qaSparseHasMetadataCsum(image) {
			if got, want := qaSparseU32(sb, 0x3FC), qaSparseCRC32C(^uint32(0), sb[:0x3FC]); got != want {
				t.Fatalf("group %d backup superblock checksum %#x, want %#x", group, got, want)
			}
		} else if got := qaSparseU32(sb, 0x3FC); got != 0 {
			t.Fatalf("group %d GDT_CSUM-only backup superblock checksum field %#x is not zero", group, got)
		}
	}
}

// qaSparseBackupRegions returns [start,end) block ranges of backup
// superblocks and descriptor copies (reserved spans, excluding group 0).
func qaSparseBackupRegions(t testing.TB, data []byte) [][2]uint64 {
	t.Helper()
	image := qaSparseLoad(t, data)
	var regions [][2]uint64
	for group := 1; group < image.Groups; group++ {
		if !qaSparseHasSuper(image, uint64(group)) {
			continue
		}
		first, last, ok := qaSparseSpan(image, group)
		if !ok {
			t.Fatalf("group %d reserved span does not fit", group)
		}
		regions = append(regions, [2]uint64{first, last})
	}
	return regions
}

// qaSparseBackupsUnchanged requires every nonzero-group superblock and GDT
// copy region to be byte-identical in before and after.
func qaSparseBackupsUnchanged(t testing.TB, before, after []byte) {
	t.Helper()
	regions := qaSparseBackupRegions(t, before)
	afterRegions := qaSparseBackupRegions(t, after)
	if len(regions) != len(afterRegions) {
		t.Fatalf("backup region count changed: before=%d after=%d", len(regions), len(afterRegions))
	}
	for index := range regions {
		if regions[index] != afterRegions[index] {
			t.Fatalf("backup region %d changed location: %v -> %v", index, regions[index], afterRegions[index])
		}
		first, last := regions[index][0], regions[index][1]
		if !bytes.Equal(before[first*qaSparseBlockSize:last*qaSparseBlockSize], after[first*qaSparseBlockSize:last*qaSparseBlockSize]) {
			t.Fatalf("backup metadata region [%d,%d) changed (ordinary writes must keep backup copies as mkfs made them)", first, last)
		}
	}
}

func qaSparsePrimaryFreeCounts(t testing.TB, data []byte) (uint64, uint32) {
	t.Helper()
	image := qaSparseLoad(t, data)
	sb := data[superblockOffset : superblockOffset+superblockSize]
	freeBlocks := uint64(qaSparseU32(sb, 0xC))
	if image.Incompat&incompat64Bit != 0 {
		freeBlocks |= uint64(qaSparseU32(sb, 0x158)) << 32
	}
	return freeBlocks, qaSparseU32(sb, 0x10)
}

func qaSparseSBState(t testing.TB, data []byte) (state uint16, incompat uint32) {
	t.Helper()
	qaSparseLoad(t, data)
	sb := data[superblockOffset : superblockOffset+superblockSize]
	return qaSparseU16(sb, 0x3A), qaSparseU32(sb, 0x60)
}

func qaSparseStateClean(t testing.TB, data []byte) {
	t.Helper()
	state, incompat := qaSparseSBState(t, data)
	if state&stateValid == 0 {
		t.Fatalf("superblock state %#x does not mark the volume clean", state)
	}
	if incompat&incompatRecover != 0 {
		t.Fatalf("clean image still has needs_recovery set")
	}
	qaSparseChecksums(t, data)
}

// qaSparseExpectCleanRefusal asserts that both read-only and writable mounts
// of a clean-journal image fail as corrupt with the specific reason, without
// a device write and without changing a byte.
func qaSparseExpectCleanRefusal(t testing.TB, data []byte, reason string) {
	t.Helper()
	for _, writable := range []bool{false, true} {
		device := &scratchDevice{data: qaSparseCopy(data)}
		options := Options{}
		if writable {
			options = Options{Writable: true, Clock: testClock()}
		}
		fs, err := Mount(device, options)
		if fs != nil {
			_ = fs.Unmount()
			t.Fatalf("writable=%v mount unexpectedly succeeded", writable)
		}
		if KindOf(err) != KindCorrupt {
			t.Fatalf("writable=%v mount error = %v, want corrupt", writable, err)
		}
		if reason != "" && !strings.Contains(err.Error(), reason) {
			t.Fatalf("writable=%v mount error %q does not name %q", writable, err, reason)
		}
		if device.writes != 0 {
			t.Fatalf("writable=%v rejected mount wrote %d times", writable, device.writes)
		}
		if !bytes.Equal(device.data, data) {
			t.Fatalf("writable=%v rejected mount changed image bytes", writable)
		}
	}
}

// qaSparseExpectWritableRefusal is for damage that validateGroups accepts
// but verifyGroupCounts detects on a writable mount (protected bitmap bits).
func qaSparseExpectWritableRefusal(t testing.TB, data []byte, reason string) {
	t.Helper()
	device := &scratchDevice{data: qaSparseCopy(data)}
	fs, err := Mount(device, Options{Writable: true, Clock: testClock()})
	if fs != nil {
		_ = fs.Unmount()
		t.Fatalf("writable mount unexpectedly succeeded")
	}
	if KindOf(err) != KindCorrupt {
		t.Fatalf("writable mount error = %v, want corrupt", err)
	}
	if reason != "" && !strings.Contains(err.Error(), reason) {
		t.Fatalf("writable mount error %q does not name %q", err, reason)
	}
	if device.writes != 0 {
		t.Fatalf("rejected writable mount wrote %d times", device.writes)
	}
	if !bytes.Equal(device.data, data) {
		t.Fatalf("rejected writable mount changed image bytes")
	}
}

func (image *qaSparseImage) inodeTableBlocks() uint64 {
	return uint64(image.InodesPerGroup) * uint64(image.InodeSize) / image.BlockSize
}

// qaSparseMetadataBlock reports whether block belongs to any group's block
// bitmap, inode bitmap or inode table.
func qaSparseMetadataBlock(image *qaSparseImage, block uint64) bool {
	itable := image.inodeTableBlocks()
	for _, desc := range image.Group {
		if block == desc.BlockBitmap || block == desc.InodeBitmap {
			return true
		}
		if block >= desc.InodeTable && block < desc.InodeTable+itable {
			return true
		}
	}
	return false
}

// --- Export manifest literals ---------------------------------------------

// qaSparseBaselineManifest is the committed control tree of the two reused
// sparse-super2 fixtures: /keep.txt and /dir/child.txt.
func qaSparseBaselineLines() []string {
	return []string{
		"dir\t./dir",
		"file\t./dir/child.txt\t14\t9e190a76bf88563e1e97198580fd6e04ff56a150fa797e72f920a5a1b6e35b39",
		"file\t./keep.txt\t17\t9c5397f546285679818416432350dc79f23d98ac77324b96443c4751b6392903",
	}
}

// qaSparseManifest returns the predeclared export manifest: old baseline,
// committed/new crash workload or the clean control workload.
func qaSparseManifest(kind string) string {
	lines := append([]string(nil), qaSparseBaselineLines()...)
	switch kind {
	case "old", "incomplete":
	case "new", "committed":
		lines = append(lines,
			"dir\t./"+qaSparseCrashDir,
			fmt.Sprintf("file\t./%s/%s\t%d\t%s", qaSparseCrashDir, qaSparsePayloadName, len(qaSparseCrashData), qaSparsePayloadSHA(qaSparseCrashData)))
	case "clean":
		lines = append(lines,
			"dir\t./"+qaSparseCleanDir,
			fmt.Sprintf("file\t./%s/%s\t%d\t%s", qaSparseCleanDir, qaSparsePayloadName, len(qaSparseCleanData), qaSparsePayloadSHA(qaSparseCleanData)))
	default:
		panic("unknown sparse_super2 manifest kind " + kind)
	}
	sort.Slice(lines, func(a, b int) bool { return manifestPath(lines[a]) < manifestPath(lines[b]) })
	return strings.Join(lines, "\n") + "\n"
}
