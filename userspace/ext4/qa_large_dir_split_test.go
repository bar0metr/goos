package ext4

import (
	"bytes"
	"testing"
)

const (
	qaLdMetaRootLimit = 507
	qaLdMetaNodeLimit = 510
	qaLdCRCRootLimit  = 508
	qaLdCRCNodeLimit  = 511
)

func qaLdLeafSplitPlan() qaLdTreePlan {
	return qaLdTreePlan{
		root:      []*qaPlanNode{qaLdLeaf(), qaLdLeaf(), qaLdLeaf()},
		leafSizes: []int{1, -1, 1},
		target:    1,
	}
}

func qaLdDepth0RootFullPlan(rootLimit int) qaLdTreePlan {
	root := make([]*qaPlanNode, rootLimit)
	sizes := make([]int, rootLimit)
	for i := range root {
		root[i] = qaLdLeaf()
		sizes[i] = 1
	}
	sizes[rootLimit-1] = -1
	return qaLdTreePlan{root: root, leafSizes: sizes, target: rootLimit - 1}
}

func qaLdDepth1NodeSplitPlan(nodeLimit int) qaLdTreePlan {
	targetChildren := make([]*qaPlanNode, nodeLimit)
	for i := range targetChildren {
		targetChildren[i] = qaLdLeaf()
	}
	sizes := make([]int, 0, nodeLimit+1)
	for i := 0; i < nodeLimit-1; i++ {
		sizes = append(sizes, 1)
	}
	sizes = append(sizes, -1, 1)
	return qaLdTreePlan{
		root:      []*qaPlanNode{qaLdInner(targetChildren...), qaLdInner(qaLdLeaf())},
		leafSizes: sizes,
		target:    nodeLimit - 1,
	}
}

func qaLdDepth1RootFullPlan(rootLimit, nodeLimit int) qaLdTreePlan {
	root := make([]*qaPlanNode, 0, rootLimit)
	targetChildren := make([]*qaPlanNode, nodeLimit)
	for i := range targetChildren {
		targetChildren[i] = qaLdLeaf()
	}
	root = append(root, qaLdInner(targetChildren...))
	sizes := make([]int, 0, nodeLimit+rootLimit-1)
	for i := 0; i < nodeLimit-1; i++ {
		sizes = append(sizes, 1)
	}
	sizes = append(sizes, -1)
	for i := 1; i < rootLimit; i++ {
		root = append(root, qaLdInner(qaLdLeaf()))
		sizes = append(sizes, 1)
	}
	return qaLdTreePlan{root: root, leafSizes: sizes, target: nodeLimit - 1}
}

func qaLdDepth2NodeSplitPlan(nodeLimit int) qaLdTreePlan {
	targetChildren := make([]*qaPlanNode, nodeLimit)
	for i := range targetChildren {
		targetChildren[i] = qaLdLeaf()
	}
	sizes := make([]int, 0, nodeLimit+1)
	for i := 0; i < nodeLimit-1; i++ {
		sizes = append(sizes, 1)
	}
	sizes = append(sizes, -1, 1)
	return qaLdTreePlan{
		root: []*qaPlanNode{qaInner2(
			qaLdInner(targetChildren...),
			qaLdInner(qaLdLeaf()),
		)},
		leafSizes: sizes,
		target:    nodeLimit - 1,
	}
}

func qaLdDepth2CascadePlan(nodeLimit int) qaLdTreePlan {
	children := make([]*qaPlanNode, 0, nodeLimit)
	sizes := make([]int, 0, 2*nodeLimit)
	for i := 0; i < nodeLimit-1; i++ {
		children = append(children, qaLdInner(qaLdLeaf()))
		sizes = append(sizes, 1)
	}
	fullLeaves := make([]*qaPlanNode, nodeLimit)
	for i := range fullLeaves {
		fullLeaves[i] = qaLdLeaf()
	}
	for i := 0; i < nodeLimit-1; i++ {
		sizes = append(sizes, 1)
	}
	sizes = append(sizes, -1)
	children = append(children, qaLdInner(fullLeaves...))
	return qaLdTreePlan{
		root:      []*qaPlanNode{qaInner2(children...)},
		leafSizes: sizes,
		target:    2 * (nodeLimit - 1),
	}
}

