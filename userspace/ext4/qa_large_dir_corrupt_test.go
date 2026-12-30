package ext4

import (
	"bytes"
	"math/rand"
	"testing"
	"time"
)

type qaLdRawLayout struct {
	data       []byte
	bs         uint64
	blockCount uint64
	phys       []uint64
	dirNumber  uint32
	seed       uint32
	hasCsum    bool
	rootLimit  int
	nodeLimit  int
	leafLimit  int
	depth      int
	rootCount  int
}

func qaLdRawLayoutFor(t *testing.T, built *qaLdBuiltTree) *qaLdRawLayout {
	t.Helper()
	fs := mount(t, built.readDevice())
	dir := built.dir(t, fs)
	total := dir.Size / uint64(fs.blockSize)
	layout := &qaLdRawLayout{
		data:       append([]byte(nil), built.data...),
		bs:         uint64(fs.blockSize),
		blockCount: fs.sb.BlocksCount,
		phys:       make([]uint64, total),
		dirNumber:  dir.Number,
		seed:       dir.csumSeed,
		hasCsum:    fs.sb.HasMetadataCsum(),
		rootLimit:  qaLdRootLimit(fs),
		nodeLimit:  qaLdNodeLimit(fs),
		leafLimit:  fs.leafLimit(),
	}
	for logical := uint64(0); logical < total; logical++ {
		mapping, err := fs.mapBlock(dir, logical)
		if err != nil || mapping.Hole || mapping.Unwritten {
			t.Fatalf("layout block %d: %+v, %v", logical, mapping, err)
		}
		layout.phys[logical] = mapping.Physical
	}
	_, layout.depth, layout.rootCount, _ = qaLdRootInfo(t, fs, dir)
	return layout
}

func (layout *qaLdRawLayout) block(raw []byte, logical uint64) []byte {
	at := layout.phys[logical] * layout.bs
	return raw[at : at+layout.bs]
}

func (layout *qaLdRawLayout) root(raw []byte) []byte { return layout.block(raw, 0) }

func (layout *qaLdRawLayout) sealDx(raw []byte, logical uint64, offset int) {
	if !layout.hasCsum {
		return
	}
	block := layout.block(raw, logical)
	limit := int(le16(block, offset))
	count := int(le16(block, offset+2))
	tail := offset + 8*limit
	crc := crc32c(layout.seed, block[:offset+8*count])
	crc = crc32c(crc, block[tail:tail+4])
	crc = crc32cZeros(crc, 4)
	putLE32(block[tail+4:], crc)
}

func (layout *qaLdRawLayout) sealRoot(raw []byte) { layout.sealDx(raw, 0, dxRootEntries) }

func (layout *qaLdRawLayout) sealNode(raw []byte, logical uint64) {
	layout.sealDx(raw, logical, dxNodeEntries)
}

func (layout *qaLdRawLayout) sealLeaf(raw []byte, logical uint64) {
	if !layout.hasCsum {
		return
	}
	block := layout.block(raw, logical)
	tail := int(layout.bs) - dirTailSize
	putLE32(block[tail+8:], crc32c(layout.seed, block[:tail]))
}

func (layout *qaLdRawLayout) rawCopy() []byte { return append([]byte(nil), layout.data...) }

func qaLdMountRaw(t *testing.T, raw []byte) *FS {
	t.Helper()
	fs, err := Mount(&memDevice{data: raw, failAt: -1}, Options{})
	if err != nil {
		t.Fatalf("mount corrupt raw image: %v", err)
	}
	return fs
}

func qaLdRawDir(t *testing.T, fs *FS, layout *qaLdRawLayout, dirName string) *Inode {
	t.Helper()
	return resolve(t, fs, "/"+dirName)
}

func qaLdExpectLookupKind(t *testing.T, raw []byte, dirName, name string, want Kind) {
	t.Helper()
	fs := qaLdMountRaw(t, append([]byte(nil), raw...))
	dir := resolve(t, fs, "/"+dirName)
	_, _, err := fs.Lookup(dir, []byte(name))
	if KindOf(err) != want {
		t.Fatalf("lookup %q: %v, want %v", name, err, want)
	}
}

func qaLdExpectReadDirKind(t *testing.T, raw []byte, dirName string, want Kind) {
	t.Helper()
	fs := qaLdMountRaw(t, append([]byte(nil), raw...))
	dir := resolve(t, fs, "/"+dirName)
	_, err := fs.ReadDir(dir, 0, func(*DirEntry) bool { return true })
	if KindOf(err) != want {
		t.Fatalf("ReadDir: %v, want %v", err, want)
	}
}

