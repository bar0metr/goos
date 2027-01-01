package ext4

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type qaLdReplayEvidence struct {
	run            *qaLdCrashRun
	committedImage []byte
	interrupted    []byte
	cut            int
	firstTarget    int
	retirement     int
	newHomeCount   int
	oldHomeCount   int
	targetOrder    []uint64
	replayEvents   []crashEvent
	firstRecovery  Replay
	secondRecovery Replay
}

func qaLdAssertCommittedOutcome(t *testing.T, run *qaLdCrashRun, fs *FS, label string) {
	t.Helper()
	if got := volumeManifest(t, fs); got != run.newManifest {
		t.Fatalf("%s: manifest differs from the predeclared post-Sync tree", label)
	}
	dir, err := fs.Inode(run.dirNumber)
	if err != nil {
		t.Fatalf("%s: directory inode %d: %v", label, run.dirNumber, err)
	}
	names := qaLdReadNames(t, fs, dir)
	if len(names) != len(run.newNames) {
		t.Fatalf("%s: directory has %d names, want the predeclared %d", label, len(names), len(run.newNames))
	}
	for name, inode := range run.newNames {
		if names[name] != inode {
			t.Fatalf("%s: name %q inode %d, want %d", label, name, names[name], inode)
		}
	}
	for name := range names {
		if _, exists := run.newNames[name]; !exists {
			t.Fatalf("%s: unexpected name %q", label, name)
		}
	}
	version, depth, count, limit := qaLdRootInfo(t, fs, dir)
	if version != run.newVersion || depth != run.newDepth || count != run.newRootCount || limit != run.rootLimit {
		t.Fatalf("%s: root version/depth/count/limit=%d/%d/%d/%d, want %d/%d/%d/%d",
			label, version, depth, count, limit, run.newVersion, run.newDepth, run.newRootCount, run.rootLimit)
	}
	if got := qaLdWalkIndex(t, fs, dir); !reflect.DeepEqual(got, run.newNodes) {
		t.Fatalf("%s: index nodes/hashes/block references differ from the predeclared post-Sync cascade", label)
	}
	qaLdLookupAll(t, fs, dir, run.built.names, run.newNames)
	if number, _, err := fs.Lookup(dir, []byte(run.built.newName)); err != nil || number != run.newNames[run.built.newName] {
		t.Fatalf("%s: lookup new name = %d, %v; want %d", label, number, err, run.newNames[run.built.newName])
	}
}

