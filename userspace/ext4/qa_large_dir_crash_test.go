package ext4

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

type qaLdCrashRun struct {
	built               *qaLdBuiltTree
	device              *crashDevice
	dirNumber           uint32
	start               int
	commitEvent         int
	end                 int
	oldNames            map[string]uint32
	newNames            map[string]uint32
	oldDepth            int
	newDepth            int
	oldVersion          uint8
	newVersion          uint8
	oldRootCount        int
	newRootCount        int
	rootLimit           int
	nodeLimit           int
	leafLimit           int
	metadataCsum        bool
	largeDir            bool
	oldManifest         string
	newManifest         string
	oldNodes            []qaLdIndexNode
	newNodes            []qaLdIndexNode
	targetSeq           uint32
	journalSuperBlock   uint64
	initialJournalStart uint32
	firstFlush          int
	secondFlush         int
	firstHome           int
	commitBlock         uint64
	descriptorBlocks    []uint64
	metadataBlocks      []uint64
	preHomeBlocks       map[uint64][]byte
	newHomeBlocks       map[uint64][]byte
	eventClasses        []string
}

// qaLdLogTags decodes every descriptor tag through the production journal
// layout, the same way the commit writer encoded them. The raw Python
// checker performs the same walk independently.
func qaLdLogTags(log *journalLog, data []byte) ([]journalTag, error) {
	offset := jbd2HeaderBytes
	limit := len(data) - log.tailBytes()
	var tags []journalTag
	for offset+log.tagBytes() <= limit {
		tag := log.decodeTag(data[offset:])
		tags = append(tags, tag)
		offset += log.tagBytes()
		if tag.flags&jbd2FlagSameUUID == 0 {
			offset += jbd2UUIDBytes
		}
		if offset > limit {
			return nil, fmt.Errorf("descriptor tag crosses the log block limit")
		}
		if tag.flags&jbd2FlagLastTag != 0 {
			return tags, nil
		}
	}
	return nil, fmt.Errorf("descriptor has no last tag")
}

// qaLdExpectedLogCopy is the exact bytes commitLog writes into the log for
// a home block: a block beginning with the JBD2 magic has that word zeroed
// and carries the escape flag.
func qaLdExpectedLogCopy(home []byte) []byte {
	copyData := append([]byte(nil), home...)
	if be32(copyData, 0) == jbd2Magic {
		putBE32(copyData, 0)
	}
	return copyData
}