func qaLdDepth2MaxPlan(rootLimit, nodeLimit int) qaLdTreePlan {
	root := make([]*qaPlanNode, 0, rootLimit)
	children := make([]*qaPlanNode, 0, nodeLimit)
	sizes := make([]int, 0, 2*nodeLimit+rootLimit)
	for i := 0; i < nodeLimit-1; i++ {
		children = append(children, qaLdInner(qaLdLeaf()))
		sizes = append(sizes, 1)
	}
	fullLeaves := make([]*qaPlanNode, nodeLimit)
	for i := range fullLeaves {
		fullLeaves[i] = qaLdLeaf()
	}
	for i := 0; i < nodeLimit-1; i++ {
		sizes = append(sizes, 1)
	}
	sizes = append(sizes, -1)
	children = append(children, qaLdInner(fullLeaves...))
	root = append(root, qaLdInner(children...))
	for i := 1; i < rootLimit; i++ {
		root = append(root, qaLdInner(qaLdInner(qaLdLeaf())))
		sizes = append(sizes, 1)
	}
	return qaLdTreePlan{root: root, leafSizes: sizes, target: 2 * (nodeLimit - 1)}
}

// qaInner2 is qaLdInner with a distinct name for readability in nested
// literal plans.
func qaInner2(children ...*qaPlanNode) *qaPlanNode { return qaLdInner(children...) }

func qaLdAssertNames(t *testing.T, fs *FS, dir *Inode, want map[string]uint32) {
	t.Helper()
	got := qaLdReadNames(t, fs, dir)
	if len(got) != len(want) {
		t.Fatalf("ReadDir saw %d names, want %d", len(got), len(want))
	}
	for name, inode := range want {
		number, ok := got[name]
		if !ok {
			t.Fatalf("ReadDir missing %q", name)
		}
		if inode != 0 && number != inode {
			t.Fatalf("ReadDir %q inode %d, want %d", name, number, inode)
		}
	}
}

// qaLdInsertAndVerify inserts built.newName through the production writer,
// checks exact inode growth, all old names still resolve, enumeration and
// the whole-volume checker, then remounts read-only and repeats the
// observable checks.
func qaLdInsertAndVerify(t *testing.T, fs *FS, device *scratchDevice, built *qaLdBuiltTree, addedBlocks int) (*Inode, map[string]uint32) {
	t.Helper()
	dir := built.dir(t, fs)
	before := ok(fs.Inode(dir.Number))
	want := qaLdReadNames(t, fs, dir)
	if _, exists := want[built.newName]; exists {
		t.Fatalf("%s: candidate name %q already exists", built.key, built.newName)
	}
	if _, _, err := fs.Lookup(dir, []byte(built.newName)); KindOf(err) != KindNotFound {
		t.Fatalf("%s: candidate lookup before insert: %v, want not found", built.key, err)
	}
	qaLdLookupAll(t, fs, dir, built.names, want)
	created, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("%s: create into target leaf: %v", built.key, err)
	}
	want[built.newName] = created.Number
	after := ok(fs.Inode(before.Number))
	if after.Number != before.Number || after.Generation != before.Generation {
		t.Fatalf("%s: directory identity changed: %d/%d -> %d/%d", built.key,
			before.Number, before.Generation, after.Number, after.Generation)
	}
	if after.Flags&inodeFlagIndex == 0 {
		t.Fatalf("%s: directory lost the index flag", built.key)
	}
	wantSize := before.Size + uint64(addedBlocks)*uint64(fs.blockSize)
	if after.Size != wantSize {
		t.Fatalf("%s: directory size %d, want %d (%d blocks added)", built.key, after.Size, wantSize, addedBlocks)
	}
	wantBlocks := before.Blocks512 + uint64(addedBlocks)*uint64(fs.blockSize/512)
	if after.Blocks512 != wantBlocks {
		t.Fatalf("%s: directory blocks512 %d, want %d", built.key, after.Blocks512, wantBlocks)
	}
	parent, err := fs.dotDot(ok(fs.Inode(before.Number)))
	if err != nil || parent != RootInode {
		t.Fatalf("%s: dotdot %d, %v; want root inode %d", built.key, parent, err, RootInode)
	}
	qaLdLookupAll(t, fs, ok(fs.Inode(before.Number)), built.names, want)
	qaLdAssertNames(t, fs, ok(fs.Inode(before.Number)), want)
	// syncCheck commits and runs the in-process full volume checker.
	syncCheck(t, fs, device)
	reread := mount(t, device)
	rdir := built.dir(t, reread)
	qaLdLookupAll(t, reread, rdir, built.names, want)
	qaLdAssertNames(t, reread, rdir, want)
	return after, want
}

