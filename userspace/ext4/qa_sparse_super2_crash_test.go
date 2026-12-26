package ext4

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

type qaSparseProfile struct {
	Name     string
	Label    string
	DescSize int
	TagWidth int
}

var qaSparseProfiles = []qaSparseProfile{
	{Name: "sparse-super2", Label: "csum", DescSize: 64, TagWidth: 16},
	{Name: "sparse-super2-gdt", Label: "gdt", DescSize: 32, TagWidth: 8},
}

// qaSparseDecodeTags independently decodes the descriptor tags for the two
// M8c journal profiles: checksum v3 uses the 16-byte tag (block, flags,
// high word, checksum); the GDT_CSUM profile uses the 8-byte legacy tag.
func qaSparseDecodeTags(data []byte, csum int, is64 bool) ([]uint64, error) {
	tagSize := 8
	if csum == 3 {
		tagSize = 16
	} else if is64 {
		tagSize = 12
	}
	var blocks []uint64
	last := false
	tail := 0
	if csum != 0 {
		tail = jbd2TailBytes
	}
	limit := len(data) - tail
	for offset := jbd2HeaderBytes; offset+tagSize <= limit; {
		block := uint64(be32(data, offset))
		var flags, high uint32
		if csum == 3 {
			flags = be32(data, offset+4)
			high = be32(data, offset+8)
		} else {
			flags = uint32(be16(data, offset+6))
			if is64 {
				high = be32(data, offset+8)
			}
		}
		if is64 {
			block |= uint64(high) << 32
		} else if high != 0 {
			return nil, fmt.Errorf("32-bit tag carries a high block word")
		}
		blocks = append(blocks, block)
		offset += tagSize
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

func qaSparseProfileFor(t testing.TB, name string) qaSparseProfile {
	t.Helper()
	for _, profile := range qaSparseProfiles {
		if profile.Name == name {
			return profile
		}
	}
	t.Fatalf("unknown sparse_super2 crash profile %q", name)
	return qaSparseProfile{}
}

type qaSparseTargetRun struct {
	profile           qaSparseProfile
	device            *crashDevice
	fs                *FS
	oldManifest       string
	newManifest       string
	targetSeq         uint32
	t0, t1            int
	firstFlush        int
	commitIndex       int
	secondFlush       int
	firstHome         int
	cutOld, cutNew    int
	metaBlocks        []uint64
	preHomeBlocks     map[uint64][]byte
	newHomeBlocks     map[uint64][]byte
	copyBlock         map[uint64]uint64
	oldCutImage       []byte
	committedCutImage []byte
	descriptorBlock   uint64
	descriptorData    []byte
	commitBlock       uint64
	commitData        []byte
	journalSuperBlock uint64
	journalStart      uint32
	tagWidth          int
	journalCsum       int
	preFreeBlocks     uint64
	preFreeInodes     uint32
	postFreeBlocks    uint64
	postFreeInodes    uint32
	tAfterSync        int
	tEnd              int
	reclaimStart      uint32
	baselineImage     []byte
}

func qaSparseBlocksList(blocks []uint64) string {
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		parts = append(parts, fmt.Sprintf("%d", block))
	}
	return joinStrings(parts, ",")
}

func joinStrings(parts []string, separator string) string {
	out := ""
	for index, part := range parts {
		if index > 0 {
			out += separator
		}
		out += part
	}
	return out
}

func qaSparseDescribeEvents(events []crashEvent, log *journalLog, from, to int, bs uint64) string {
	var buf bytes.Buffer
	if from < 0 {
		from = 0
	}
	if to > len(events) {
		to = len(events)
	}
	for index := from; index < to; index++ {
		event := events[index]
		if event.flush {
			fmt.Fprintf(&buf, "%d:flush ", index)
			continue
		}
		block := event.offset / bs
		class := "home"
		if log.inLog(block) {
			class = "log"
			if len(event.data) >= 12 && be32(event.data, 0) == jbd2Magic {
				switch be32(event.data, 4) {
				case jbd2Descriptor:
					class = "desc"
				case jbd2Commit:
					class = "commit"
				case jbd2Revoke:
					class = "revoke"
				}
			}
		} else if block == 0 {
			class = "super"
		}
		fmt.Fprintf(&buf, "%d:%s:%d ", index, class, block)
	}
	return buf.String()
}

func qaSparseAnalyzeTarget(t *testing.T, run *qaSparseTargetRun, baseline, after []byte) {
	t.Helper()
	log := run.fs.log
	events := run.device.events
	bs := qaSparseBlockSize
	start, end := run.t0, run.t1
	blockAt := func(index int) uint64 { return events[index].offset / bs }
	// Tags are decoded independently using the pinned journal descriptor format.
	block := func(image []byte, number uint64) []byte {
		off := number * bs
		if off+bs > uint64(len(image)) {
			t.Fatalf("block %d outside image", number)
		}
		return image[off : off+bs]
	}
	var descriptors, commits, flushes []int
	for index := start; index < end; index++ {
		if events[index].flush {
			flushes = append(flushes, index)
			continue
		}
		if !log.inLog(blockAt(index)) {
			continue
		}
		data := events[index].data
		if be32(data, 0) != jbd2Magic {
			continue
		}
		switch be32(data, 4) {
		case jbd2Descriptor:
			if be32(data, 8) == run.targetSeq {
				descriptors = append(descriptors, index)
			}
		case jbd2Commit:
			if be32(data, 8) == run.targetSeq {
				commits = append(commits, index)
			}
		}
	}
	if len(descriptors) != 1 || len(commits) != 1 {
		t.Fatalf("%s: target window descriptors=%v commits=%v, want one each; events: %s",
			run.profile.Name, descriptors, commits, qaSparseDescribeEvents(events, log, start, end, bs))
	}
	descIndex, commitIndex := descriptors[0], commits[0]
	if run.tagWidth != run.profile.TagWidth || run.journalCsum != map[string]int{"csum": 3, "gdt": 0}[run.profile.Label] {
		t.Fatalf("%s: journal tag width/csum = %d/%d, want %d/%d", run.profile.Name, run.tagWidth, run.journalCsum, run.profile.TagWidth, map[string]int{"csum": 3, "gdt": 0}[run.profile.Label])
	}
	tags, err := qaSparseDecodeTags(events[descIndex].data, run.journalCsum, run.profile.Label == "csum")
	if err != nil {
		t.Fatalf("%s: target descriptor tags: %v", run.profile.Name, err)
	}
	if len(tags) == 0 {
		t.Fatal("target descriptor has no tags")
	}
	seen := map[uint64]bool{}
	for _, tag := range tags {
		if seen[tag] {
			t.Fatalf("target descriptor tag %d repeated", tag)
		}
		seen[tag] = true
	}
	if !seen[0] {
		t.Fatalf("target transaction does not log the primary superblock block 0; tags=%v", tags)
	}
	run.copyBlock = map[uint64]uint64{}
	for index, tag := range tags {
		eventIndex := descIndex + 1 + index
		if eventIndex >= end || events[eventIndex].flush || !log.inLog(blockAt(eventIndex)) {
			t.Fatalf("%s: copy %d for tagged block %d is not a log write; events: %s", run.profile.Name, index, tag, qaSparseDescribeEvents(events, log, start, end, bs))
		}
		if !bytes.Equal(events[eventIndex].data, block(after, tag)) {
			t.Fatalf("%s: log copy of tagged block %d does not equal its new home content", run.profile.Name, tag)
		}
		run.copyBlock[tag] = blockAt(eventIndex)
	}
	if commitIndex <= descIndex || commitIndex >= end || !log.inLog(blockAt(commitIndex)) {
		t.Fatalf("%s: target commit index %d outside the descriptor window", run.profile.Name, commitIndex)
	}
	commitData := events[commitIndex].data
	if be32(commitData, 0) != jbd2Magic || be32(commitData, 4) != jbd2Commit || be32(commitData, 8) != run.targetSeq {
		t.Fatalf("%s: target commit block header is invalid", run.profile.Name)
	}
	firstFlush := -1
	for _, index := range flushes {
		if index < commitIndex {
			firstFlush = index
		}
	}
	secondFlush := -1
	for _, index := range flushes {
		if index > commitIndex {
			secondFlush = index
			break
		}
	}
	if firstFlush < 0 || secondFlush < 0 {
		t.Fatalf("%s: target flushes %v do not bracket commit %d; events: %s", run.profile.Name, flushes, commitIndex, qaSparseDescribeEvents(events, log, start, end, bs))
	}
	if commitIndex != firstFlush+1 || secondFlush != commitIndex+1 {
		t.Fatalf("%s: expected F1=%d commit=%d F2=%d adjacent, got %d/%d/%d", run.profile.Name, firstFlush, commitIndex, secondFlush, firstFlush, commitIndex, secondFlush)
	}
	firstHome := secondFlush + 1
	if firstHome >= end {
		t.Fatalf("%s: no home writes after second fence %d", run.profile.Name, secondFlush)
	}
	counts := map[uint64]int{}
	for index := firstHome; index < end; index++ {
		event := events[index]
		if event.flush {
			t.Fatalf("%s: unexpected flush at event %d inside home-write phase", run.profile.Name, index)
		}
		home := blockAt(index)
		if log.inLog(home) {
			t.Fatalf("%s: log write block %d after second fence", run.profile.Name, home)
		}
		if !seen[home] {
			t.Fatalf("%s: home write block %d after second fence is not tagged; tags=%v", run.profile.Name, home, tags)
		}
		if !bytes.Equal(event.data, block(after, home)) {
			t.Fatalf("%s: home write block %d does not carry its final new content", run.profile.Name, home)
		}
		counts[home]++
	}
	meta := append([]uint64(nil), tags...)
	sort.Slice(meta, func(a, b int) bool { return meta[a] < meta[b] })
	for _, tag := range meta {
		if counts[tag] != 1 {
			t.Fatalf("%s: tagged block %d has %d home writes in the target Sync window, want 1; events=%s", run.profile.Name, tag, counts[tag], qaSparseDescribeEvents(events, log, start, end, bs))
		}
	}
	run.metaBlocks = meta
	run.preHomeBlocks = map[uint64][]byte{}
	run.newHomeBlocks = map[uint64][]byte{}
	for _, tag := range meta {
		run.preHomeBlocks[tag] = qaSparseCopy(block(baseline, tag))
		run.newHomeBlocks[tag] = qaSparseCopy(block(after, tag))
	}
	run.firstFlush, run.commitIndex, run.secondFlush, run.firstHome = firstFlush, commitIndex, secondFlush, firstHome
	run.cutOld = firstFlush + 1
	run.cutNew = secondFlush + 1
	if run.cutOld != commitIndex || run.cutNew != firstHome {
		t.Fatalf("%s: cut bookkeeping old=%d (commit %d) new=%d (first home %d)", run.profile.Name, run.cutOld, commitIndex, run.cutNew, firstHome)
	}
	run.descriptorBlock, run.descriptorData = blockAt(descIndex), qaSparseCopy(events[descIndex].data)
	run.commitBlock, run.commitData = blockAt(commitIndex), qaSparseCopy(commitData)
	// Ordered data (payload block) must be written before the log body and
	// must not be one of the journal-tagged metadata blocks.
	dataBlocks := 0
	for index := start; index < descIndex; index++ {
		event := events[index]
		if event.flush || log.inLog(blockAt(index)) {
			continue
		}
		if bytes.HasPrefix(event.data, []byte(qaSparseCrashData)) {
			dataBlocks++
		}
	}
	if dataBlocks == 0 {
		t.Fatalf("%s: no ordered-data payload write before the target descriptor; events=%s", run.profile.Name, qaSparseDescribeEvents(events, log, start, end, bs))
	}
	t.Logf("%s: target seq=%d tagWidth=%d journalCsum=%d tags=%v F1=%d commit=%d F2=%d firstHome=%d T0=%d T1=%d",
		run.profile.Name, run.targetSeq, run.tagWidth, run.journalCsum, meta, firstFlush, commitIndex, secondFlush, firstHome, start, end)
}

func qaSparseRunTarget(t *testing.T, name string) *qaSparseTargetRun {
	t.Helper()
	profile := qaSparseProfileFor(t, name)
	original := fixture(t, name).data
	run := &qaSparseTargetRun{
		profile:     profile,
		oldManifest: qaSparseManifest("old"),
		newManifest: qaSparseManifest("new"),
	}
	device := newCrashDevice(qaSparseCopy(original))
	run.device = device
	fs := ok(mountScratch(device, testClock()))
	run.fs = fs
	if err := fs.Sync(); err != nil {
		t.Fatalf("%s: baseline Sync: %v", name, err)
	}
	if got := volumeManifest(t, fs); got != run.oldManifest {
		t.Fatalf("%s: baseline manifest differs from the predeclared old tree:\ngot:\n%swant:\n%s", name, got, run.oldManifest)
	}
	image := qaSparseLoad(t, device.current)
	if image.BackupGroups != [2]uint32{1, 7} {
		t.Fatalf("%s: crash fixture slots = %v, want {1,7}", name, image.BackupGroups)
	}
	run.baselineImage = qaSparseCopy(device.current)
	run.preFreeBlocks, run.preFreeInodes = qaSparsePrimaryFreeCounts(t, run.baselineImage)
	run.targetSeq = fs.log.seq
	run.tagWidth = fs.log.tagBytes()
	run.journalCsum = fs.log.csum
	run.journalSuperBlock = fs.log.superBlock
	journalRaw, err := image.blockBytes(device.current, fs.log.superBlock)
	if err != nil {
		t.Fatal(err)
	}
	if be32(journalRaw, 0) != jbd2Magic || be32(journalRaw, 4) != jbd2SuperblockV2 {
		t.Fatalf("%s: journal superblock at block %d has bad header", name, fs.log.superBlock)
	}
	run.journalStart = be32(journalRaw, 0x1C)
	if run.journalStart == 0 {
		t.Fatalf("%s: journal is empty before the target transaction", name)
	}
	run.t0 = len(device.events)
	dir, err := fs.Mkdir(root(t, fs), []byte(qaSparseCrashDir), 0o755, 0, 0)
	if err != nil {
		t.Fatalf("%s: Mkdir crash dir: %v", name, err)
	}
	file, err := fs.Create(dir, []byte(qaSparsePayloadName), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("%s: Create crash payload: %v", name, err)
	}
	if n, err := fs.WriteFile(file, 0, []byte(qaSparseCrashData)); err != nil || n != len(qaSparseCrashData) {
		t.Fatalf("%s: WriteFile crash payload = %d, %v", name, n, err)
	}
	if len(device.events) != run.t0 {
		t.Fatalf("%s: target staging wrote %d device events before Sync, want 0", name, len(device.events)-run.t0)
	}
	if fs.log.seq != run.targetSeq {
		t.Fatalf("%s: log sequence changed during staging: %d -> %d", name, run.targetSeq, fs.log.seq)
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("%s: target Sync: %v", name, err)
	}
	run.t1 = len(device.events)
	run.tAfterSync = run.t1
	run.reclaimStart = fs.log.head
	if got := volumeManifest(t, fs); got != run.newManifest {
		t.Fatalf("%s: manifest after target Sync is not the predeclared new tree:\ngot:\n%swant:\n%s", name, got, run.newManifest)
	}
	afterImage := qaSparseCopy(device.current)
	run.postFreeBlocks, run.postFreeInodes = qaSparsePrimaryFreeCounts(t, afterImage)
	qaSparseAnalyzeTarget(t, run, run.baselineImage, afterImage)
	run.oldCutImage = device.landed(run.cutOld)
	run.committedCutImage = device.landed(run.cutNew)
	for _, cut := range []struct {
		label string
		image []byte
		home  bool
	}{{"old", run.oldCutImage, false}, {"committed", run.committedCutImage, false}} {
		for _, tag := range run.metaBlocks {
			raw, err := image.blockBytes(cut.image, tag)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(raw, run.preHomeBlocks[tag]) {
				t.Fatalf("%s %s cut already applied tagged home block %d before its declared boundary", name, cut.label, tag)
			}
		}
	}
	// Journal body must still hold the target descriptor/copies, and old
	// lacks a target commit while committed has one.
	for _, cut := range []struct {
		label string
		image []byte
		want  int
	}{{"old", run.oldCutImage, 0}, {"committed", run.committedCutImage, 1}} {
		commits := 0
		for pos := fs.log.first; pos < fs.log.last; pos++ {
			blk := fs.log.physical(pos)
			if blk == 0 || blk >= uint64(len(cut.image))/qaSparseBlockSize {
				continue
			}
			raw := cut.image[blk*qaSparseBlockSize : (blk+1)*qaSparseBlockSize]
			if be32(raw, 0) == jbd2Magic && be32(raw, 4) == jbd2Commit && be32(raw, 8) == run.targetSeq {
				commits++
			}
		}
		if commits != cut.want {
			t.Fatalf("%s %s cut has %d target commit blocks, want %d", name, cut.label, commits, cut.want)
		}
	}
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s: unmount: %v", name, err)
	}
	run.tEnd = len(device.events)
	qaSparseStateClean(t, device.current)
	qaSparseCheckSums(t, device.current)
	qaSparseBackupsUnchanged(t, original, device.current)
	// Distinct clean remount of the recovered/unmounted image.
	roDevice := &scratchDevice{data: qaSparseCopy(device.current)}
	roFS, err := Mount(roDevice, Options{})
	if err != nil {
		t.Fatalf("%s: clean read-only remount: %v", name, err)
	}
	if got := volumeManifest(t, roFS); got != run.newManifest {
		t.Fatalf("%s: clean remount manifest differs from the predeclared new tree", name)
	}
	if roDevice.writes != 0 {
		t.Fatalf("%s: clean read-only remount wrote %d times", name, roDevice.writes)
	}
	if err := roFS.Unmount(); err != nil {
		t.Fatal(err)
	}
	if err := verifyVolume(device); err != nil {
		t.Fatalf("%s: clean unmount accounting: %v", name, err)
	}
	qaSparseCheckRecovery(t, run, run.oldCutImage, false, "old cut F1+1")
	qaSparseCheckRecovery(t, run, run.committedCutImage, true, "committed cut F2+1")
	return run
}