func qaLdLeafFirstName(t *testing.T, layout *qaLdRawLayout, raw []byte, logical uint64) string {
	t.Helper()
	block := layout.block(raw, logical)
	for offset := 0; offset+8 <= len(block); {
		recLen := int(le16(block, offset+4))
		nameLen := int(block[offset+6])
		if recLen < 8 || recLen%4 != 0 || offset+recLen > len(block) {
			break
		}
		if le32(block, offset) != 0 && nameLen > 0 && offset+8+nameLen <= len(block) {
			return string(block[offset+8 : offset+8+nameLen])
		}
		offset += recLen
	}
	t.Fatalf("leaf block %d has no live entry", logical)
	return ""
}

func TestQALargeDirMalformedRootAndDepth(t *testing.T) {
	built := qaLdBuilt(t, "split-node-d1", "many", false, qaLdDepth1NodeSplitPlan(qaLdMetaNodeLimit))
	layout := qaLdRawLayoutFor(t, built)
	if layout.depth != 1 || layout.rootCount != 2 {
		t.Fatalf("layout depth=%d rootCount=%d", layout.depth, layout.rootCount)
	}
	name := built.names[0]
	t.Run("depth-two-without-large-dir", func(t *testing.T) {
		raw := layout.rawCopy()
		rootBlock := layout.root(raw)
		rootBlock[dxRootInfo+6] = 2
		layout.sealRoot(raw)
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
		qaLdExpectReadDirKind(t, raw, built.dirName, KindCorrupt)
	})
	t.Run("unused-flags-nonzero", func(t *testing.T) {
		raw := layout.rawCopy()
		layout.root(raw)[dxRootInfo+7] = 1
		layout.sealRoot(raw)
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
		qaLdExpectReadDirKind(t, raw, built.dirName, KindCorrupt)
	})
	t.Run("root-reserved-nonzero", func(t *testing.T) {
		raw := layout.rawCopy()
		putLE32(layout.root(raw)[dxRootInfo:], 1)
		layout.sealRoot(raw)
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
	})
	t.Run("root-info-length", func(t *testing.T) {
		raw := layout.rawCopy()
		layout.root(raw)[dxRootInfo+5] = 7
		layout.sealRoot(raw)
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
	})
	t.Run("root-dot-name", func(t *testing.T) {
		raw := layout.rawCopy()
		layout.root(raw)[8] = 'x'
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
	})
	t.Run("root-dotdot-rec-len", func(t *testing.T) {
		raw := layout.rawCopy()
		putLE16(layout.root(raw)[16:], 12)
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
	})
	t.Run("hash-version-siphash", func(t *testing.T) {
		raw := layout.rawCopy()
		layout.root(raw)[dxRootInfo+4] = hashSipHash
		layout.sealRoot(raw)
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindUnsupported)
	})
	t.Run("hash-version-unknown", func(t *testing.T) {
		raw := layout.rawCopy()
		layout.root(raw)[dxRootInfo+4] = 7
		layout.sealRoot(raw)
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindUnsupported)
	})
	t.Run("root-limit-wrong", func(t *testing.T) {
		raw := layout.rawCopy()
		putLE16(layout.root(raw)[dxRootEntries:], uint16(layout.rootLimit-1))
		layout.sealRoot(raw)
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
	})
	t.Run("root-count-zero", func(t *testing.T) {
		raw := layout.rawCopy()
		putLE16(layout.root(raw)[dxRootEntries+2:], 0)
		layout.sealRoot(raw)
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
	})
	t.Run("root-count-over-limit", func(t *testing.T) {
		raw := layout.rawCopy()
		putLE16(layout.root(raw)[dxRootEntries+2:], uint16(layout.rootLimit+1))
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
	})
}

