package ext4

// QA helpers for the M8a orphan_file tests. The raw readers follow the
// published ext4 layout and deliberately do not call the orphan-file decoder
// under test: checksum checks below are computed from the superblock UUID,
// inode number and generation, physical block number and slot bytes.

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"sort"
	"testing"
)

const (
	qaOrphanCompatFile     = 0x1000
	qaOrphanROPresent      = 0x10000
	qaOrphanBlockMagic     = 0x0b10ca04
	qaOrphanMaxBlocks      = 512
	qaMetadataCsumRO       = 0x400
	qaMetadataCsumSeedInco = 0x2000
)

var qaOrphanCRCTable = crc32.MakeTable(crc32.Castagnoli)

type qaOrphanSlot struct {
	block int
	index int
	inode uint32
	phys  uint64
}

type qaOrphanState struct {
	blockSize int
	inode     uint32
	inodeRaw  []byte
	blocks    []uint64 // logical block -> physical block
	content   []byte
	slots     []qaOrphanSlot
}

func qaRawCRC32C(crc uint32, data []byte) uint32 {
	return ^crc32.Update(^crc, qaOrphanCRCTable, data)
}

func qaRawLE32(value uint32) []byte {
	var out [4]byte
	binary.LittleEndian.PutUint32(out[:], value)
	return out[:]
}

func qaRawLE64(value uint64) []byte {
	var out [8]byte
	binary.LittleEndian.PutUint64(out[:], value)
	return out[:]
}

func qaOrphanFeatureBits(data []byte) (compat, incompat, roCompat uint32, state uint16, lastOrphan, inode uint32) {
	sb := data[superblockOffset : superblockOffset+superblockSize]
	return le32(sb, 0x5C), le32(sb, 0x60), le32(sb, 0x64), le16(sb, 0x3A), le32(sb, 0xE8), le32(sb, 0x280)
}

func qaRawInodeBytes(t testing.TB, data []byte, number uint32) []byte {
	t.Helper()
	_, inodeSize, _, _, _ := qaGeometry(t, data)
	offset := qaRawInodeOffset(t, data, number)
	if offset < 0 || offset+inodeSize > len(data) {
		t.Fatalf("raw inode %d at %d is outside the image", number, offset)
	}
	return data[offset : offset+inodeSize]
}

func qaRawExtentMapping(t testing.TB, data, inodeRaw []byte, blockSize int) map[uint32]uint64 {
	t.Helper()
	if len(inodeRaw) < 0x28+12 || le16(inodeRaw, 0x28) != 0xF30A {
		t.Fatalf("inode has no inline extent header")
	}
	totalBlocks := uint64(le32(data[superblockOffset:], 0x4))
	mapping := make(map[uint32]uint64)
	var walk func(node []byte, depth int)
	walk = func(node []byte, depth int) {
		if len(node) < 12 || le16(node, 0) != 0xF30A {
			t.Fatalf("extent node has no magic")
		}
		if got := int(le16(node, 6)); got != depth {
			t.Fatalf("extent node depth %d, want %d", got, depth)
		}
		count := int(le16(node, 2))
		if count < 0 || 12+count*12 > len(node) {
			t.Fatalf("extent node entry count %d outside %d bytes", count, len(node))
		}
		if depth == 0 {
			for index := 0; index < count; index++ {
				entry := node[12+index*12:]
				logical := le32(entry, 0)
				length := uint32(le16(entry, 4))
				if length&0x8000 != 0 {
					length &^= 0x8000
				}
				start := uint64(le32(entry, 8)) | uint64(le16(entry, 6))<<32
				if length == 0 || length > 32768 {
					t.Fatalf("extent %d has impossible length %d", index, length)
				}
				for at := uint32(0); at < length; at++ {
					block := start + uint64(at)
					if block >= totalBlocks {
						t.Fatalf("extent maps logical block %d to block %d outside volume", logical+at, block)
					}
					if _, exists := mapping[logical+at]; exists {
						t.Fatalf("extent maps logical block %d twice", logical+at)
					}
					mapping[logical+at] = block
				}
			}
			return
		}
		if depth > 5 {
			t.Fatalf("extent depth %d is too large", depth)
		}
		for index := 0; index < count; index++ {
			entry := node[12+index*12:]
			child := uint64(le32(entry, 4)) | uint64(le16(entry, 8))<<32
			if child == 0 || child >= totalBlocks {
				t.Fatalf("extent index block %d is outside volume", child)
			}
			offset := int(child) * blockSize
			walk(data[offset:offset+blockSize], depth-1)
		}
	}
	walk(inodeRaw[0x28:], int(le16(inodeRaw, 0x2E)))
	return mapping
}