func TestQALargeDirLeafSplitWithRootRoom(t *testing.T) {
	built := qaLdBuilt(t, "split-leaf-d0", "many", false, qaLdLeafSplitPlan())
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	version, levels, count, limit := qaLdRootInfo(t, fs, dir)
	if version != hashHalfMD4 || levels != 0 || count != 3 || limit != qaLdMetaRootLimit {
		t.Fatalf("before root: version=%d levels=%d count=%d limit=%d", version, levels, count, limit)
	}
	after, _ := qaLdInsertAndVerify(t, fs, device, built, 1)
	_, levels, count, limit = qaLdRootInfo(t, fs, ok(fs.Inode(after.Number)))
	if levels != 0 || count != 4 || limit != qaLdMetaRootLimit {
		t.Fatalf("after leaf split: levels=%d count=%d limit=%d, want 0/4/%d", levels, count, limit, qaLdMetaRootLimit)
	}
	nodes := qaLdWalkIndex(t, fs, ok(fs.Inode(after.Number)))
	if len(nodes) != 1 || nodes[0].level != 0 || nodes[0].count != 4 {
		t.Fatalf("index walk after leaf split: %+v", nodes)
	}
}

func TestQALargeDirDepth0RootGrowth(t *testing.T) {
	built := qaLdBuilt(t, "grow-depth0-root-full", "many", false, qaLdDepth0RootFullPlan(qaLdMetaRootLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	_, levels, count, limit := qaLdRootInfo(t, fs, dir)
	if levels != 0 || count != qaLdMetaRootLimit || limit != qaLdMetaRootLimit {
		t.Fatalf("before root growth: levels=%d count=%d limit=%d", levels, count, limit)
	}
	after, _ := qaLdInsertAndVerify(t, fs, device, built, 2)
	_, levels, count, limit = qaLdRootInfo(t, fs, ok(fs.Inode(after.Number)))
	if levels != 1 || count != 1 || limit != qaLdMetaRootLimit {
		t.Fatalf("after root growth: levels=%d count=%d limit=%d", levels, count, limit)
	}
	nodes := qaLdWalkIndex(t, fs, ok(fs.Inode(after.Number)))
	if len(nodes) != 2 || nodes[0].level != 0 || nodes[1].level != 1 {
		t.Fatalf("index walk after root growth: %+v", nodes)
	}
	if nodes[1].count != 508 {
		t.Fatalf("first interior node count %d, want 508", nodes[1].count)
	}
	if nodes[1].limit != qaLdMetaNodeLimit {
		t.Fatalf("interior node limit %d, want %d", nodes[1].limit, qaLdMetaNodeLimit)
	}
}

func TestQALargeDirDepth1NodeSplit(t *testing.T) {
	built := qaLdBuilt(t, "split-node-d1", "many", false, qaLdDepth1NodeSplitPlan(qaLdMetaNodeLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	_, levels, count, _ := qaLdRootInfo(t, fs, dir)
	if levels != 1 || count != 2 {
		t.Fatalf("before node split: levels=%d count=%d", levels, count)
	}
	beforeNodes := qaLdWalkIndex(t, fs, dir)
	if len(beforeNodes) != 3 || beforeNodes[1].level != 1 || beforeNodes[1].count != qaLdMetaNodeLimit {
		t.Fatalf("before node split walk: %+v", beforeNodes)
	}
	after, _ := qaLdInsertAndVerify(t, fs, device, built, 2)
	afterDir := ok(fs.Inode(after.Number))
	_, levels, count, _ = qaLdRootInfo(t, fs, afterDir)
	if levels != 1 || count != 3 {
		t.Fatalf("after node split: levels=%d count=%d, want 1/3", levels, count)
	}
	nodes := qaLdWalkIndex(t, fs, afterDir)
	if len(nodes) != 4 || nodes[0].level != 0 {
		t.Fatalf("after node split walk: %+v", nodes)
	}
	levelOne := []qaLdIndexNode{}
	for _, node := range nodes {
		if node.level == 1 {
			if node.count > qaLdMetaNodeLimit || node.limit != qaLdMetaNodeLimit {
				t.Fatalf("node count/limit %d/%d", node.count, node.limit)
			}
			levelOne = append(levelOne, node)
		}
	}
	if len(levelOne) != 3 {
		t.Fatalf("level-1 node count %d, want 3", len(levelOne))
	}
	sawHalf, sawOther := false, false
	for _, node := range levelOne {
		if node.count == qaLdMetaNodeLimit/2 {
			sawHalf = true
		}
		if node.count == 1 {
			sawOther = true
		}
	}
	if !sawHalf || !sawOther {
		t.Fatalf("split level-1 nodes lack half/other counts: %+v", levelOne)
	}
}

func TestQALargeDirDepth1RootFullOrdinaryENOSPC(t *testing.T) {
	built := qaLdBuilt(t, "max-depth1-ordinary", "many", false, qaLdDepth1RootFullPlan(qaLdMetaRootLimit, qaLdMetaNodeLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	if err := fs.Sync(); err != nil {
		t.Fatalf("sync before failure: %v", err)
	}
	rawBefore := append([]byte(nil), device.data...)
	writesBefore := device.writes
	beforeNames := qaLdReadNames(t, fs, dir)
	_, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	wantKind(t, err, KindNoSpace)
	if device.writes != writesBefore || !bytes.Equal(device.data, rawBefore) {
		t.Fatal("refused maximum-depth insert wrote to the device")
	}
	if fs.State() != StateReadyRW {
		t.Fatalf("state after ENOSPC: %v", fs.State())
	}
	qaLdAssertNames(t, fs, dir, beforeNames)
	qaLdLookupAll(t, fs, dir, built.names, beforeNames)
	if _, _, err := fs.Lookup(dir, []byte(built.newName)); KindOf(err) != KindNotFound {
		t.Fatalf("candidate after refused insert: %v", err)
	}
	checkVolume(t, device)
	_, levels, count, _ := qaLdRootInfo(t, fs, dir)
	if levels != 1 || count != qaLdMetaRootLimit {
		t.Fatalf("root changed after ENOSPC: levels=%d count=%d", levels, count)
	}
}

func TestQALargeDirDepth1RootGrowthCascadeLargeDir(t *testing.T) {
	built := qaLdBuilt(t, "grow-depth1-root-full-large", "many", true, qaLdDepth1RootFullPlan(qaLdMetaRootLimit, qaLdMetaNodeLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	_, levels, count, _ := qaLdRootInfo(t, fs, dir)
	if levels != 1 || count != qaLdMetaRootLimit {
		t.Fatalf("before root growth 1->2: levels=%d count=%d", levels, count)
	}
	after, _ := qaLdInsertAndVerify(t, fs, device, built, 3)
	afterDir := ok(fs.Inode(after.Number))
	_, levels, count, _ = qaLdRootInfo(t, fs, afterDir)
	if levels != 2 || count != 1 {
		t.Fatalf("after root growth 1->2: levels=%d count=%d, want 2/1", levels, count)
	}
	nodes := qaLdWalkIndex(t, fs, afterDir)
	levelOne, levelTwo := 0, 0
	childCounts := map[int]int{}
	for _, node := range nodes {
		switch node.level {
		case 0:
			if node.count != 1 {
				t.Fatalf("root count after growth %d", node.count)
			}
		case 1:
			levelOne++
			if node.count != 508 {
				t.Fatalf("new level-1 node count %d, want 508", node.count)
			}
		case 2:
			levelTwo++
			childCounts[node.count]++
			if node.count > qaLdMetaNodeLimit || node.limit != qaLdMetaNodeLimit {
				t.Fatalf("level-2 count/limit %d/%d", node.count, node.limit)
			}
		}
	}
	if levelOne != 1 || levelTwo != qaLdMetaRootLimit+1 {
		t.Fatalf("level nodes: level1=%d level2=%d, want 1/%d", levelOne, levelTwo, qaLdMetaRootLimit+1)
	}
	if childCounts[255] != 1 || childCounts[256] != 1 || childCounts[1] != qaLdMetaRootLimit-1 {
		t.Fatalf("level-2 child counts after cascade: %v", childCounts)
	}
}

func TestQALargeDirDepth2NodeSplit(t *testing.T) {
	built := qaLdBuilt(t, "split-node-d2", "many", true, qaLdDepth2NodeSplitPlan(qaLdMetaNodeLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	_, levels, count, _ := qaLdRootInfo(t, fs, dir)
	if levels != 2 || count != 1 {
		t.Fatalf("before depth-2 node split: levels=%d count=%d", levels, count)
	}
	before := qaLdWalkIndex(t, fs, dir)
	if len(before) != 4 || before[2].level != 2 || before[2].count != qaLdMetaNodeLimit {
		t.Fatalf("before depth-2 node split walk: %+v", before)
	}
	after, _ := qaLdInsertAndVerify(t, fs, device, built, 2)
	afterDir := ok(fs.Inode(after.Number))
	_, levels, count, _ = qaLdRootInfo(t, fs, afterDir)
	if levels != 2 || count != 1 {
		t.Fatalf("after depth-2 node split: levels=%d count=%d", levels, count)
	}
	nodes := qaLdWalkIndex(t, fs, afterDir)
	levelOne, levelTwo := []qaLdIndexNode{}, []qaLdIndexNode{}
	for _, node := range nodes {
		if node.level == 1 {
			levelOne = append(levelOne, node)
		}
		if node.level == 2 {
			levelTwo = append(levelTwo, node)
		}
	}
	if len(levelOne) != 1 || levelOne[0].count != 3 {
		t.Fatalf("level-1 nodes after split: %+v", levelOne)
	}
	if len(levelTwo) != 3 {
		t.Fatalf("level-2 nodes after split: %+v", levelTwo)
	}
	saw := map[int]bool{}
	for _, node := range levelTwo {
		saw[node.count] = true
	}
	if !saw[255] || !saw[256] || !saw[1] {
		t.Fatalf("level-2 counts after split: %+v", levelTwo)
	}
}

func TestQALargeDirDepth2Cascade(t *testing.T) {
	built := qaLdBuilt(t, "cascade-d2", "many", true, qaLdDepth2CascadePlan(qaLdMetaNodeLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	_, levels, count, _ := qaLdRootInfo(t, fs, dir)
	if levels != 2 || count != 1 {
		t.Fatalf("before cascade: levels=%d count=%d", levels, count)
	}
	after, _ := qaLdInsertAndVerify(t, fs, device, built, 3)
	afterDir := ok(fs.Inode(after.Number))
	_, levels, count, _ = qaLdRootInfo(t, fs, afterDir)
	if levels != 2 || count != 2 {
		t.Fatalf("after cascade: levels=%d count=%d, want 2/2", levels, count)
	}
	nodes := qaLdWalkIndex(t, fs, afterDir)
	levelOne, levelTwo := []qaLdIndexNode{}, []qaLdIndexNode{}
	for _, node := range nodes {
		if node.count > qaLdMetaNodeLimit {
			t.Fatalf("node count %d over limit %d", node.count, qaLdMetaNodeLimit)
		}
		if node.level == 1 {
			levelOne = append(levelOne, node)
		}
		if node.level == 2 {
			levelTwo = append(levelTwo, node)
		}
	}
	if len(levelOne) != 2 {
		t.Fatalf("level-1 nodes %d, want 2", len(levelOne))
	}
	counts := map[int]int{}
	for _, node := range levelOne {
		counts[node.count]++
	}
	if counts[255] != 1 || counts[256] != 1 {
		t.Fatalf("split level-1 counts: %v", counts)
	}
	// Old A's 510 children split into 255+255; B split 255/255 and then
	// received the leaf separator: counts 255 and 256. The 509 minimal
	// level-2 nodes stay unchanged.
	counts = map[int]int{}
	for _, node := range levelTwo {
		counts[node.count]++
	}
	if counts[255] != 1 || counts[256] != 1 || counts[1] != qaLdMetaNodeLimit-1 {
		t.Fatalf("level-2 counts after cascade: %v", counts)
	}
}

func TestQALargeDirDepth2MaxENOSPC(t *testing.T) {
	built := qaLdBuilt(t, "max-depth2-large", "many", true, qaLdDepth2MaxPlan(qaLdMetaRootLimit, qaLdMetaNodeLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	if err := fs.Sync(); err != nil {
		t.Fatalf("sync before max-depth ENOSPC: %v", err)
	}
	rawBefore := append([]byte(nil), device.data...)
	writesBefore := device.writes
	beforeNames := qaLdReadNames(t, fs, dir)
	_, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	wantKind(t, err, KindNoSpace)
	if device.writes != writesBefore || !bytes.Equal(device.data, rawBefore) {
		t.Fatal("refused maximum-depth-2 insert wrote to the device")
	}
	if fs.State() != StateReadyRW {
		t.Fatalf("state after max-depth ENOSPC: %v", fs.State())
	}
	qaLdAssertNames(t, fs, dir, beforeNames)
	qaLdLookupAll(t, fs, dir, built.names, beforeNames)
	if _, _, err := fs.Lookup(dir, []byte(built.newName)); KindOf(err) != KindNotFound {
		t.Fatalf("candidate after refused max-depth insert: %v", err)
	}
	_, levels, count, limit := qaLdRootInfo(t, fs, dir)
	if levels != 2 || count != qaLdMetaRootLimit || limit != qaLdMetaRootLimit {
		t.Fatalf("root changed after max-depth ENOSPC: levels=%d count=%d limit=%d", levels, count, limit)
	}
	checkVolume(t, device)
	// A second refusal must not have accumulated state either.
	_, err = fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	wantKind(t, err, KindNoSpace)
	if !bytes.Equal(device.data, rawBefore) {
		t.Fatal("repeated refused insert changed the device image")
	}
}

func TestQALargeDirCRC16RootGrowth(t *testing.T) {
	built := qaLdBuilt(t, "grow-depth0-root-full-crc16", "legacy", false, qaLdDepth0RootFullPlan(qaLdCRCRootLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	_, levels, count, limit := qaLdRootInfo(t, fs, dir)
	if levels != 0 || count != qaLdCRCRootLimit || limit != qaLdCRCRootLimit {
		t.Fatalf("before CRC16 root growth: levels=%d count=%d limit=%d", levels, count, limit)
	}
	after, _ := qaLdInsertAndVerify(t, fs, device, built, 2)
	afterDir := ok(fs.Inode(after.Number))
	_, levels, count, limit = qaLdRootInfo(t, fs, afterDir)
	if levels != 1 || count != 1 || limit != qaLdCRCRootLimit {
		t.Fatalf("after CRC16 root growth: levels=%d count=%d limit=%d", levels, count, limit)
	}
	nodes := qaLdWalkIndex(t, fs, afterDir)
	if len(nodes) != 2 || nodes[1].count != qaLdCRCRootLimit+1 || nodes[1].limit != qaLdCRCNodeLimit {
		t.Fatalf("CRC16 grown node: %+v", nodes)
	}
}