func TestQALargeDirMalformedIndexAndBounds(t *testing.T) {
	built := qaLdBuilt(t, "split-node-d1", "many", false, qaLdDepth1NodeSplitPlan(qaLdMetaNodeLimit))
	layout := qaLdRawLayoutFor(t, built)
	root0 := layout.root(append([]byte(nil), layout.data...))
	nodeLogical := uint64(le32(root0, dxRootEntries+4))
	nodeCount := int(le16(layout.block(layout.data, nodeLogical), dxNodeEntries+2))
	nodeLimit := int(le16(layout.block(layout.data, nodeLogical), dxNodeEntries))
	if nodeCount != layout.nodeLimit || nodeLimit != layout.nodeLimit {
		t.Fatalf("node0 count=%d limit=%d, layout nodeLimit=%d", nodeCount, nodeLimit, layout.nodeLimit)
	}
	firstLeaf := uint64(le32(layout.block(layout.data, nodeLogical), dxNodeEntries+4))
	lowName := qaLdLeafFirstName(t, layout, layout.data, firstLeaf)

	mutateNode := func(t *testing.T, edit func([]byte), reseal bool) []byte {
		raw := layout.rawCopy()
		node := layout.block(raw, nodeLogical)
		edit(node)
		if reseal {
			layout.sealNode(raw, nodeLogical)
		}
		return raw
	}
	t.Run("node-limit-wrong", func(t *testing.T) {
		raw := mutateNode(t, func(node []byte) { putLE16(node[dxNodeEntries:], uint16(nodeLimit-1)) }, true)
		qaLdExpectLookupKind(t, raw, built.dirName, lowName, KindCorrupt)
	})
	t.Run("node-count-zero", func(t *testing.T) {
		raw := mutateNode(t, func(node []byte) { putLE16(node[dxNodeEntries+2:], 0) }, true)
		qaLdExpectLookupKind(t, raw, built.dirName, lowName, KindCorrupt)
	})
	t.Run("node-count-over-limit", func(t *testing.T) {
		raw := mutateNode(t, func(node []byte) { putLE16(node[dxNodeEntries+2:], uint16(nodeLimit+1)) }, false)
		qaLdExpectLookupKind(t, raw, built.dirName, lowName, KindCorrupt)
	})
	t.Run("node-order", func(t *testing.T) {
		raw := mutateNode(t, func(node []byte) {
			first := le32(node, dxNodeEntries+8)
			putLE32(node[dxNodeEntries+16:], first-2)
		}, true)
		qaLdExpectLookupKind(t, raw, built.dirName, lowName, KindCorrupt)
	})
	t.Run("node-pointer-out-of-range", func(t *testing.T) {
		raw := mutateNode(t, func(node []byte) {
			putLE32(node[dxNodeEntries+4:], uint32(layout.blockCount))
		}, true)
		qaLdExpectLookupKind(t, raw, built.dirName, lowName, KindCorrupt)
	})
	t.Run("node-pointer-zero", func(t *testing.T) {
		raw := mutateNode(t, func(node []byte) { putLE32(node[dxNodeEntries+4:], 0) }, true)
		qaLdExpectLookupKind(t, raw, built.dirName, lowName, KindCorrupt)
	})
	t.Run("node-self-cycle", func(t *testing.T) {
		raw := mutateNode(t, func(node []byte) {
			putLE32(node[dxNodeEntries+4:], uint32(nodeLogical))
		}, true)
		qaLdExpectLookupKind(t, raw, built.dirName, lowName, KindCorrupt)
	})
	t.Run("root-pointer-to-leaf-at-node-level", func(t *testing.T) {
		raw := layout.rawCopy()
		node := layout.block(raw, nodeLogical)
		leafLogical := uint64(le32(node, dxNodeEntries+4))
		putLE32(layout.root(raw)[dxRootEntries+4:], uint32(leafLogical))
		layout.sealRoot(raw)
		qaLdExpectLookupKind(t, raw, built.dirName, lowName, KindCorrupt)
	})
	t.Run("root-pointer-out-of-range", func(t *testing.T) {
		raw := layout.rawCopy()
		putLE32(layout.root(raw)[dxRootEntries+4:], uint32(layout.blockCount))
		layout.sealRoot(raw)
		qaLdExpectLookupKind(t, raw, built.dirName, lowName, KindCorrupt)
	})
	t.Run("root-pointer-zero", func(t *testing.T) {
		raw := layout.rawCopy()
		putLE32(layout.root(raw)[dxRootEntries+4:], 0)
		layout.sealRoot(raw)
		qaLdExpectLookupKind(t, raw, built.dirName, lowName, KindCorrupt)
	})
	t.Run("leaf-checksum", func(t *testing.T) {
		raw := layout.rawCopy()
		node := layout.block(raw, nodeLogical)
		leafLogical := uint64(le32(node, dxNodeEntries+4))
		leaf := layout.block(raw, leafLogical)
		leaf[8] ^= 1 // name byte of the first entry
		qaLdExpectReadDirKind(t, raw, built.dirName, KindCorrupt)
		qaLdExpectLookupKind(t, raw, built.dirName, lowName, KindCorrupt)
	})
	t.Run("leaf-tail-magic", func(t *testing.T) {
		raw := layout.rawCopy()
		node := layout.block(raw, nodeLogical)
		leafLogical := uint64(le32(node, dxNodeEntries+4))
		leaf := layout.block(raw, leafLogical)
		leaf[len(leaf)-5] = 0xDD
		qaLdExpectLookupKind(t, raw, built.dirName, lowName, KindCorrupt)
	})
}