func qaSparseCheckRecovery(t *testing.T, run *qaSparseTargetRun, image []byte, committed bool, label string) {
	t.Helper()
	device, fs := recoverAt(t, qaSparseCopy(image))
	manifest := volumeManifest(t, fs)
	want := run.oldManifest
	if committed {
		want = run.newManifest
	}
	if manifest != want {
		t.Fatalf("%s %s: recovered manifest differs (committed=%v):\ngot:\n%swant:\n%s", run.profile.Name, label, committed, manifest, want)
	}
	if committed {
		file := resolve(t, fs, "/"+qaSparseCrashDir+"/"+qaSparsePayloadName)
		if got := readAll(t, fs, file); !bytes.Equal(got, []byte(qaSparseCrashData)) {
			t.Fatalf("%s %s: payload = %q, want %q", run.profile.Name, label, got, qaSparseCrashData)
		}
	} else {
		if _, _, err := fs.Lookup(root(t, fs), []byte(qaSparseCrashDir)); KindOf(err) != KindNotFound {
			t.Fatalf("%s %s: old outcome lookup = %v, want KindNotFound", run.profile.Name, label, err)
		}
	}
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s %s: unmount recovered image: %v", run.profile.Name, label, err)
	}
	if err := verifyVolume(device); err != nil {
		t.Fatalf("%s %s: recovered volume accounting: %v", run.profile.Name, label, err)
	}
	qaSparseStateClean(t, device.data)
	qaSparseBackupsUnchanged(t, fixture(t, run.profile.Name).data, device.data)
}