// qaLdBuildInterruptedReplay starts from the genuinely committed raw cut
// after the second durability fence and before any checkpoint home write,
// lets GoOS replay it, and cuts power after its first target metadata home
// write and before journal retirement. The interrupted raw image is then
// recovered by GoOS again and checked against the writer's predeclared
// post-Sync tree, inode map, index nodes, checksums and volume accounting.
func qaLdBuildInterruptedReplay(t *testing.T, run *qaLdCrashRun) *qaLdReplayEvidence {
	t.Helper()
	commitCut := run.commitEvent + 1
	durableCut := run.secondFlush + 1
	if durableCut != run.firstHome || durableCut <= commitCut {
		t.Fatalf("%s: invalid durability boundaries commit landed=%d durable=%d firstHome=%d",
			run.built.key, commitCut, durableCut, run.firstHome)
	}
	committed := run.device.landed(durableCut)
	if len(committed) != len(run.device.base) {
		t.Fatalf("%s: committed cut image has wrong size", run.built.key)
	}
	// Before replay the committed cut still has the old home tree and an
	// active journal carrying the target commit block.
	jsOff := run.journalSuperBlock * run.device.blockSize
	js := committed[jsOff : jsOff+run.device.blockSize]
	if be32(js, 0) != jbd2Magic || be32(js, 4) != jbd2SuperblockV2 || be32(js, 0x1C) != run.initialJournalStart {
		t.Fatalf("%s: committed cut journal superblock is not the active pre-replay log", run.built.key)
	}
	commitRaw := committed[run.commitBlock*run.device.blockSize : (run.commitBlock+1)*run.device.blockSize]
	if be32(commitRaw, 0) != jbd2Magic || be32(commitRaw, 4) != jbd2Commit || be32(commitRaw, 8) != run.targetSeq {
		t.Fatalf("%s: committed cut lost the target commit block %d", run.built.key, run.commitBlock)
	}
	for _, block := range run.metadataBlocks {
		got := committed[block*run.device.blockSize : (block+1)*run.device.blockSize]
		if !bytes.Equal(got, run.preHomeBlocks[block]) || bytes.Equal(got, run.newHomeBlocks[block]) {
			t.Fatalf("%s: committed cut before first home write already changed target block %d", run.built.key, block)
		}
	}
	replay := newCrashDevice(append([]byte(nil), committed...))
	replayFS, err := mountScratch(replay, testClock())
	if err != nil {
		t.Fatalf("%s: mount committed cut for interrupted replay: %v", run.built.key, err)
	}
	firstRecovery := replayFS.Recovery()
	log := replayFS.log
	bs := uint64(replay.blockSize)
	superOff := log.superBlock * bs
	firstTarget, retirement := -1, -1
	var targetOrder []uint64
	for i, event := range replay.events {
		if event.flush {
			continue
		}
		if event.offset == superOff {
			if retirement < 0 && firstTarget >= 0 && be32(event.data, 0) == jbd2Magic &&
				be32(event.data, 4) == jbd2SuperblockV2 && be32(event.data, 0x1C) == 0 {
				retirement = i
			}
			continue
		}
		if retirement >= 0 {
			continue
		}
		block := event.offset / bs
		want, ok := run.newHomeBlocks[block]
		if !ok || !bytes.Equal(event.data, want) {
			continue
		}
		if firstTarget < 0 {
			firstTarget = i
		}
		targetOrder = append(targetOrder, block)
	}
	if firstTarget < 0 {
		t.Fatalf("%s: replay performed no target home metadata write; events: %s",
			run.built.key, qaUninitDescribeEvents(replay.events, log, 0, len(replay.events), bs))
	}
	if retirement < 0 {
		t.Fatalf("%s: replay has no journal retirement write; events: %s",
			run.built.key, qaUninitDescribeEvents(replay.events, log, 0, len(replay.events), bs))
	}
	if retirement <= firstTarget {
		t.Fatalf("%s: journal retirement at %d is not after first target home write %d", run.built.key, retirement, firstTarget)
	}
	if !reflect.DeepEqual(targetOrder, run.metadataBlocks) {
		t.Fatalf("%s: replay target home order %v, want metadata block order %v", run.built.key, targetOrder, run.metadataBlocks)
	}
	cut := firstTarget + 1
	if cut >= retirement {
		t.Fatalf("%s: no interrupted cut strictly between first target write %d and retirement %d", run.built.key, firstTarget, retirement)
	}
	interrupted := replay.landed(cut)
	if len(interrupted) != len(committed) {
		t.Fatalf("%s: interrupted image has wrong size", run.built.key)
	}
	// The journal is still active at the interruption: its superblock start
	// is the original live log, its target commit block is present, and the
	// filesystem still requires recovery.
	interruptedJS := interrupted[log.superBlock*bs : (log.superBlock+1)*bs]
	if be32(interruptedJS, 0) != jbd2Magic || be32(interruptedJS, 4) != jbd2SuperblockV2 {
		t.Fatalf("%s: interrupted image has no journal superblock", run.built.key)
	}
	if start := be32(interruptedJS, 0x1C); start == 0 || start != run.initialJournalStart {
		t.Fatalf("%s: interrupted journal s_start=%d, want active %d (retirement at %d not applied)", run.built.key, start, run.initialJournalStart, retirement)
	}
	interruptedCommit := interrupted[run.commitBlock*bs : (run.commitBlock+1)*bs]
	if be32(interruptedCommit, 0) != jbd2Magic || be32(interruptedCommit, 4) != jbd2Commit || be32(interruptedCommit, 8) != run.targetSeq {
		t.Fatalf("%s: interrupted image no longer has the target commit block in the journal", run.built.key)
	}
	if le32(interrupted[superblockOffset+0x60:], 0)&incompatRecover == 0 {
		t.Fatalf("%s: interrupted ext4 superblock lost needs_recovery", run.built.key)
	}
	newCount, oldCount := 0, 0
	for _, block := range run.metadataBlocks {
		raw := interrupted[block*bs : (block+1)*bs]
		switch {
		case bytes.Equal(raw, run.newHomeBlocks[block]):
			newCount++
		case bytes.Equal(raw, run.preHomeBlocks[block]):
			oldCount++
		default:
			t.Fatalf("%s: interrupted home block %d is neither its pre- nor post-replay value", run.built.key, block)
		}
	}
	if newCount == 0 {
		t.Fatalf("%s: interrupted replay at event %d changed no target home metadata block", run.built.key, cut)
	}
	if oldCount == 0 {
		t.Fatalf("%s: interrupted replay at event %d already landed every target home metadata block", run.built.key, cut)
	}
	// Recover the interrupted image with actual GoOS replay and require the
	// exact predeclared committed tree, identities, structure and accounting.
	dev, fs := recoverAt(t, append([]byte(nil), interrupted...))
	secondRecovery := fs.Recovery()
	if secondRecovery.Transactions == 0 || secondRecovery.Blocks < uint64(len(run.metadataBlocks)) {
		t.Fatalf("%s: second recovery did not replay the committed target: %+v (target blocks=%d)", run.built.key, secondRecovery, len(run.metadataBlocks))
	}
	qaLdAssertCommittedOutcome(t, run, fs, "recovery of interrupted replay")
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s: unmount after interrupted replay recovery: %v", run.built.key, err)
	}
	if err := verifyVolume(dev); err != nil {
		t.Fatalf("%s: volume check after interrupted replay recovery: %v", run.built.key, err)
	}
	// Separate clean read-only remount: no recovery is involved.
	roDevice := &scratchDevice{data: append([]byte(nil), dev.data...)}
	roFS, err := Mount(roDevice, Options{})
	if err != nil {
		t.Fatalf("%s: clean read-only remount: %v", run.built.key, err)
	}
	qaLdAssertCommittedOutcome(t, run, roFS, "clean read-only remount after interrupted replay")
	if roDevice.writes != 0 {
		t.Fatalf("%s: clean read-only remount wrote %d times", run.built.key, roDevice.writes)
	}
	if err := roFS.Unmount(); err != nil {
		t.Fatalf("%s: clean remount unmount: %v", run.built.key, err)
	}
	// Repeated recovery of the fully recovered image stays on the exact
	// committed outcome with clean accounting.
	again, second := recoverAt(t, append([]byte(nil), dev.data...))
	qaLdAssertCommittedOutcome(t, run, second, "repeated recovery after interrupted replay")
	if err := second.Unmount(); err != nil {
		t.Fatalf("%s: repeated recovery unmount: %v", run.built.key, err)
	}
	if err := verifyVolume(again); err != nil {
		t.Fatalf("%s: volume check after repeated recovery: %v", run.built.key, err)
	}
	t.Logf("%s: replay trace events=%d; first target home write %d (block %d), journal retirement %d, cut %d: new home blocks=%d old=%d; first replay record=%+v; second recovery record=%+v; metadata blocks=%v",
		run.built.key, len(replay.events), firstTarget, run.metadataBlocks[0], retirement, cut,
		newCount, oldCount, firstRecovery, secondRecovery, run.metadataBlocks)
	return &qaLdReplayEvidence{
		run: run, committedImage: committed, interrupted: interrupted,
		cut: cut, firstTarget: firstTarget, retirement: retirement,
		newHomeCount: newCount, oldHomeCount: oldCount, targetOrder: targetOrder,
		replayEvents:  append([]crashEvent(nil), replay.events...),
		firstRecovery: firstRecovery, secondRecovery: secondRecovery,
	}
}