func TestQALargeDirMalformedRootOrder(t *testing.T) {
	built := qaLdBuilt(t, "split-leaf-d0", "many", false, qaLdLeafSplitPlan())
	layout := qaLdRawLayoutFor(t, built)
	if layout.rootCount != 3 {
		t.Fatalf("root order fixture count=%d", layout.rootCount)
	}
	name := qaLdLeafFirstName(t, layout, layout.data, 1)
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"root-order", func() []byte {
			raw := layout.rawCopy()
			rootBlock := layout.root(raw)
			first := le32(rootBlock, dxRootEntries+8)
			putLE32(rootBlock[dxRootEntries+16:], first-2)
			layout.sealRoot(raw)
			return raw
		}()},
		{"root-pointer-zero", func() []byte {
			raw := layout.rawCopy()
			putLE32(layout.root(raw)[dxRootEntries+4:], 0)
			layout.sealRoot(raw)
			return raw
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			qaLdExpectLookupKind(t, tc.raw, built.dirName, name, KindCorrupt)
		})
	}
}

func TestQALargeDirMalformedCRC16Profile(t *testing.T) {
	plan := qaLdTreePlan{
		root:      []*qaPlanNode{qaLdLeaf(), qaLdLeaf(), qaLdLeaf()},
		leafSizes: []int{1, -1, 1},
		target:    1,
	}
	built := qaLdBuilt(t, "crc16-lifecycle", "legacy", false, plan)
	layout := qaLdRawLayoutFor(t, built)
	if layout.hasCsum {
		t.Fatal("legacy CRC16 fixture unexpectedly has metadata_csum")
	}
	if layout.depth != 0 || layout.rootCount != 3 || layout.rootLimit != qaLdCRCRootLimit {
		t.Fatalf("CRC16 layout depth=%d count=%d rootLimit=%d", layout.depth, layout.rootCount, layout.rootLimit)
	}
	name := built.names[0]
	t.Run("root-order", func(t *testing.T) {
		raw := layout.rawCopy()
		rootBlock := layout.root(raw)
		second := le32(rootBlock, dxRootEntries+8)
		putLE32(rootBlock[dxRootEntries+16:], second-2)
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
		qaLdExpectReadDirKind(t, raw, built.dirName, KindCorrupt)
	})
	t.Run("depth-too-deep", func(t *testing.T) {
		raw := layout.rawCopy()
		layout.root(raw)[dxRootInfo+6] = 2
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
	})
	t.Run("unused-flags", func(t *testing.T) {
		raw := layout.rawCopy()
		layout.root(raw)[dxRootInfo+7] = 1
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
	})
	t.Run("bad-pointer", func(t *testing.T) {
		raw := layout.rawCopy()
		putLE32(layout.root(raw)[dxRootEntries+4:], uint32(layout.blockCount))
		low := qaLdLeafFirstName(t, layout, layout.data, 1)
		qaLdExpectLookupKind(t, raw, built.dirName, low, KindCorrupt)
	})
	t.Run("root-limit", func(t *testing.T) {
		raw := layout.rawCopy()
		putLE16(layout.root(raw)[dxRootEntries:], uint16(layout.rootLimit-1))
		qaLdExpectLookupKind(t, raw, built.dirName, name, KindCorrupt)
	})
}