func qaSparseCutExpectsNew(t *testing.T, run *qaSparseTargetRun, image []byte, point int) bool {
	t.Helper()
	switch {
	case point <= run.commitIndex:
		return false
	case point <= run.secondFlush:
		off := int(run.commitBlock * qaSparseBlockSize)
		landed := off+12 <= len(image) &&
			be32(image[off:], 0) == jbd2Magic &&
			be32(image[off:], 4) == jbd2Commit &&
			be32(image[off:], 8) == run.targetSeq
		t.Logf("%s: cut at %d is in commit..F2; landed target commit=%v", run.profile.Name, point, landed)
		return landed
	default:
		return true
	}
}

func TestQASparseSuper2CrashCuts(t *testing.T) {
	for _, profile := range qaSparseProfiles {
		profile := profile
		t.Run(profile.Name, func(t *testing.T) {
			run := qaSparseRunTarget(t, profile.Name)
			if run.firstHome != run.secondFlush+1 || run.firstHome > run.t1 || run.t0 >= run.t1 {
				t.Fatalf("%s: invalid target boundary F1=%d commit=%d F2=%d firstHome=%d T0=%d T1=%d", profile.Name, run.firstFlush, run.commitIndex, run.secondFlush, run.firstHome, run.t0, run.t1)
			}
			events := len(run.device.events)
			landed := map[int]bool{}
			for _, point := range []int{
				0, run.t0 - 1, run.t0, run.t0 + 1,
				run.firstFlush, run.firstFlush + 1, run.commitIndex, run.secondFlush, run.secondFlush + 1,
				run.firstHome, run.firstHome + 1, run.firstHome + 2, run.firstHome + 3,
				run.t1 - 1, run.t1, run.t1 + 1, run.tEnd - 1, run.tEnd,
			} {
				if point >= 0 && point <= events {
					landed[point] = true
				}
			}
			var points []int
			for point := range landed {
				points = append(points, point)
			}
			sort.Ints(points)
			for _, point := range points {
				image := run.device.landed(point)
				wantNew := qaSparseCutExpectsNew(t, run, image, point)
				qaSparseCheckRecovery(t, run, image, wantNew, fmt.Sprintf("landed prefix(%d)", point))
			}
			torn := map[int]bool{}
			for _, point := range []int{
				run.commitIndex, run.commitIndex + 1, run.secondFlush, run.secondFlush + 1,
				run.firstHome + 1, (run.firstHome + run.t1) / 2, run.t1,
			} {
				if point >= 0 && point <= events {
					torn[point] = true
				}
			}
			var tornPoints []int
			for point := range torn {
				tornPoints = append(tornPoints, point)
			}
			sort.Ints(tornPoints)
			for _, point := range tornPoints {
				seed := int64(point)*7919 + 0x5a2c
				image := run.device.imageAt(point, rand.New(rand.NewSource(seed)))
				wantNew := qaSparseCutExpectsNew(t, run, image, point)
				qaSparseCheckRecovery(t, run, image, wantNew, fmt.Sprintf("torn imageAt(%d) seed=%d", point, seed))
			}
			t.Logf("%s: %d landed prefix cuts and %d torn cuts recovered; F1=%d commit=%d F2=%d firstHome=%d T0=%d T1=%d end=%d",
				profile.Name, len(points), len(tornPoints), run.firstFlush, run.commitIndex, run.secondFlush, run.firstHome, run.t0, run.t1, run.tEnd)
		})
	}
}