func TestQALargeDirInterruptedReplayRootGrowth12Cascade(t *testing.T) {
	built := qaLdBuilt(t, "grow-depth1-root-full-large", "many", true,
		qaLdDepth1RootFullPlan(qaLdMetaRootLimit, qaLdMetaNodeLimit))
	run := qaLdRecordCrashRun(t, built)
	if run.oldDepth != 1 || run.newDepth != 2 {
		t.Fatalf("interrupted replay root growth depths old=%d new=%d, want 1/2", run.oldDepth, run.newDepth)
	}
	evidence := qaLdBuildInterruptedReplay(t, run)
	if out := os.Getenv("GOOS_EXT4_LARGE_DIR_EXPORT"); out != "" {
		qaLdWriteReplayEvidence(t, out, evidence)
	}
}

// qaLdWriteReplayEvidence preserves the committed cut, the interrupted raw
// replay image and the actual GoOS replay event trace outside the test.
func qaLdWriteReplayEvidence(t *testing.T, out string, evidence *qaLdReplayEvidence) {
	t.Helper()
	dir := filepath.Join(out, "replay")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := evidence.run
	if err := os.WriteFile(filepath.Join(dir, "replay-committed-cut.img"), evidence.committedImage, 0o644); err != nil {
		t.Fatalf("write replay committed cut: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "replay-interrupted.img"), evidence.interrupted, 0o644); err != nil {
		t.Fatalf("write replay interrupted image: %v", err)
	}
	var meta strings.Builder
	fmt.Fprintf(&meta, "case=grow-depth1-root-full-large\n")
	fmt.Fprintf(&meta, "target_seq=%d\n", run.targetSeq)
	fmt.Fprintf(&meta, "commit_landed_event=%d\n", run.commitEvent+1)
	fmt.Fprintf(&meta, "durable_cut_event=%d\n", run.secondFlush+1)
	fmt.Fprintf(&meta, "first_home_event=%d\n", run.firstHome)
	fmt.Fprintf(&meta, "replay_first_target_event=%d\n", evidence.firstTarget)
	fmt.Fprintf(&meta, "replay_retirement_event=%d\n", evidence.retirement)
	fmt.Fprintf(&meta, "replay_cut_event=%d\n", evidence.cut)
	fmt.Fprintf(&meta, "replay_new_home_blocks=%d\n", evidence.newHomeCount)
	fmt.Fprintf(&meta, "replay_old_home_blocks=%d\n", evidence.oldHomeCount)
	fmt.Fprintf(&meta, "first_recovery_transactions=%d\n", evidence.firstRecovery.Transactions)
	fmt.Fprintf(&meta, "first_recovery_blocks=%d\n", evidence.firstRecovery.Blocks)
	fmt.Fprintf(&meta, "second_recovery_transactions=%d\n", evidence.secondRecovery.Transactions)
	fmt.Fprintf(&meta, "second_recovery_blocks=%d\n", evidence.secondRecovery.Blocks)
	if err := os.WriteFile(filepath.Join(dir, "replay-interrupted.meta"), []byte(meta.String()), 0o644); err != nil {
		t.Fatalf("write replay meta: %v", err)
	}
	var trace strings.Builder
	trace.WriteString("event\tclass\toffset\tblock\n")
	log := run.device.log
	retirementClass := ""
	for i, event := range evidence.replayEvents {
		if event.flush {
			fmt.Fprintf(&trace, "%d\t%s\t-\t-\n", i, classFlush)
			continue
		}
		class := classData
		block := event.offset / uint64(run.device.blockSize)
		switch {
		case event.offset == log.superBlock*uint64(run.device.blockSize):
			class = classLogSuper
		case log.inLog(block):
			class = classCopy
		default:
			if _, ok := run.newHomeBlocks[block]; ok {
				class = classHome
			}
		}
		if event.offset == log.superBlock*uint64(run.device.blockSize) && class != classLogSuper {
			t.Fatalf("replay evidence: journal-superblock event %d classified %q, want %q", i, class, classLogSuper)
		}
		if i == evidence.retirement {
			retirementClass = class
			if class != classLogSuper {
				t.Fatalf("replay evidence: retirement event %d classified %q, want %q", i, class, classLogSuper)
			}
		}
		fmt.Fprintf(&trace, "%d\t%s\t%d\t%d\n", i, class, event.offset, block)
	}
	if retirementClass != classLogSuper {
		t.Fatalf("replay evidence: retirement event %d was not classified as %q (got %q)", evidence.retirement, classLogSuper, retirementClass)
	}
	if err := os.WriteFile(filepath.Join(dir, "replay-events.tsv"), []byte(trace.String()), 0o644); err != nil {
		t.Fatalf("write replay event trace: %v", err)
	}
}
