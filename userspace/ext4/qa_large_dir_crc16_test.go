package ext4

import (
	"bytes"
	"testing"
)

// TestQALargeDirCRC16Depth1NodeSplit exercises the metadata checksum-less
// GDT_CSUM/CRC16 profile at depth 1: the full target node (511 children)
// splits into two nodes while the root still has room, then the full
// 256-entry leaf (no directory checksum tail) splits into the new half.
func TestQALargeDirCRC16Depth1NodeSplit(t *testing.T) {
	built := qaLdBuilt(t, "crc16-split-node-d1", "legacy", false,
		qaLdDepth1NodeSplitPlan(qaLdCRCNodeLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	if fs.sb.HasMetadataCsum() {
		t.Fatal("legacy CRC16 fixture unexpectedly has metadata_csum")
	}
	version, levels, count, limit := qaLdRootInfo(t, fs, dir)
	if version != hashHalfMD4 || levels != 1 || count != 2 || limit != qaLdCRCRootLimit {
		t.Fatalf("before CRC16 node split: version=%d levels=%d count=%d limit=%d", version, levels, count, limit)
	}
	beforeNodes := qaLdWalkIndex(t, fs, dir)
	if len(beforeNodes) != 3 || beforeNodes[1].level != 1 || beforeNodes[1].count != qaLdCRCNodeLimit ||
		beforeNodes[1].limit != qaLdCRCNodeLimit {
		t.Fatalf("before CRC16 node split walk: %+v", beforeNodes)
	}
	if beforeNodes[2].count != 1 || beforeNodes[2].limit != qaLdCRCNodeLimit {
		t.Fatalf("before CRC16 node split sibling node: %+v", beforeNodes[2])
	}
	for _, node := range beforeNodes {
		if node.level == 1 && node.limit != qaLdCRCNodeLimit {
			t.Fatalf("CRC16 node limit %d, want %d", node.limit, qaLdCRCNodeLimit)
		}
	}
	if len(built.names) != 767 {
		t.Fatalf("CRC16 node split fixture has %d names, want 767", len(built.names))
	}
	after, want := qaLdInsertAndVerify(t, fs, device, built, 2)
	if len(want) != len(built.names)+1 || len(want) != 768 {
		t.Fatalf("after CRC16 node split names=%d, want 768", len(want))
	}
	afterDir := ok(fs.Inode(after.Number))
	version, levels, count, limit = qaLdRootInfo(t, fs, afterDir)
	if version != hashHalfMD4 || levels != 1 || count != 3 || limit != qaLdCRCRootLimit {
		t.Fatalf("after CRC16 node split root: version=%d levels=%d count=%d limit=%d", version, levels, count, limit)
	}
	nodes := qaLdWalkIndex(t, fs, afterDir)
	if len(nodes) != 4 || nodes[0].level != 0 || nodes[0].count != 3 {
		t.Fatalf("after CRC16 node split walk: %+v", nodes)
	}
	levelOne := map[int]int{}
	leafRefs := 0
	for _, node := range nodes {
		if node.level != 1 {
			continue
		}
		if node.limit != qaLdCRCNodeLimit || node.count > qaLdCRCNodeLimit {
			t.Fatalf("CRC16 level-1 node count/limit %d/%d", node.count, node.limit)
		}
		levelOne[node.count]++
		leafRefs += node.count
	}
	if levelOne[255] != 1 || levelOne[257] != 1 || levelOne[1] != 1 || len(levelOne) != 3 {
		t.Fatalf("CRC16 level-1 child counts after split: %v", levelOne)
	}
	if leafRefs != 513 {
		t.Fatalf("CRC16 level-1 references %d leaves, want 513", leafRefs)
	}
}

// TestQALargeDirCRC16Depth1MaxENOSPC fills depth 1 on an ordinary
// non-large_dir CRC16 volume to its legal maximum: root 508 entries, target
// node 511 entries and a full 256-entry leaf. The insert must fail with
// KindNoSpace before staging or writing anything, without setting
// large_dir or changing counters/tree metadata.
func TestQALargeDirCRC16Depth1MaxENOSPC(t *testing.T) {
	built := qaLdBuilt(t, "crc16-max-depth1", "legacy", false,
		qaLdDepth1RootFullPlan(qaLdCRCRootLimit, qaLdCRCNodeLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	if fs.sb.HasMetadataCsum() {
		t.Fatal("legacy CRC16 fixture unexpectedly has metadata_csum")
	}
	if fs.sb.Features.Incompat&incompatLargeDir != 0 {
		t.Fatal("ordinary CRC16 fixture unexpectedly has large_dir")
	}
	_, levels, count, limit := qaLdRootInfo(t, fs, dir)
	if levels != 1 || count != qaLdCRCRootLimit || limit != qaLdCRCRootLimit {
		t.Fatalf("before CRC16 max ENOSPC root: levels=%d count=%d limit=%d", levels, count, limit)
	}
	beforeNodes := qaLdWalkIndex(t, fs, dir)
	if len(beforeNodes) != 1+qaLdCRCRootLimit {
		t.Fatalf("CRC16 max fixture has %d index nodes, want %d", len(beforeNodes), 1+qaLdCRCRootLimit)
	}
	fullNodes, oneNodes := 0, 0
	for _, node := range beforeNodes {
		if node.level == 0 {
			continue
		}
		if node.limit != qaLdCRCNodeLimit {
			t.Fatalf("CRC16 max node limit %d, want %d", node.limit, qaLdCRCNodeLimit)
		}
		switch node.count {
		case qaLdCRCNodeLimit:
			fullNodes++
		case 1:
			oneNodes++
		default:
			t.Fatalf("unexpected CRC16 max node count %d", node.count)
		}
	}
	if fullNodes != 1 || oneNodes != qaLdCRCRootLimit-1 {
		t.Fatalf("CRC16 max node counts: full=%d one=%d", fullNodes, oneNodes)
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("sync before CRC16 max ENOSPC: %v", err)
	}
	rawBefore := append([]byte(nil), device.data...)
	writesBefore := device.writes
	freeInodes := fs.Info().FreeInodes
	dirBefore := ok(fs.Inode(dir.Number))
	beforeNames := qaLdReadNames(t, fs, dir)
	_, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	wantKind(t, err, KindNoSpace)
	if device.writes != writesBefore || !bytes.Equal(device.data, rawBefore) {
		t.Fatal("refused CRC16 max-depth insert wrote to the device")
	}
	if fs.State() != StateReadyRW {
		t.Fatalf("state after CRC16 max-depth ENOSPC: %v", fs.State())
	}
	if got := fs.Info().FreeInodes; got != freeInodes {
		t.Fatalf("CRC16 max-depth ENOSPC leaked inodes: %d -> %d", freeInodes, got)
	}
	now := ok(fs.Inode(dir.Number))
	if now.Size != dirBefore.Size || now.Blocks512 != dirBefore.Blocks512 {
		t.Fatalf("CRC16 max-depth ENOSPC grew directory: size %d->%d blocks %d->%d",
			dirBefore.Size, now.Size, dirBefore.Blocks512, now.Blocks512)
	}
	if _, _, err := fs.Lookup(dir, []byte(built.newName)); KindOf(err) != KindNotFound {
		t.Fatalf("CRC16 refused name is visible: %v", err)
	}
	qaLdAssertNames(t, fs, dir, beforeNames)
	qaLdLookupAll(t, fs, dir, built.names, beforeNames)
	if le32(device.data[superblockOffset+0x60:], 0)&incompatLargeDir != 0 {
		t.Fatal("refused ordinary CRC16 insert set large_dir")
	}
	_, levels, count, limit = qaLdRootInfo(t, fs, dir)
	if levels != 1 || count != qaLdCRCRootLimit || limit != qaLdCRCRootLimit {
		t.Fatalf("CRC16 root changed after ENOSPC: levels=%d count=%d limit=%d", levels, count, limit)
	}
	checkVolume(t, device)
	// A second refusal must not accumulate state either.
	_, err = fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	wantKind(t, err, KindNoSpace)
	if !bytes.Equal(device.data, rawBefore) {
		t.Fatal("repeated refused CRC16 insert changed the device image")
	}
}

// TestQALargeDirCRC16LargeDirRootGrowthCascade builds a GDT_CSUM/CRC16
// volume with the existing large_dir bit, at depth 1 with a full root
// (508 entries), a full target node (511 entries) and a full 256-entry
// leaf. One insert must grow the root 1->2, split the old node and split
// the leaf, then survive clean unmount, read-only checks and writable
// remount mutation.
func TestQALargeDirCRC16LargeDirRootGrowthCascade(t *testing.T) {
	built := qaLdBuilt(t, "crc16-grow-depth1-root-full-large", "legacy", true,
		qaLdDepth1RootFullPlan(qaLdCRCRootLimit, qaLdCRCNodeLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	if fs.sb.HasMetadataCsum() {
		t.Fatal("legacy CRC16 large_dir fixture unexpectedly has metadata_csum")
	}
	if fs.sb.Features.Incompat&incompatLargeDir == 0 {
		t.Fatal("CRC16 large_dir fixture lost its large_dir bit at mount")
	}
	if le32(device.data[superblockOffset+0x60:], 0)&incompatLargeDir == 0 {
		t.Fatal("CRC16 large_dir fixture lacks the bit in its raw superblock")
	}
	_, levels, count, limit := qaLdRootInfo(t, fs, dir)
	if levels != 1 || count != qaLdCRCRootLimit || limit != qaLdCRCRootLimit {
		t.Fatalf("before CRC16 large_dir cascade root: levels=%d count=%d limit=%d", levels, count, limit)
	}
	beforeNodes := qaLdWalkIndex(t, fs, dir)
	if len(beforeNodes) != 1+qaLdCRCRootLimit || beforeNodes[1].level != 1 ||
		beforeNodes[1].count != qaLdCRCNodeLimit || beforeNodes[1].limit != qaLdCRCNodeLimit {
		t.Fatalf("before CRC16 large_dir cascade walk: %+v", beforeNodes)
	}
	if len(built.names) != 1273 {
		t.Fatalf("CRC16 large_dir cascade fixture has %d names, want 1273", len(built.names))
	}
	after, want := qaLdInsertAndVerify(t, fs, device, built, 3)
	if len(want) != len(built.names)+1 || len(want) != 1274 {
		t.Fatalf("after CRC16 large_dir cascade names=%d, want 1274", len(want))
	}
	afterDir := ok(fs.Inode(after.Number))
	_, levels, count, limit = qaLdRootInfo(t, fs, afterDir)
	if levels != 2 || count != 1 || limit != qaLdCRCRootLimit {
		t.Fatalf("after CRC16 large_dir cascade root: levels=%d count=%d limit=%d", levels, count, limit)
	}
	nodes := qaLdWalkIndex(t, fs, afterDir)
	levelOne, levelTwo := []qaLdIndexNode{}, []qaLdIndexNode{}
	for _, node := range nodes {
		wantLimit := qaLdCRCNodeLimit
		if node.level == 0 {
			wantLimit = qaLdCRCRootLimit
		}
		if node.limit != wantLimit {
			t.Fatalf("CRC16 large_dir node level %d limit %d, want %d", node.level, node.limit, wantLimit)
		}
		if node.level > 0 && node.count > qaLdCRCNodeLimit {
			t.Fatalf("CRC16 large_dir node count %d over limit %d", node.count, qaLdCRCNodeLimit)
		}
		switch node.level {
		case 1:
			levelOne = append(levelOne, node)
		case 2:
			levelTwo = append(levelTwo, node)
		}
	}
	if len(levelOne) != 1 || levelOne[0].count != 509 || levelOne[0].limit != qaLdCRCNodeLimit {
		t.Fatalf("CRC16 large_dir level-1 node: %+v, want count 509 limit %d", levelOne, qaLdCRCNodeLimit)
	}
	counts := map[int]int{}
	leafRefs := 0
	for _, node := range levelTwo {
		counts[node.count]++
		leafRefs += node.count
	}
	if len(levelTwo) != 509 || counts[255] != 1 || counts[257] != 1 || counts[1] != 507 || len(counts) != 3 {
		t.Fatalf("CRC16 large_dir level-2 counts: %v nodes=%d", counts, len(levelTwo))
	}
	if leafRefs != 1019 {
		t.Fatalf("CRC16 large_dir level-2 references %d leaves, want 1019", leafRefs)
	}
	if le32(device.data[superblockOffset+0x60:], 0)&incompatLargeDir == 0 {
		t.Fatal("CRC16 large_dir bit lost after committed cascade")
	}
	// Clean unmount, full volume check, then a writable remount that
	// mutates the depth-2 CRC16 tree again.
	if err := fs.Unmount(); err != nil {
		t.Fatalf("CRC16 large_dir cascade unmount: %v", err)
	}
	checkVolume(t, device)
	if le32(device.data[superblockOffset+0x60:], 0)&incompatLargeDir == 0 {
		t.Fatal("CRC16 large_dir bit lost after clean unmount")
	}
	device2 := &scratchDevice{data: append([]byte(nil), device.data...)}
	rewrite, err := mountScratch(device2, testClock())
	if err != nil {
		t.Fatalf("CRC16 large_dir writable remount: %v", err)
	}
	rdir := built.dir(t, rewrite)
	if _, _, err := rewrite.Lookup(rdir, []byte(built.newName)); err != nil {
		t.Fatalf("CRC16 large_dir remount lookup: %v", err)
	}
	if _, err := rewrite.Create(rdir, []byte("after-crc16-remount"), ModeRegular|0o644, 0, 0); err != nil {
		t.Fatalf("CRC16 large_dir remount create: %v", err)
	}
	rdir = ok(rewrite.Inode(rdir.Number))
	if _, _, err := rewrite.Lookup(rdir, []byte("after-crc16-remount")); err != nil {
		t.Fatalf("CRC16 large_dir remount lookup of new file: %v", err)
	}
	if _, levels, count, limit := qaLdRootInfo(t, rewrite, rdir); levels != 2 || count != 1 || limit != qaLdCRCRootLimit {
		t.Fatalf("CRC16 large_dir remount root: levels=%d count=%d limit=%d", levels, count, limit)
	}
	if rewrite.sb.HasMetadataCsum() {
		t.Fatal("CRC16 large_dir remount gained metadata_csum")
	}
	syncCheck(t, rewrite, device2)
	if le32(device2.data[superblockOffset+0x60:], 0)&incompatLargeDir == 0 {
		t.Fatal("CRC16 large_dir bit lost after remount mutation")
	}
}