func qaRawFileBlocks(t testing.TB, data []byte, number uint32) []uint64 {
	t.Helper()
	blockSize, _, _, _, _ := qaGeometry(t, data)
	raw := qaRawInodeBytes(t, data, number)
	size := uint64(le32(raw, 4)) | uint64(le32(raw, 0x6C))<<32
	if size%uint64(blockSize) != 0 {
		t.Fatalf("inode %d size %d is not block aligned", number, size)
	}
	mapping := qaRawExtentMapping(t, data, raw, blockSize)
	out := make([]uint64, int(size)/blockSize)
	for logical := range out {
		phys, ok := mapping[uint32(logical)]
		if !ok {
			t.Fatalf("inode %d logical block %d is unmapped", number, logical)
		}
		out[logical] = phys
	}
	return out
}

func qaRawPathBlocks(t testing.TB, data []byte, path string) []uint64 {
	t.Helper()
	return qaRawFileBlocks(t, data, qaRawInodeForPath(t, data, path))
}

func qaRawReadPath(t testing.TB, data []byte, path string) []byte {
	t.Helper()
	blockSize, _, _, _, _ := qaGeometry(t, data)
	number := qaRawInodeForPath(t, data, path)
	raw := qaRawInodeBytes(t, data, number)
	size := uint64(le32(raw, 4)) | uint64(le32(raw, 0x6C))<<32
	if size == 0 {
		return nil
	}
	mapping := qaRawExtentMapping(t, data, raw, blockSize)
	out := make([]byte, int(size))
	for logical := 0; uint64(logical)*uint64(blockSize) < size; logical++ {
		phys, ok := mapping[uint32(logical)]
		if !ok {
			t.Fatalf("path %s logical block %d is unmapped", path, logical)
		}
		start := int(phys) * blockSize
		offset := logical * blockSize
		copy(out[offset:], data[start:start+blockSize])
	}
	return out
}

func qaRawInodeFacts(t testing.TB, data []byte, number uint32) (mode, links uint16, blocks512, size uint64) {
	t.Helper()
	raw := qaRawInodeBytes(t, data, number)
	return le16(raw, 0), le16(raw, 0x1A),
		uint64(le32(raw, 0x1C)) | uint64(le16(raw, 0x74))<<32,
		uint64(le32(raw, 4)) | uint64(le32(raw, 0x6C))<<32
}

func qaRawChecksumSeed(t testing.TB, data []byte) uint32 {
	t.Helper()
	sb := data[superblockOffset : superblockOffset+superblockSize]
	if le32(sb, 0x60)&qaMetadataCsumSeedInco != 0 {
		return le32(sb, 0x270)
	}
	return qaRawCRC32C(^uint32(0), sb[0x68:0x78])
}

// qaOrphanBlockChecksum is the independent orphan-block checksum: inode
// csum seed, little-endian 64-bit physical block number, then slot bytes.
func qaOrphanBlockChecksum(t testing.TB, data []byte, inode uint32, physical uint64, block []byte) uint32 {
	t.Helper()
	blockSize, _, _, _, _ := qaGeometry(t, data)
	if len(block) != blockSize || blockSize < 12 {
		t.Fatalf("orphan block size %d", len(block))
	}
	raw := qaRawInodeBytes(t, data, inode)
	generation := le32(raw, 0x64)
	seed := qaRawChecksumSeed(t, data)
	seed = qaRawCRC32C(seed, qaRawLE32(inode))
	seed = qaRawCRC32C(seed, qaRawLE32(generation))
	crc := qaRawCRC32C(seed, qaRawLE64(physical))
	return qaRawCRC32C(crc, block[:blockSize-8])
}

func qaOrphanStateAt(t testing.TB, data []byte) qaOrphanState {
	t.Helper()
	blockSize, _, _, _, _ := qaGeometry(t, data)
	if blockSize != 4096 {
		t.Fatalf("orphan QA fixtures use 4096-byte blocks, got %d", blockSize)
	}
	compat, _, _, _, _, inode := qaOrphanFeatureBits(data)
	if compat&qaOrphanCompatFile == 0 || inode == 0 {
		t.Fatalf("image lacks orphan_file feature or inode: compat=%#x inode=%d", compat, inode)
	}
	raw := qaRawInodeBytes(t, data, inode)
	mode, _, _, size := qaRawInodeFacts(t, data, inode)
	if mode&0xF000 != 0x8000 {
		t.Fatalf("orphan inode %d mode %#o is not regular", inode, mode)
	}
	if size == 0 || size%uint64(blockSize) != 0 {
		t.Fatalf("orphan inode %d size %d is not a positive block multiple", inode, size)
	}
	blocks := int(size) / blockSize
	if blocks > qaOrphanMaxBlocks {
		t.Fatalf("orphan inode %d has %d blocks, above %d", inode, blocks, qaOrphanMaxBlocks)
	}
	mapping := qaRawExtentMapping(t, data, raw, blockSize)
	out := qaOrphanState{blockSize: blockSize, inode: inode, inodeRaw: raw, blocks: make([]uint64, blocks)}
	out.content = make([]byte, int(size))
	_, _, roCompat, _, _, _ := qaOrphanFeatureBits(data)
	metadataCsum := roCompat&qaMetadataCsumRO != 0
	for logical := 0; logical < blocks; logical++ {
		phys, ok := mapping[uint32(logical)]
		if !ok {
			t.Fatalf("orphan inode %d logical block %d is unmapped", inode, logical)
		}
		out.blocks[logical] = phys
		start := int(phys) * blockSize
		if start < 0 || start+blockSize > len(data) {
			t.Fatalf("orphan block %d physical %d is outside image", logical, phys)
		}
		block := data[start : start+blockSize]
		copy(out.content[logical*blockSize:], block)
		if magic := le32(block, blockSize-8); magic != qaOrphanBlockMagic {
			t.Fatalf("orphan block %d has magic %#x", logical, magic)
		}
		if metadataCsum {
			stored := le32(block, blockSize-4)
			want := qaOrphanBlockChecksum(t, data, inode, phys, block)
			if stored != want {
				t.Fatalf("orphan block %d checksum %#x, want %#x", logical, stored, want)
			}
		}
		for slot := 0; slot < (blockSize-8)/4; slot++ {
			if value := le32(block, slot*4); value != 0 {
				out.slots = append(out.slots, qaOrphanSlot{block: logical, index: slot, inode: value, phys: phys})
			}
		}
	}
	sort.Slice(out.slots, func(a, b int) bool {
		if out.slots[a].block != out.slots[b].block {
			return out.slots[a].block < out.slots[b].block
		}
		return out.slots[a].index < out.slots[b].index
	})
	return out
}