// qaLdAnalyzeCrashWindow identifies the target transaction's descriptor(s),
// metadata copies, first fence, commit, second fence and checkpoint home
// writes solely from the recorded device event stream. It also establishes
// the pre-operation and post-Sync writer images of every tagged metadata
// block, so expected crash outcomes never require mounting a crash image.
func qaLdAnalyzeCrashWindow(t *testing.T, run *qaLdCrashRun) {
	t.Helper()
	device := run.device
	events := device.events
	bs := device.blockSize
	log := device.log
	classes := device.classify()
	run.eventClasses = classes
	var flushes []int
	for i := run.start; i < run.end; i++ {
		if events[i].flush {
			flushes = append(flushes, i)
		}
	}
	if len(flushes) != 2 {
		t.Fatalf("%s: target Sync window has %d flushes %v, want exactly the two commit fences", run.built.key, len(flushes), flushes)
	}
	f1, f2 := flushes[0], flushes[1]
	c := f1 + 1
	if c >= run.end || events[c].flush || classes[c] != classCommit {
		t.Fatalf("%s: event %d after first fence is not the target commit block", run.built.key, c)
	}
	commitData := events[c].data
	if len(commitData) != int(bs) || be32(commitData, 0) != jbd2Magic ||
		be32(commitData, 4) != jbd2Commit || be32(commitData, 8) != run.targetSeq {
		t.Fatalf("%s: event %d is not a well-formed commit for target sequence %d", run.built.key, c, run.targetSeq)
	}
	if f2 != c+1 {
		t.Fatalf("%s: second fence at event %d, want %d immediately after target commit", run.built.key, f2, c+1)
	}
	firstHome := f2 + 1
	var descriptorBlocks []uint64
	var metadataBlocks []uint64
	var copyData [][]byte
	index := run.start
	for index < f1 {
		event := &events[index]
		if event.flush {
			t.Fatalf("%s: flush at %d inside log body", run.built.key, index)
		}
		switch classes[index] {
		case classDescriptor:
			if be32(event.data, 0) != jbd2Magic || be32(event.data, 4) != jbd2Descriptor ||
				be32(event.data, 8) != run.targetSeq {
				t.Fatalf("%s: descriptor event %d has wrong header or sequence", run.built.key, index)
			}
			tags, err := qaLdLogTags(log, event.data)
			if err != nil {
				t.Fatalf("%s: descriptor event %d: %v", run.built.key, index, err)
			}
			if len(tags) == 0 {
				t.Fatalf("%s: descriptor event %d has no tags", run.built.key, index)
			}
			descriptorBlocks = append(descriptorBlocks, event.offset/bs)
			index++
			for _, tag := range tags {
				if index >= f1 || events[index].flush || !log.inLog(events[index].offset/bs) {
					t.Fatalf("%s: metadata copy for block %d at event %d is not a journal log write before the first fence", run.built.key, tag.block, index)
				}
				metadataBlocks = append(metadataBlocks, tag.block)
				copyData = append(copyData, append([]byte(nil), events[index].data...))
				index++
			}
		case classRevoke:
			index++
		default:
			t.Fatalf("%s: unexpected event %d class %s before first fence; events: %s",
				run.built.key, index, classes[index], qaUninitDescribeEvents(events, log, run.start, run.end, bs))
		}
	}
	if index != f1 || len(descriptorBlocks) == 0 || len(metadataBlocks) == 0 {
		t.Fatalf("%s: target log body ended at %d (first fence %d), descriptors=%v metadata=%d",
			run.built.key, index, f1, descriptorBlocks, len(metadataBlocks))
	}
	if run.end != firstHome+len(metadataBlocks) {
		t.Fatalf("%s: target window ends at %d, want %d after %d checkpoint metadata writes; events: %s",
			run.built.key, run.end, firstHome+len(metadataBlocks), len(metadataBlocks),
			qaUninitDescribeEvents(events, log, run.start, run.end, bs))
	}
	preImage := device.landed(run.start)
	run.preHomeBlocks = map[uint64][]byte{}
	run.newHomeBlocks = map[uint64][]byte{}
	for i, block := range metadataBlocks {
		if i > 0 && block <= metadataBlocks[i-1] {
			t.Fatalf("%s: target metadata blocks are not strictly ascending: %v", run.built.key, metadataBlocks)
		}
		event := events[firstHome+i]
		if event.flush || event.offset != block*bs {
			t.Fatalf("%s: checkpoint event %d is not the home write of target block %d", run.built.key, firstHome+i, block)
		}
		pre := append([]byte(nil), preImage[block*bs:(block+1)*bs]...)
		now := append([]byte(nil), device.current[block*bs:(block+1)*bs]...)
		if !bytes.Equal(event.data, now) {
			t.Fatalf("%s: checkpoint home write for block %d differs from the writer image after Sync", run.built.key, block)
		}
		if !bytes.Equal(copyData[i], qaLdExpectedLogCopy(now)) {
			t.Fatalf("%s: journal metadata copy %d for block %d does not match the committed new home content", run.built.key, i, block)
		}
		if bytes.Equal(pre, now) {
			t.Fatalf("%s: tagged target metadata block %d did not change from its pre-operation value", run.built.key, block)
		}
		run.preHomeBlocks[block] = pre
		run.newHomeBlocks[block] = now
	}
	run.firstFlush = f1
	run.commitEvent = c
	run.secondFlush = f2
	run.firstHome = firstHome
	run.descriptorBlocks = descriptorBlocks
	run.metadataBlocks = metadataBlocks
	run.commitBlock = events[c].offset / bs
	// The main commit must be the only target-sequence commit in the full trace.
	count, last := 0, -1
	for i, event := range events {
		if event.flush || !log.inLog(event.offset/bs) {
			continue
		}
		if be32(event.data, 0) == jbd2Magic && be32(event.data, 4) == jbd2Commit && be32(event.data, 8) == run.targetSeq {
			count++
			last = i
		}
	}
	if count != 1 || last != c {
		t.Fatalf("%s: target sequence %d commits in full trace = %d (last %d), want exactly one at %d", run.built.key, run.targetSeq, count, last, c)
	}
}

func qaLdRecoverNames(t *testing.T, image []byte, dirNumber uint32) (*FS, map[string]uint32) {
	t.Helper()
	device := &scratchDevice{data: image}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("recovery mount: %v", err)
	}
	inode, err := fs.Inode(dirNumber)
	if err != nil {
		t.Fatalf("recovery inode %d: %v", dirNumber, err)
	}
	names := map[string]uint32{}
	if _, err := fs.ReadDir(inode, 0, func(entry *DirEntry) bool {
		names[string(entry.Name())] = entry.Inode
		return true
	}); err != nil {
		t.Fatalf("recovery ReadDir: %v", err)
	}
	return fs, names
}