func TestQALargeDirMalformedPreservesUnaffectedData(t *testing.T) {
	built := qaLdBuilt(t, "split-node-d1-canonical-preserve", "canonical", false, qaLdDepth1NodeSplitPlan(qaLdMetaNodeLimit))
	layout := qaLdRawLayoutFor(t, built)
	raw := layout.rawCopy()
	rootBlock := layout.root(raw)
	rootBlock[dxRootEntries+8] ^= 0x40 // corrupt a root separator hash; checksum is now stale
	corruptBefore := append([]byte(nil), rootBlock...)
	device := &scratchDevice{data: raw}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("writable mount of image with corrupt deep tree: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("sync baseline: %v", err)
	}
	dir := built.dir(t, fs)
	writesBefore := device.writes
	rawBefore := append([]byte(nil), device.data...)
	if _, _, err := fs.Lookup(dir, []byte(built.names[0])); KindOf(err) != KindCorrupt {
		t.Fatalf("lookup corrupt deep tree: %v, want KindCorrupt", err)
	}
	if _, err := fs.ReadDir(dir, 0, func(*DirEntry) bool { return true }); KindOf(err) != KindCorrupt {
		t.Fatalf("ReadDir corrupt deep tree: %v, want KindCorrupt", err)
	}
	if _, err := fs.Create(dir, []byte("brand-new"), ModeRegular|0o644, 0, 0); KindOf(err) != KindCorrupt {
		t.Fatalf("create in corrupt deep tree: %v, want KindCorrupt", err)
	}
	if device.writes != writesBefore || !bytes.Equal(device.data, rawBefore) {
		t.Fatal("operations on corrupt deep tree wrote to the device")
	}
	// Unrelated directories and files remain readable.
	hello := lookupInode(t, fs, root(t, fs), "hello.txt")
	if data := readAll(t, fs, hello); !bytes.HasPrefix(data, []byte("hello ext4")) {
		t.Fatalf("unrelated hello.txt content: %q", data[:min(len(data), 16)])
	}
	big := lookupInode(t, fs, root(t, fs), "big")
	if _, _, err := fs.Lookup(big, []byte("file-7")); err != nil {
		t.Fatalf("unrelated indexed directory lookup: %v", err)
	}
	// Writing an unrelated name still succeeds and commits; the corrupt
	// deep-tree block stays byte-for-byte as it was.
	other, err := fs.Create(root(t, fs), []byte("qa-unrelated"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("unrelated create: %v", err)
	}
	if other.Number == 0 {
		t.Fatal("unrelated create returned zero inode")
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("unrelated sync: %v", err)
	}
	after := layout.block(device.data, 0)
	// Locate the corrupt root block in the new device data using the
	// layout's physical mapping; the layout data slice is the old image.
	at := layout.phys[0] * layout.bs
	if !bytes.Equal(device.data[at:at+layout.bs], corruptBefore) {
		t.Fatal("unrelated commit modified the corrupt deep-tree root block")
	}
	if err := fs.Unmount(); err != nil {
		t.Fatalf("unmount after unrelated commit: %v", err)
	}
	// A fresh read-only mount sees the unrelated file and the corruption.
	check := mount(t, &memDevice{data: append([]byte(nil), device.data...), failAt: -1})
	if _, _, err := check.Lookup(root(t, check), []byte("qa-unrelated")); err != nil {
		t.Fatalf("fresh unrelated lookup: %v", err)
	}
	freshDir := resolve(t, check, "/"+built.dirName)
	if _, _, err := check.Lookup(freshDir, []byte(built.names[0])); KindOf(err) != KindCorrupt {
		t.Fatalf("fresh corrupt lookup: %v, want KindCorrupt", err)
	}
	// Restoring the corrupted byte makes the original image valid again.
	restored := append([]byte(nil), layout.data...)
	copy(layout.block(restored, 0)[:], layout.block(layout.data, 0))
	okFS := qaLdMountRaw(t, restored)
	okDir := resolve(t, okFS, "/"+built.dirName)
	if _, _, err := okFS.Lookup(okDir, []byte(built.names[0])); err != nil {
		t.Fatalf("restored image lookup: %v", err)
	}
	_ = after
}

func TestQALargeDirRandomCorruptionBounded(t *testing.T) {
	built := qaLdBuilt(t, "split-node-d1", "many", false, qaLdDepth1NodeSplitPlan(qaLdMetaNodeLimit))
	layout := qaLdRawLayoutFor(t, built)
	random := rand.New(rand.NewSource(4242))
	// Damage random directory blocks of the deep tree, then require every
	// lookup and listing to finish without a panic or hang.
	for round := 0; round < 40; round++ {
		raw := layout.rawCopy()
		for flips := 1 + random.Intn(4); flips > 0; flips-- {
			logical := uint64(1 + random.Intn(len(layout.phys)-1))
			block := layout.block(raw, logical)
			block[random.Intn(len(block))] ^= byte(1 << random.Intn(8))
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Errorf("round %d: panic %v", round, recovered)
				}
			}()
			fs := qaLdMountRaw(t, append([]byte(nil), raw...))
			dir := resolve(t, fs, "/"+built.dirName)
			_, _, _ = fs.Lookup(dir, []byte(built.names[round%len(built.names)]))
			_, _ = fs.ReadDir(dir, 0, func(*DirEntry) bool { return round%2 == 0 })
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("round %d did not finish", round)
		}
	}
}