func qaOrphanSlotFor(slots []qaOrphanSlot, inode uint32) (qaOrphanSlot, bool) {
	for _, slot := range slots {
		if slot.inode == inode {
			return slot, true
		}
	}
	return qaOrphanSlot{}, false
}

func qaOrphanEmptySlot(t testing.TB, state qaOrphanState) (int, int) {
	t.Helper()
	used := map[[2]int]bool{}
	for _, slot := range state.slots {
		used[[2]int{slot.block, slot.index}] = true
	}
	perBlock := (state.blockSize - 8) / 4
	for block := 0; block < len(state.blocks); block++ {
		for index := 0; index < perBlock; index++ {
			if !used[[2]int{block, index}] {
				return block, index
			}
		}
	}
	t.Fatalf("orphan file has no empty slot")
	return 0, 0
}

func qaOrphanSeal(t testing.TB, data []byte, physical uint64) {
	t.Helper()
	blockSize, _, _, _, _ := qaGeometry(t, data)
	_, _, roCompat, _, _, inode := qaOrphanFeatureBits(data)
	if roCompat&qaMetadataCsumRO == 0 {
		return
	}
	start := int(physical) * blockSize
	block := data[start : start+blockSize]
	putLE32(block[blockSize-4:], qaOrphanBlockChecksum(t, data, inode, physical, block))
}

func qaOrphanWriteSlot(t testing.TB, data []byte, block, index int, value uint32) {
	t.Helper()
	state := qaOrphanStateAt(t, data)
	if block < 0 || block >= len(state.blocks) {
		t.Fatalf("orphan block %d outside %d", block, len(state.blocks))
	}
	if index < 0 || index >= (state.blockSize-8)/4 {
		t.Fatalf("orphan slot %d outside block", index)
	}
	physical := state.blocks[block]
	start := int(physical) * state.blockSize
	putLE32(data[start+index*4:], value)
	qaOrphanSeal(t, data, physical)
}

func qaResealSuperblockData(data []byte) {
	sb := data[superblockOffset : superblockOffset+superblockSize]
	putLE32(sb[0x3FC:], qaRawCRC32C(^uint32(0), sb[:0x3FC]))
}

// qaResealOrphanInode repairs the inode checksum after changing a field other
// than the checksum itself. base is an uncorrupted image used only to obtain
// the existing inode checksum seed and extra-isize through current helpers.
func qaResealOrphanInode(t testing.TB, base, data []byte) {
	t.Helper()
	dev := &scratchDevice{data: append([]byte(nil), base...)}
	fs, err := Mount(dev, Options{})
	if err != nil {
		t.Fatalf("read-only base mount for inode reseal: %v", err)
	}
	_, _, _, _, _, number := qaOrphanFeatureBits(data)
	inode, err := fs.Inode(number)
	if err != nil {
		t.Fatalf("base orphan inode %d: %v", number, err)
	}
	raw := qaRawInodeBytes(t, data, number)
	crc, high := fs.inodeChecksum(inode, raw)
	putLE16(raw[inodeChecksumLo:], uint16(crc))
	if high {
		putLE16(raw[inodeChecksumHi:], uint16(crc>>16))
	}
	if err := fs.Unmount(); err != nil {
		t.Fatalf("read-only base unmount: %v", err)
	}
}

func qaOrphanSlotSummary(state qaOrphanState) string {
	return fmt.Sprintf("inode=%d blocks=%d slots=%d content=%d", state.inode, len(state.blocks), len(state.slots), len(state.content))
}

func qaMustNoWrites(t testing.TB, device *scratchDevice, what string) {
	t.Helper()
	if device.writes != 0 {
		t.Fatalf("%s wrote to rejected device: writes=%d", what, device.writes)
	}
}