func qaLdCheckRecovered(t *testing.T, run *qaLdCrashRun, image []byte, wantNew bool, label string) {
	t.Helper()
	fs, got := qaLdRecoverNames(t, image, run.dirNumber)
	want := run.oldNames
	wantDepth := run.oldDepth
	if wantNew {
		want = run.newNames
		wantDepth = run.newDepth
	}
	if len(got) != len(want) {
		t.Fatalf("%s: recovered %d names, want %d (new=%v)", label, len(got), len(want), wantNew)
	}
	for name, inode := range want {
		if got[name] != inode {
			t.Fatalf("%s: recovered %q inode %d, want %d", label, name, got[name], inode)
		}
	}
	for name := range got {
		if _, exists := want[name]; !exists {
			t.Fatalf("%s: recovered unexpected %q", label, name)
		}
	}
	inode, err := fs.Inode(run.dirNumber)
	if err != nil {
		t.Fatalf("%s: recovered dir inode: %v", label, err)
	}
	_, levels, _, _ := qaLdRootInfo(t, fs, inode)
	if levels != wantDepth {
		t.Fatalf("%s: recovered depth %d, want %d", label, levels, wantDepth)
	}
	if !wantNew {
		if _, _, err := fs.Lookup(inode, []byte(run.built.newName)); KindOf(err) != KindNotFound {
			t.Fatalf("%s: new name visible in old tree: %v", label, err)
		}
	} else if _, _, err := fs.Lookup(inode, []byte(run.built.newName)); err != nil {
		t.Fatalf("%s: new name missing in new tree: %v", label, err)
	}
	for _, name := range run.built.names {
		if _, _, err := fs.Lookup(inode, []byte(name)); err != nil {
			t.Fatalf("%s: lost old name %q: %v", label, name, err)
		}
	}
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s: recovery unmount: %v", label, err)
	}
}

func qaLdRecordCrashRun(t *testing.T, built *qaLdBuiltTree) *qaLdCrashRun {
	t.Helper()
	image := append([]byte(nil), built.data...)
	device := newCrashDevice(image)
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("%s: crash mount: %v", built.key, err)
	}
	dir := built.dir(t, fs)
	if err := fs.Sync(); err != nil {
		t.Fatalf("%s: crash baseline sync: %v", built.key, err)
	}
	oldNames := qaLdReadNames(t, fs, dir)
	oldVersion, oldDepth, oldRootCount, rootLimit := qaLdRootInfo(t, fs, dir)
	oldManifest := volumeManifest(t, fs)
	oldNodes := qaLdWalkIndex(t, fs, dir)
	nodeLimit := qaLdNodeLimit(fs)
	leafLimit := fs.leafLimit()
	metadataCsum := fs.sb.HasMetadataCsum()
	largeDir := fs.sb.Features.Incompat&incompatLargeDir != 0
	start := len(device.events)
	targetSeq := fs.log.seq
	journalSuperBlock := fs.log.superBlock
	journalSuperRaw := device.current[journalSuperBlock*device.blockSize : (journalSuperBlock+1)*device.blockSize]
	if be32(journalSuperRaw, 0) != jbd2Magic || be32(journalSuperRaw, 4) != jbd2SuperblockV2 {
		t.Fatalf("%s: journal superblock before target has bad header", built.key)
	}
	initialJournalStart := be32(journalSuperRaw, 0x1C)
	if initialJournalStart == 0 {
		t.Fatalf("%s: journal is not active after baseline Sync", built.key)
	}
	created, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("%s: crash operation: %v", built.key, err)
	}
	if len(device.events) != start {
		t.Fatalf("%s: staging target operation emitted %d device events before Sync", built.key, len(device.events)-start)
	}
	if fs.log.seq != targetSeq {
		t.Fatalf("%s: staging changed journal sequence %d -> %d", built.key, targetSeq, fs.log.seq)
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("%s: crash operation sync: %v", built.key, err)
	}
	end := len(device.events)
	dir = ok(fs.Inode(dir.Number))
	newNames := map[string]uint32{}
	for name, inode := range oldNames {
		newNames[name] = inode
	}
	newNames[built.newName] = created.Number
	newVersion, newDepth, newRootCount, newRootLimit := qaLdRootInfo(t, fs, dir)
	if newRootLimit != rootLimit || newVersion != oldVersion {
		t.Fatalf("%s: root limit/version changed old=%d/%d new=%d/%d", built.key, rootLimit, oldVersion, newRootLimit, newVersion)
	}
	newManifest := volumeManifest(t, fs)
	newNodes := qaLdWalkIndex(t, fs, dir)
	classes := device.classify()
	commit := -1
	var commitBlock uint64
	for i := start; i < end; i++ {
		if classes[i] == classCommit {
			commit = i
			commitBlock = device.events[i].offset / device.blockSize
			break
		}
	}
	if commit < 0 {
		t.Fatalf("%s: crash run has no journal commit event in [%d,%d)", built.key, start, end)
	}
	run := &qaLdCrashRun{
		built:               built,
		device:              device,
		dirNumber:           dir.Number,
		start:               start,
		commitEvent:         commit,
		end:                 end,
		oldNames:            oldNames,
		newNames:            newNames,
		oldDepth:            oldDepth,
		newDepth:            newDepth,
		oldVersion:          oldVersion,
		newVersion:          newVersion,
		oldRootCount:        oldRootCount,
		newRootCount:        newRootCount,
		rootLimit:           rootLimit,
		nodeLimit:           nodeLimit,
		leafLimit:           leafLimit,
		metadataCsum:        metadataCsum,
		largeDir:            largeDir,
		oldManifest:         oldManifest,
		newManifest:         newManifest,
		oldNodes:            oldNodes,
		newNodes:            newNodes,
		targetSeq:           targetSeq,
		journalSuperBlock:   journalSuperBlock,
		initialJournalStart: initialJournalStart,
		commitBlock:         commitBlock,
		eventClasses:        classes,
	}
	qaLdAnalyzeCrashWindow(t, run)
	return run
}