func TestQASparseSuper2LostCommitNegativeControl(t *testing.T) {
	for _, profile := range qaSparseProfiles {
		profile := profile
		t.Run(profile.Name, func(t *testing.T) {
			run := qaSparseRunTarget(t, profile.Name)
			// Positive precondition: the unmodified committed cut yields new state.
			good, goodFS := recoverAt(t, qaSparseCopy(run.committedCutImage))
			if got := volumeManifest(t, goodFS); got != run.newManifest {
				t.Fatal("positive precondition: committed cut did not recover the new tree")
			}
			if err := goodFS.Unmount(); err != nil {
				t.Fatal(err)
			}
			if err := verifyVolume(good); err != nil {
				t.Fatal(err)
			}
			bad := qaSparseCopy(run.committedCutImage)
			off := int(run.commitBlock * qaSparseBlockSize)
			if off+12 > len(bad) || be32(bad[off:], 0) != jbd2Magic || be32(bad[off:], 4) != jbd2Commit || be32(bad[off:], 8) != run.targetSeq {
				t.Fatalf("commit block %d does not hold the target commit header", run.commitBlock)
			}
			for index := 0; index < 12; index++ {
				bad[off+index] = 0
			}
			device, fs := recoverAt(t, bad)
			if got := volumeManifest(t, fs); got != run.oldManifest {
				t.Fatalf("lost-commit negative control recovered a tree other than the old baseline:\n%s", got)
			}
			if _, _, err := fs.Lookup(root(t, fs), []byte(qaSparseCrashDir)); KindOf(err) != KindNotFound {
				t.Fatalf("lost-commit negative control lookup = %v, want KindNotFound", err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
			t.Logf("%s: EXPECTED old outcome after zeroing target commit header at block %d", profile.Name, run.commitBlock)
		})
	}
}

func TestQASparseSuper2InterruptedReplay(t *testing.T) {
	for _, profile := range qaSparseProfiles {
		profile := profile
		t.Run(profile.Name, func(t *testing.T) {
			run := qaSparseRunTarget(t, profile.Name)
			replay := newCrashDevice(qaSparseCopy(run.committedCutImage))
			_, err := mountScratch(replay, testClock())
			if err != nil {
				t.Fatalf("%s: mount committed cut for replay: %v", profile.Name, err)
			}
			superOff := run.journalSuperBlock * qaSparseBlockSize
			firstTarget, retirement := -1, -1
			var order []uint64
			for index, event := range replay.events {
				if event.flush {
					continue
				}
				if event.offset == superOff {
					if retirement < 0 && firstTarget >= 0 && be32(event.data, 0x1C) == 0 {
						retirement = index
					}
					continue
				}
				if retirement >= 0 {
					continue
				}
				blk := event.offset / qaSparseBlockSize
				want, ok := run.newHomeBlocks[blk]
				if !ok || !bytes.Equal(event.data, want) {
					continue
				}
				if firstTarget < 0 {
					firstTarget = index
				}
				order = append(order, blk)
			}
			if firstTarget < 0 || retirement < 0 || retirement <= firstTarget {
				t.Fatalf("%s: replay boundaries missing firstTarget=%d retirement=%d events=%s", profile.Name, firstTarget, retirement, qaSparseDescribeEvents(replay.events, replay.log, 0, len(replay.events), qaSparseBlockSize))
			}
			sorted := append([]uint64(nil), order...)
			sort.Slice(sorted, func(a, b int) bool { return sorted[a] < sorted[b] })
			if !qaUninitEqualBlocks(sorted, run.metaBlocks) {
				t.Fatalf("%s: replay home blocks %v, want tagged set %v", profile.Name, sorted, run.metaBlocks)
			}
			cut := firstTarget + 1
			if cut >= retirement {
				t.Fatalf("%s: no cut between first target home write %d and retirement %d", profile.Name, firstTarget, retirement)
			}
			interrupted := replay.landed(cut)
			journalRaw, err := qaSparseLoad(t, interrupted).blockBytes(interrupted, run.journalSuperBlock)
			if err != nil {
				t.Fatal(err)
			}
			if got := be32(journalRaw, 0x1C); got != run.journalStart {
				t.Fatalf("%s: interrupted replay s_start=%d, want still active %d", profile.Name, got, run.journalStart)
			}
			commitRaw, err := qaSparseLoad(t, interrupted).blockBytes(interrupted, run.commitBlock)
			if err != nil {
				t.Fatal(err)
			}
			if be32(commitRaw, 0) != jbd2Magic || be32(commitRaw, 4) != jbd2Commit || be32(commitRaw, 8) != run.targetSeq {
				t.Fatalf("%s: interrupted replay lost the target commit block", profile.Name)
			}
			newCount, oldCount := 0, 0
			for _, blk := range run.metaBlocks {
				raw, err := qaSparseLoad(t, interrupted).blockBytes(interrupted, blk)
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case bytes.Equal(raw, run.newHomeBlocks[blk]):
					newCount++
				case bytes.Equal(raw, run.preHomeBlocks[blk]):
					oldCount++
				default:
					t.Fatalf("%s: interrupted replay home block %d is neither old nor new", profile.Name, blk)
				}
			}
			if newCount == 0 || oldCount == 0 {
				t.Fatalf("%s: interrupted replay cut %d has new=%d old=%d; want both", profile.Name, cut, newCount, oldCount)
			}
			// Recover the interrupted copy with actual GoOS replay.
			device, fs := recoverAt(t, qaSparseCopy(interrupted))
			if got := volumeManifest(t, fs); got != run.newManifest {
				t.Fatalf("%s: interrupted replay recovery manifest differs:\n%s", profile.Name, got)
			}
			recovery := fs.Recovery()
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
			qaSparseBackupsUnchanged(t, fixture(t, profile.Name).data, device.data)
			roDevice := &scratchDevice{data: qaSparseCopy(device.data)}
			roFS, err := Mount(roDevice, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if got := volumeManifest(t, roFS); got != run.newManifest {
				t.Fatal("clean remount after interrupted replay differs from committed tree")
			}
			if roDevice.writes != 0 {
				t.Fatalf("clean remount after interrupted replay wrote %d times", roDevice.writes)
			}
			if err := roFS.Unmount(); err != nil {
				t.Fatal(err)
			}
			// Repeated recovery of the fully recovered image is idempotent.
			again, second := recoverAt(t, qaSparseCopy(device.data))
			if got := volumeManifest(t, second); got != run.newManifest {
				t.Fatal("repeated recovery changed the recovered tree")
			}
			if err := second.Unmount(); err != nil {
				t.Fatal(err)
			}
			if err := verifyVolume(again); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: replay first target home write at event %d, retirement at %d, cut=%d new=%d old=%d; recovery=%+v; clean remount and repeated recovery verified",
				profile.Name, firstTarget, retirement, cut, newCount, oldCount, recovery)
		})
	}
}

func TestQASparseSuper2TornPrimaryRecovery(t *testing.T) {
	run := qaSparseRunTarget(t, "sparse-super2")
	torn := qaSparseCopy(run.committedCutImage)
	// Flip a checksum-covered byte of the primary superblock (volume name):
	// strict probe sees a checksum mismatch, the recovery bootstrap uses the
	// primary only to find the journal, and the committed log copy restores
	// block 0 with valid slots and a valid checksum.
	torn[superblockOffset+0x78] ^= 0x5A
	stored := qaSparseU32(torn[superblockOffset:superblockOffset+superblockSize], 0x3FC)
	computed := qaSparseCRC32C(^uint32(0), torn[superblockOffset:superblockOffset+0x3FC])
	if stored == computed {
		t.Fatal("torn primary precondition: checksum still matches")
	}
	device, fs := recoverAt(t, torn)
	if got := volumeManifest(t, fs); got != run.newManifest {
		t.Fatalf("torn primary did not recover the predeclared new tree:\n%s", got)
	}
	// Ordinary writes must succeed after the recovery validation.
	extra, err := fs.Create(root(t, fs), []byte("qa-after-recovery"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("create after torn-primary recovery: %v", err)
	}
	if _, err := fs.WriteFile(extra, 0, []byte("recovered\n")); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	image := qaSparseLoad(t, device.data)
	if image.BackupGroups != [2]uint32{1, 7} {
		t.Fatalf("recovery restored slots %v, want {1,7}", image.BackupGroups)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	if err := verifyVolume(device); err != nil {
		t.Fatal(err)
	}
	qaSparseStateClean(t, device.data)
	qaSparseBackupsUnchanged(t, fixture(t, "sparse-super2").data, device.data)
	roDevice := &scratchDevice{data: qaSparseCopy(device.data)}
	roFS, err := Mount(roDevice, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := roFS.Lookup(root(t, roFS), []byte("qa-after-recovery")); err != nil {
		t.Fatalf("post-recovery ordinary write missing: %v", err)
	}
	if err := roFS.Unmount(); err != nil {
		t.Fatal(err)
	}
	if roDevice.writes != 0 {
		t.Fatalf("post-recovery clean remount wrote %d times", roDevice.writes)
	}
}

func qaSparseExpectWritableError(t testing.TB, data []byte, wantKind Kind, reason string) (writes int, after []byte) {
	t.Helper()
	device := &scratchDevice{data: qaSparseCopy(data)}
	fs, err := Mount(device, Options{Writable: true, Clock: testClock()})
	if fs != nil {
		_ = fs.Unmount()
		t.Fatalf("writable mount unexpectedly succeeded")
	}
	if KindOf(err) != wantKind {
		t.Fatalf("writable mount error = %v, want kind %v", err, wantKind)
	}
	if reason != "" && !bytes.Contains([]byte(err.Error()), []byte(reason)) {
		t.Fatalf("writable mount error %q does not name %q", err, reason)
	}
	if device.writes != 0 {
		t.Fatalf("refused writable mount wrote %d times", device.writes)
	}
	if !bytes.Equal(device.data, data) {
		t.Fatal("refused writable mount changed image bytes")
	}
	return device.writes, device.data
}

func TestQASparseSuper2RecoveryRefusals(t *testing.T) {
	t.Run("missing-journal-copy", func(t *testing.T) {
		data := qaSparseCopy(fixture(t, "sparse-super2").data)
		data[superblockOffset+0x78] ^= 0x5A
		qaSparseExpectWritableError(t, data, KindCorrupt, "superblock checksum mismatch, and the journal holds no copy to replay")
	})
	t.Run("invalid-journal-copy", func(t *testing.T) {
		run := qaSparseRunTarget(t, "sparse-super2")
		data := qaSparseCopy(run.committedCutImage)
		data[superblockOffset+0x78] ^= 0x5A
		start := run.journalSuperBlock * qaSparseBlockSize
		for index := uint64(0); index < 4; index++ {
			data[start+index] = 0
		}
		qaSparseExpectWritableError(t, data, KindCorrupt, "bad journal magic")
	})
	t.Run("unusable-bootstrap-geometry", func(t *testing.T) {
		data := qaSparseCopy(fixture(t, "sparse-super2").data)
		sb := data[superblockOffset : superblockOffset+superblockSize]
		qaSparsePutU32(sb, 0x20, 0) // blocks per group zero
		qaSparsePutU32(sb, 0x3FC, qaSparseCRC32C(^uint32(0), sb[:0x3FC]))
		qaSparseExpectWritableError(t, data, KindCorrupt, "blocks per group outside one bitmap block")
	})
}

func TestQASparseSuper2ReplayRestoresValidSlots(t *testing.T) {
	for _, profile := range qaSparseProfiles {
		profile := profile
		t.Run(profile.Name, func(t *testing.T) {
			run := qaSparseRunTarget(t, profile.Name)
			image := qaSparseCopy(run.committedCutImage)
			// The home primary still holds the old clean superblock at the
			// committed cut. Make its slots structurally invalid; replay of
			// the committed transaction replaces block 0 with valid slots.
			qaSparseSetSlots(t, image, [2]uint32{1, 1})
			device := &scratchDevice{data: image}
			fs, err := mountScratch(device, testClock())
			if err != nil {
				t.Fatalf("%s: mount committed cut with invalid home slots: %v", profile.Name, err)
			}
			if got := volumeManifest(t, fs); got != run.newManifest {
				t.Fatalf("%s: replayed tree differs from predeclared new tree", profile.Name)
			}
			restored := qaSparseLoad(t, device.data)
			if restored.BackupGroups != [2]uint32{1, 7} {
				t.Fatalf("%s: replay resolved slots to %v, want {1,7}", profile.Name, restored.BackupGroups)
			}
			if _, err := fs.Create(root(t, fs), []byte("qa-after-replay"), ModeRegular|0o644, 0, 0); err != nil {
				t.Fatalf("%s: ordinary create after replay validation: %v", profile.Name, err)
			}
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := fs.Unmount(); err != nil {
				t.Fatal(err)
			}
			if err := verifyVolume(device); err != nil {
				t.Fatal(err)
			}
			qaSparseStateClean(t, device.data)
			qaSparseBackupsUnchanged(t, fixture(t, profile.Name).data, device.data)
		})
	}
}

func TestQASparseSuper2PostReplayValidationRefusal(t *testing.T) {
	run := qaSparseRunTarget(t, "sparse-super2-gdt")
	data := qaSparseCopy(run.committedCutImage)
	copyBlock, ok := run.copyBlock[0]
	if !ok {
		t.Fatal("target transaction has no log copy of block 0")
	}
	// GDT_CSUM-only has no journal checksum: change the logged superblock
	// copy to duplicate nonzero slots. Replay writes it to home block 0 and
	// the mandatory post-replay validation must refuse.
	raw := data[copyBlock*qaSparseBlockSize : (copyBlock+1)*qaSparseBlockSize]
	qaSparsePutU32(raw, superblockOffset+0x24C, 1)
	qaSparsePutU32(raw, superblockOffset+0x250, 1)
	replay := newCrashDevice(data)
	fs, err := mountScratch(replay, testClock())
	if fs != nil {
		_ = fs.Unmount()
		t.Fatalf("mount with duplicated slots in the committed log copy succeeded")
	}
	if KindOf(err) != KindCorrupt || !bytes.Contains([]byte(err.Error()), []byte("sparse_super2 backup groups are duplicated")) {
		t.Fatalf("post-replay validation error = %v, want corrupt duplicate reason", err)
	}
	allowed := map[uint64]bool{run.journalSuperBlock: true}
	for _, block := range run.metaBlocks {
		allowed[block] = true
	}
	wroteZero := false
	for _, event := range replay.events {
		if event.flush {
			continue
		}
		blk := event.offset / qaSparseBlockSize
		if !allowed[blk] {
			t.Fatalf("post-replay refusal wrote unexpected block %d (allowed replay home blocks %v and journal superblock %d)", blk, run.metaBlocks, run.journalSuperBlock)
		}
		if blk == 0 {
			wroteZero = true
		}
	}
	if !wroteZero {
		t.Fatal("post-replay refusal did not record replay of the logged superblock block 0")
	}
	for index := 0; index < len(data); index += int(qaSparseBlockSize) {
		blk := uint64(index) / qaSparseBlockSize
		if allowed[blk] {
			continue
		}
		end := index + int(qaSparseBlockSize)
		if !bytes.Equal(data[index:end], replay.current[index:end]) {
			t.Fatalf("post-replay refusal changed bytes outside replay blocks at block %d", blk)
		}
	}
	t.Logf("EXPECTED refusal after bounded replay writes: blocks=%v allowed %v; error=%v", run.metaBlocks, allowed, err)
}

func TestQASparseSuper2GDTDetectAndUndetectable(t *testing.T) {
	t.Run("detectable-structural-damage", func(t *testing.T) {
		data := qaSparseCopy(fixture(t, "sparse-super2-gdt").data)
		qaSparseSetSlots(t, data, [2]uint32{1, 1})
		qaSparseExpectCleanRefusal(t, data, "sparse_super2 backup groups are duplicated")
	})
	t.Run("undetectable-valid-slot-change", func(t *testing.T) {
		original := fixture(t, "sparse-super2-gdt").data
		data := qaSparseCopy(original)
		// GDT_CSUM-only has no primary superblock checksum. {0,0} is
		// structurally valid, so GoOS cannot tell that the slots changed from
		// {1,7}; the old backup blocks remain marked allocated in the
		// initialized bitmaps, so it is a safe leak rather than an overlap.
		qaSparseSetSlots(t, data, [2]uint32{0, 0})
		device := &scratchDevice{data: data}
		fs, err := mountScratch(device, testClock())
		if err != nil {
			t.Fatalf("structurally valid GDT_CSUM slot change unexpectedly refused: %v", err)
		}
		if got := volumeManifest(t, fs); got != qaSparseManifest("old") {
			t.Fatal("undetectable slot change mount tree differs from baseline")
		}
		// The old backup bitmaps still mark their copies allocated, and the
		// raw backup superblocks still exist on disk.
		image := qaSparseLoad(t, original)
		start, end, ok := qaSparseSpan(image, 1)
		if !ok {
			t.Fatal("original group 1 span does not fit")
		}
		bitmap := qaSparseBitmap(t, device.data, image, 1)
		for bit := uint64(0); bit < end-start; bit++ {
			if !qaSparseBit(bitmap, bit) {
				t.Fatalf("old reserved bit %d was freed by the undetectable slot change", bit)
			}
		}
		block, run, err := qaSparseAlloc(t, fs, start, 1)
		if err != nil || block < end || run != 1 {
			t.Fatalf("allocation after undetectable slot change = (%d,%d,%v), want first free after old span [%d,%d)", block, run, err, start, end)
		}
		qaSparseFree(t, fs, block, run)
		if _, err := fs.Create(root(t, fs), []byte("qa-undetectable"), ModeRegular|0o644, 0, 0); err != nil {
			t.Fatalf("ordinary create after undetectable change: %v", err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
		// verifyVolume would correctly report the two old reserved blocks per
		// former backup group as allocated-but-unowned: that accounting
		// mismatch is exactly how an external oracle detects this change.
		qaSparseStateClean(t, device.data)
		t.Log("undetectable on GDT_CSUM-only: changing structurally valid slots is not observable without an external checksum/reference")
	})
}

// --- Fixed mutation-checker export inventory -------------------------------

func qaSparseMetaBackupBGS(t testing.TB, run *qaSparseTargetRun) string {
	t.Helper()
	image := qaSparseLoad(t, fixture(t, run.profile.Name).data)
	return qaSparseBackupSlotsString(image)
}

func qaSparseWriteDirtyExport(t *testing.T, out, name, kind string, run *qaSparseTargetRun, image []byte, cutIndex int, manifest string) {
	t.Helper()
	lines := []string{
		"case=" + name,
		"kind=" + kind,
		"profile=" + run.profile.Label,
		fmt.Sprintf("descriptor_size=%d", run.profile.DescSize),
		"backup_bgs=" + qaSparseMetaBackupBGS(t, run),
		fmt.Sprintf("sb_post_free_blocks=%d", run.postFreeBlocks),
		fmt.Sprintf("sb_post_free_inodes=%d", run.postFreeInodes),
		fmt.Sprintf("target_seq=%d", run.targetSeq),
		"target_blocks=" + qaSparseBlocksList(run.metaBlocks),
		fmt.Sprintf("descriptor_physical=%d", run.descriptorBlock),
		"descriptor_sha256=" + qaSparseSHA(run.descriptorData),
		fmt.Sprintf("commit_physical=%d", run.commitBlock),
		"commit_sha256=" + qaSparseSHA(run.commitData),
		fmt.Sprintf("journal_super_block=%d", run.journalSuperBlock),
		fmt.Sprintf("journal_start=%d", run.journalStart),
		fmt.Sprintf("window_start=%d", run.t0),
		fmt.Sprintf("window_end=%d", run.t1),
		fmt.Sprintf("first_flush_index=%d", run.firstFlush),
		fmt.Sprintf("commit_index=%d", run.commitIndex),
		fmt.Sprintf("second_flush_index=%d", run.secondFlush),
		fmt.Sprintf("first_home_index=%d", run.firstHome),
		fmt.Sprintf("cut_index=%d", cutIndex),
		fmt.Sprintf("sb_pre_free_blocks=%d", run.preFreeBlocks),
		fmt.Sprintf("sb_pre_free_inodes=%d", run.preFreeInodes),
		"payload_path=/" + qaSparseCrashDir + "/" + qaSparsePayloadName,
		fmt.Sprintf("payload_size=%d", len(qaSparseCrashData)),
		"payload_sha256=" + qaSparsePayloadSHA(qaSparseCrashData),
	}
	if err := os.WriteFile(filepath.Join(out, name+".img"), image, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, name+".manifest.tsv"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, name+".meta"), []byte(joinStrings(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func qaSparseWriteCleanExport(t *testing.T, out string, profile qaSparseProfile) {
	t.Helper()
	name := "clean-sparse-" + profile.Label
	data := fixture(t, profile.Name).data
	device := &scratchDevice{data: qaSparseCopy(data)}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("%s: clean export mount: %v", name, err)
	}
	dir, err := fs.Mkdir(root(t, fs), []byte(qaSparseCleanDir), 0o755, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	file, err := fs.Create(dir, []byte(qaSparsePayloadName), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := fs.WriteFile(file, 0, []byte(qaSparseCleanData)); err != nil || n != len(qaSparseCleanData) {
		t.Fatalf("%s: clean export WriteFile = %d, %v", name, n, err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	manifest := qaSparseManifest("clean")
	if got := volumeManifest(t, fs); got != manifest {
		t.Fatalf("%s: writer manifest differs from the predeclared clean manifest:\ngot:\n%swant:\n%s", name, got, manifest)
	}
	journalSuperBlock := fs.log.superBlock
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	qaSparseStateClean(t, device.data)
	qaSparseCheckSums(t, device.data)
	qaSparseBackupsUnchanged(t, data, device.data)
	if err := verifyVolume(device); err != nil {
		t.Fatal(err)
	}
	image := qaSparseLoad(t, device.data)
	sbPostFreeBlocks, sbPostFreeInodes := qaSparsePrimaryFreeCounts(t, device.data)
	lines := []string{
		"case=" + name,
		"kind=clean",
		"profile=" + profile.Label,
		fmt.Sprintf("descriptor_size=%d", profile.DescSize),
		"backup_bgs=" + qaSparseBackupSlotsString(image),
		fmt.Sprintf("sb_post_free_blocks=%d", sbPostFreeBlocks),
		fmt.Sprintf("sb_post_free_inodes=%d", sbPostFreeInodes),
		fmt.Sprintf("journal_super_block=%d", journalSuperBlock),
		"payload_path=/" + qaSparseCleanDir + "/" + qaSparsePayloadName,
		fmt.Sprintf("payload_size=%d", len(qaSparseCleanData)),
		"payload_sha256=" + qaSparsePayloadSHA(qaSparseCleanData),
	}
	if err := os.WriteFile(filepath.Join(out, name+".img"), device.data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, name+".manifest.tsv"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, name+".meta"), []byte(joinStrings(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestQASparseSuper2ExportImages(t *testing.T) {
	out := os.Getenv("GOOS_EXT4_SPARSE_EXPORT")
	if out == "" {
		t.Skip("GOOS_EXT4_SPARSE_EXPORT not set")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, profile := range qaSparseProfiles {
		profile := profile
		t.Run("clean-"+profile.Label, func(t *testing.T) {
			qaSparseWriteCleanExport(t, out, profile)
		})
		t.Run("cuts-"+profile.Label, func(t *testing.T) {
			run := qaSparseRunTarget(t, profile.Name)
			oldName := "old-sparse-" + profile.Label
			newName := "committed-sparse-" + profile.Label
			qaSparseWriteDirtyExport(t, out, oldName, "incomplete", run, run.oldCutImage, run.cutOld, run.oldManifest)
			qaSparseWriteDirtyExport(t, out, newName, "committed", run, run.committedCutImage, run.cutNew, run.newManifest)
			t.Logf("%s: exported %s (cut=%d) and %s (cut=%d); seq=%d tagWidth=%d journalCsum=%d tags=%v",
				profile.Name, oldName, run.cutOld, newName, run.cutNew, run.targetSeq, run.tagWidth, run.journalCsum, run.metaBlocks)
		})
	}
}
