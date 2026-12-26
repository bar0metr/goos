package ext4

import (
	"bytes"
	"fmt"
	"testing"
)

// qaUninitGroup is the subset of a raw group descriptor the M8b fixtures
// and crafted-invalid tests need. It is decoded independently of the
// production group() path so a bad implementation cannot hide behind its
// own reader.
type qaUninitGroup struct {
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

type qaUninitImage struct {
	SB        *Superblock
	Groups    []qaUninitGroup
	GDTOffset int
}

// qaUninitDecodeGroup decodes one raw group descriptor, independent of the
// production group() reader. desc is the descriptor length in bytes.
func qaUninitDecodeGroup(raw []byte) qaUninitGroup {
	desc := len(raw)
	group := qaUninitGroup{
		BlockBitmap:     uint64(le32(raw, 0)),
		InodeBitmap:     uint64(le32(raw, 4)),
		InodeTable:      uint64(le32(raw, 8)),
		FreeBlocks:      uint32(le16(raw, 0xC)),
		FreeInodes:      uint32(le16(raw, 0xE)),
		UsedDirs:        uint32(le16(raw, 0x10)),
		Flags:           le16(raw, 0x12),
		BlockBitmapCsum: uint32(le16(raw, 0x18)),
		InodeBitmapCsum: uint32(le16(raw, 0x1A)),
		ItableUnused:    uint32(le16(raw, 0x1C)),
		Checksum:        le16(raw, 0x1E),
	}
	if desc >= 64 {
		group.BlockBitmap |= uint64(le32(raw, 0x20)) << 32
		group.InodeBitmap |= uint64(le32(raw, 0x24)) << 32
		group.InodeTable |= uint64(le32(raw, 0x28)) << 32
		group.FreeBlocks |= uint32(le16(raw, 0x2C)) << 16
		group.FreeInodes |= uint32(le16(raw, 0x2E)) << 16
		group.UsedDirs |= uint32(le16(raw, 0x30)) << 16
		group.ItableUnused |= uint32(le16(raw, 0x32)) << 16
		group.BlockBitmapCsum |= uint32(le16(raw, 0x38)) << 16
		group.InodeBitmapCsum |= uint32(le16(raw, 0x3A)) << 16
	}
	return group
}

// qaUninitSnapshot is the error-returning form of qaUninitLoad: raw image
// structure helpers return errors so a negative control can assert that a
// strict outcome check rejects a lost update instead of aborting the test.
func qaUninitSnapshot(data []byte) (*qaUninitImage, error) {
	if len(data) < superblockOffset+superblockSize {
		return nil, fmt.Errorf("image shorter than superblock")
	}
	sb, err := ParseSuperblock(data[superblockOffset:superblockOffset+superblockSize], uint64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("parse superblock: %w", err)
	}
	blocks := sb.BlockSize()
	desc := int(sb.DescriptorSize)
	gdt := int(uint64(sb.FirstDataBlock)+1) * int(blocks)
	count := int(sb.GroupCount())
	image := &qaUninitImage{SB: sb, GDTOffset: gdt}
	for g := 0; g < count; g++ {
		start := gdt + g*desc
		if start < 0 || start+desc > len(data) || desc < 32 {
			return nil, fmt.Errorf("group %d descriptor outside image", g)
		}
		image.Groups = append(image.Groups, qaUninitDecodeGroup(data[start:start+desc]))
	}
	if len(image.Groups) == 0 {
		return nil, fmt.Errorf("image has no group descriptors")
	}
	return image, nil
}

func qaUninitLoad(t testing.TB, data []byte) *qaUninitImage {
	t.Helper()
	image, err := qaUninitSnapshot(data)
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func (image *qaUninitImage) descriptor(t testing.TB, data []byte, group int) []byte {
	t.Helper()
	desc := int(image.SB.DescriptorSize)
	start := image.GDTOffset + group*desc
	if group < 0 || group >= len(image.Groups) || start+desc > len(data) {
		t.Fatalf("descriptor %d outside image", group)
	}
	return data[start : start+desc]
}

// qaUninitResealDescriptor computes the descriptor checksum from the pinned
// formulas rather than through the production descriptorChecksum helper.
// Tests use it to make independently resealed invalid fixtures.
func qaUninitResealDescriptor(t testing.TB, data []byte, group int) {
	t.Helper()
	image := qaUninitLoad(t, data)
	raw := image.descriptor(t, data, group)
	var number [4]byte
	putLE32(number[:], uint32(group))
	switch {
	case image.SB.HasMetadataCsum():
		seed := image.SB.checksumSeed()
		crc := crc32cLE32(seed, uint32(group))
		crc = crc32c(crc, raw[:0x1E])
		crc = crc32cZeros(crc, 2)
		crc = crc32c(crc, raw[0x20:])
		putLE16(raw[0x1E:], uint16(crc))
	case image.SB.Features.ROCompat&roCompatGDTCsum != 0:
		crc := crc16(0xFFFF, image.SB.UUID[:])
		crc = crc16(crc, number[:])
		crc = crc16(crc, raw[:0x1E])
		if len(raw) > 0x20 {
			crc = crc16(crc, raw[0x20:])
		}
		putLE16(raw[0x1E:], crc)
	}
}

// qaUninitResealAllDescriptors is used after a crafted feature change that
// changes the checksum family for already-existing descriptors.
func qaUninitResealAllDescriptors(t testing.TB, data []byte) {
	t.Helper()
	image := qaUninitLoad(t, data)
	for group := range image.Groups {
		qaUninitResealDescriptor(t, data, group)
	}
}

func (image *qaUninitImage) groupBlocks(t testing.TB, group int) uint64 {
	t.Helper()
	first := uint64(image.SB.FirstDataBlock) + uint64(group)*uint64(image.SB.BlocksPerGroup)
	if first >= image.SB.BlocksCount {
		t.Fatalf("group %d starts past volume", group)
	}
	remain := image.SB.BlocksCount - first
	if remain > uint64(image.SB.BlocksPerGroup) {
		return uint64(image.SB.BlocksPerGroup)
	}
	return remain
}

func (image *qaUninitImage) groupStart(group int) uint64 {
	return uint64(image.SB.FirstDataBlock) + uint64(group)*uint64(image.SB.BlocksPerGroup)
}

func (group qaUninitGroup) has(flag uint16) bool { return group.Flags&flag != 0 }

func (group qaUninitGroup) summary() string {
	return fmt.Sprintf("flags=%#x freeBlocks=%d freeInodes=%d usedDirs=%d itableUnused=%d",
		group.Flags, group.FreeBlocks, group.FreeInodes, group.UsedDirs, group.ItableUnused)
}

func qaUninitFindGroup(t testing.TB, groups []qaUninitGroup, match func(qaUninitGroup) bool) int {
	t.Helper()
	for index, group := range groups {
		if match(group) {
			return index
		}
	}
	t.Fatalf("no group matches the requested M8b precondition")
	return -1
}

func qaUninitCopy(data []byte) []byte {
	return append([]byte(nil), data...)
}

func qaUninitSetFeatures(data []byte, compat, incompat, roCompat uint32) {
	sb := data[superblockOffset : superblockOffset+superblockSize]
	if compat != ^uint32(0) {
		putLE32(sb[0x5C:], compat)
	}
	if incompat != ^uint32(0) {
		putLE32(sb[0x60:], incompat)
	}
	if roCompat != ^uint32(0) {
		putLE32(sb[0x64:], roCompat)
	}
	if le32(sb, 0x64)&roCompatMetadataCsum != 0 {
		qaResealSuperblockData(data)
	}
}

// qaUninitDescriptorValid recomputes every descriptor checksum from the
// pinned formulas and reports whether the stored value matches.
func qaUninitDescriptorValid(t testing.TB, data []byte) error {
	t.Helper()
	image := qaUninitLoad(t, data)
	for group, desc := range image.Groups {
		raw := image.descriptor(t, data, group)
		var want uint16
		switch {
		case image.SB.HasMetadataCsum():
			crc := crc32cLE32(image.SB.checksumSeed(), uint32(group))
			crc = crc32c(crc, raw[:0x1E])
			crc = crc32cZeros(crc, 2)
			crc = crc32c(crc, raw[0x20:])
			want = uint16(crc)
		case image.SB.Features.ROCompat&roCompatGDTCsum != 0:
			var number [4]byte
			putLE32(number[:], uint32(group))
			crc := crc16(0xFFFF, image.SB.UUID[:])
			crc = crc16(crc, number[:])
			crc = crc16(crc, raw[:0x1E])
			if len(raw) > 0x20 {
				crc = crc16(crc, raw[0x20:])
			}
			want = crc
		default:
			continue
		}
		if desc.Checksum != want {
			return fmt.Errorf("group %d checksum %#04x, want %#04x", group, desc.Checksum, want)
		}
	}
	return nil
}

func qaUninitBitmapBits(t testing.TB, data []byte, image *qaUninitImage, block uint64) []byte {
	t.Helper()
	start := int(block) * int(image.SB.BlockSize())
	end := start + int(image.SB.BlockSize())
	if start < 0 || end > len(data) {
		t.Fatalf("bitmap block %d outside image", block)
	}
	return data[start:end]
}

func qaUninitSwapBitmapBits(t testing.TB, data []byte, image *qaUninitImage, block uint64, clearBit, setBit uint64) {
	t.Helper()
	bitmap := qaUninitBitmapBits(t, data, image, block)
	if !testBit(bitmap, clearBit) {
		t.Fatalf("bitmap block %d bit %d is already clear", block, clearBit)
	}
	if testBit(bitmap, setBit) {
		t.Fatalf("bitmap block %d replacement bit %d is already set", block, setBit)
	}
	clearBitAt(bitmap, clearBit)
	setBitAt(bitmap, setBit)
}

func clearBitAt(bitmap []byte, bit uint64) { bitmap[bit/8] &^= 1 << (bit % 8) }
func setBitAt(bitmap []byte, bit uint64)   { bitmap[bit/8] |= 1 << (bit % 8) }

// qaUninitExpectMount asserts a clean snapshot is refused in the requested
// mode without any device write and with the image unchanged.
func qaUninitExpectMount(t testing.TB, data []byte, writable bool, want Kind, reason string) {
	t.Helper()
	device := &scratchDevice{data: qaUninitCopy(data)}
	options := Options{}
	if writable {
		options = Options{Writable: true, Clock: testClock()}
	}
	fs, err := Mount(device, options)
	if fs != nil {
		_ = fs.Unmount()
		t.Fatalf("mount writable=%v unexpectedly succeeded", writable)
	}
	if KindOf(err) != want {
		t.Fatalf("mount writable=%v error = %v, want %v", writable, err, want)
	}
	if reason != "" && !bytes.Contains([]byte(err.Error()), []byte(reason)) {
		t.Fatalf("mount writable=%v error %q does not contain %q", writable, err, reason)
	}
	if device.writes != 0 {
		t.Fatalf("rejected mount writable=%v wrote %d times", writable, device.writes)
	}
	if !bytes.Equal(device.data, data) {
		t.Fatalf("rejected mount writable=%v changed image bytes", writable)
	}
}