func (run *qaLdCrashRun) commitLanded(image []byte) bool {
	event := run.device.events[run.commitEvent]
	if event.flush || len(event.data) != int(run.device.blockSize) {
		return false
	}
	return bytes.Equal(image[event.offset:event.offset+uint64(len(event.data))], event.data)
}

func qaLdCheckAllCrashPoints(t *testing.T, run *qaLdCrashRun) {
	t.Helper()
	random := rand.New(rand.NewSource(int64(run.start*131 + run.commitEvent)))
	for point := run.start; point <= run.end; point++ {
		// Landed prefix: every write before the cut is fully durable. The
		// commit block itself decides old versus new.
		landed := run.device.landed(point)
		wantNew := point > run.commitEvent
		label := fmt.Sprintf("landed point %d/%d commit=%d", point, run.end, run.commitEvent)
		qaLdCheckRecovered(t, run, landed, wantNew, label)

		// Power-cut model: writes after the last flush may be absent or
		// torn at sector granularity. The recovered tree is new iff the
		// commit block itself is fully present.
		cut := run.device.imageAt(point, random)
		qaLdCheckRecovered(t, run, cut, run.commitLanded(cut), fmt.Sprintf("powercut point %d/%d", point, run.end))
	}
	// Representative full-volume checks on an old cut, a committed cut
	// before checkpoint completion, and the final state.
	mid := run.commitEvent + 1
	if mid > run.end {
		mid = run.end
	}
	for _, point := range []int{run.commitEvent, mid, run.end} {
		checkVolume(t, &scratchDevice{data: run.device.imageAt(point, rand.New(rand.NewSource(int64(point))))})
	}
}

func TestQALargeDirCrashCutsLeafSplit(t *testing.T) {
	built := qaLdBuilt(t, "split-leaf-d0", "many", false, qaLdLeafSplitPlan())
	run := qaLdRecordCrashRun(t, built)
	if run.oldDepth != 0 || run.newDepth != 0 {
		t.Fatalf("leaf split crash depths old=%d new=%d", run.oldDepth, run.newDepth)
	}
	qaLdCheckAllCrashPoints(t, run)
}

func TestQALargeDirCrashCutsNodeSplit(t *testing.T) {
	built := qaLdBuilt(t, "split-node-d1", "many", false, qaLdDepth1NodeSplitPlan(qaLdMetaNodeLimit))
	run := qaLdRecordCrashRun(t, built)
	if run.oldDepth != 1 || run.newDepth != 1 {
		t.Fatalf("node split crash depths old=%d new=%d", run.oldDepth, run.newDepth)
	}
	qaLdCheckAllCrashPoints(t, run)
}

func TestQALargeDirCrashCutsRootGrowth01(t *testing.T) {
	built := qaLdBuilt(t, "grow-depth0-root-full", "many", false, qaLdDepth0RootFullPlan(qaLdMetaRootLimit))
	run := qaLdRecordCrashRun(t, built)
	if run.oldDepth != 0 || run.newDepth != 1 {
		t.Fatalf("root growth 0->1 crash depths old=%d new=%d", run.oldDepth, run.newDepth)
	}
	qaLdCheckAllCrashPoints(t, run)
}

func TestQALargeDirCrashCutsRootGrowth12Cascade(t *testing.T) {
	built := qaLdBuilt(t, "grow-depth1-root-full-large", "many", true, qaLdDepth1RootFullPlan(qaLdMetaRootLimit, qaLdMetaNodeLimit))
	run := qaLdRecordCrashRun(t, built)
	if run.oldDepth != 1 || run.newDepth != 2 {
		t.Fatalf("root growth 1->2 crash depths old=%d new=%d", run.oldDepth, run.newDepth)
	}
	qaLdCheckAllCrashPoints(t, run)
}
