package ext4

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"
	"testing"
)

// TestQAUninitCrashCutsAroundFirstUse cuts power around the first-use
// transaction on both journal tag widths. Events are selected from the
// target Sync window [T0,T1) only; unmount/reclaim is a separate phase after
// T1. The expected tree and volume state are predeclared from the
// pre-operation writer snapshot and the known successful Sync, never from
// recovery.
func TestQAUninitCrashCutsAroundFirstUse(t *testing.T) {
	for _, profile := range qaUninitProfiles {
		profile := profile
		t.Run(profile.Name, func(t *testing.T) {
			run := qaUninitRunTarget(t, profile.Name)
			qaUninitCheckCrashCuts(t, run)
		})
	}
}

// qaUninitCutExpectsNew decides which predeclared outcome a cut must show.
// Before or at the commit block old state is required. After the second fence
// new state is required. The one uncertain interval between the commit block
// event and the second fence is decided only by the valid target commit
// header actually landed in the cut image.
func qaUninitCutExpectsNew(t *testing.T, run *qaUninitTargetRun, image []byte, point int) bool {
	t.Helper()
	switch {
	case point <= run.commitIndex:
		return false
	case point <= run.secondFlush:
		off := int(run.commitOffset)
		landed := off+12 <= len(image) &&
			be32(image[off:], 0) == jbd2Magic &&
			be32(image[off:], 4) == jbd2Commit &&
			be32(image[off:], 8) == run.targetSeq
		t.Logf("%s: cut at event %d is in the uncertain commit..F2 interval; landed target commit header=%v", run.profile.Name, point, landed)
		return landed
	default:
		return true
	}
}

func qaUninitCheckCrashCuts(t *testing.T, run *qaUninitTargetRun) {
	t.Helper()
	events := len(run.device.events)
	if run.tEnd != events {
		t.Fatalf("%s: unmount ended at event %d, trace has %d", run.profile.Name, run.tEnd, events)
	}
	if run.firstHome <= run.secondFlush || run.secondFlush <= run.commitIndex || run.commitIndex <= run.firstFlush {
		t.Fatalf("%s: invalid target boundaries F1=%d commit=%d F2=%d firstHome=%d", run.profile.Name, run.firstFlush, run.commitIndex, run.secondFlush, run.firstHome)
	}
	// Deterministic torn-write cuts at every event boundary, from the mount
	// baseline through the reclaim/clean-unmount phase, plus exact landed
	// prefix cuts at each required phase boundary. Unmount/reclaim points are
	// outside the target selection window and only add new-state cuts.
	imageAtPoints := map[int]bool{}
	for point := 0; point <= events; point++ {
		imageAtPoints[point] = true
	}
	landedPoints := map[int]bool{}
	for _, point := range []int{
		0, run.t0 - 1, run.t0, run.t0 + 1, run.t0 + 2,
		run.firstFlush, run.firstFlush + 1, run.commitIndex, run.secondFlush, run.secondFlush + 1,
		run.firstHome + 1, run.firstHome + 3, run.firstHome + 7, run.t1,
		run.t1 + 1, run.tAfterSync + 3, run.tAfterSync + 6, run.tEnd - 3, run.tEnd,
	} {
		if point >= 0 && point <= events {
			landedPoints[point] = true
		}
	}
	for name, point := range map[string]int{
		"mount baseline":           run.t0,
		"home data write":          run.t0,
		"first fence F1":           run.firstFlush,
		"commit block":             run.commitIndex,
		"second fence F2":          run.secondFlush,
		"after first home write":   run.firstHome + 1,
		"after partial checkpoint": run.firstHome + 3,
		"end of target Sync":       run.t1,
		"reclaim/unmount":          run.tEnd,
	} {
		if !landedPoints[point] {
			t.Fatalf("%s: required %s cut point %d is not represented", run.profile.Name, name, point)
		}
	}
	var torn []int
	for point := range imageAtPoints {
		torn = append(torn, point)
	}
	sort.Ints(torn)
	for _, point := range torn {
		seed := int64(point)*7919 + 0x51a7
		image := run.device.imageAt(point, rand.New(rand.NewSource(seed)))
		wantNew := qaUninitCutExpectsNew(t, run, image, point)
		label := fmt.Sprintf("%s torn imageAt(%d) seed=%d", run.profile.Name, point, seed)
		qaUninitCheckRecovery(t, run, image, wantNew, label, false)
	}
	var exact []int
	for point := range landedPoints {
		exact = append(exact, point)
	}
	sort.Ints(exact)
	for _, point := range exact {
		image := run.device.landed(point)
		// landed applies every event before point; get the same predeclared
		// decision from point and the landed commit header.
		wantNew := qaUninitCutExpectsNew(t, run, image, point)
		label := fmt.Sprintf("%s landed prefix(%d)", run.profile.Name, point)
		if point <= run.commitIndex && wantNew {
			t.Fatalf("%s: landed prefix cut at %d (<= commit index %d) expected new state", run.profile.Name, point, run.commitIndex)
		}
		if point > run.secondFlush && !wantNew {
			t.Fatalf("%s: landed prefix cut at %d (> second fence %d) did not require new state", run.profile.Name, point, run.secondFlush)
		}
		qaUninitCheckRecovery(t, run, image, wantNew, label, false)
	}
	t.Logf("%s: %d torn imageAt cuts and %d landed prefix cuts checked; F1=%d commit=%d F2=%d firstHome=%d T0=%d T1=%d end=%d",
		run.profile.Name, len(torn), len(exact), run.firstFlush, run.commitIndex, run.secondFlush, run.firstHome, run.t0, run.t1, run.tEnd)
}

// TestQAUninitInterruptedReplayCommittedFirstUse starts from the committed
// dirty raw image cut at C_new = F2+1, lets actual GoOS writable mounting
// replay the committed target transaction, and cuts power again after at
// least one target home metadata write but before the journal is retired.
func TestQAUninitInterruptedReplayCommittedFirstUse(t *testing.T) {
	for _, profile := range qaUninitProfiles {
		profile := profile
		t.Run(profile.Name, func(t *testing.T) {
			run := qaUninitRunTarget(t, profile.Name)
			qaUninitInterruptedReplay(t, run)
		})
	}
}

func qaUninitInterruptedReplay(t *testing.T, run *qaUninitTargetRun) {
	t.Helper()
	profile := run.profile
	if len(run.committedCutImage) == 0 {
		t.Fatalf("%s: committed cut image was not captured", profile.Name)
	}
	replay := newCrashDevice(qaUninitCopy(run.committedCutImage))
	replayFS, err := mountScratch(replay, testClock())
	if err != nil {
		t.Fatalf("%s: mount committed dirty image for interrupted replay: %v", profile.Name, err)
	}
	log := replayFS.log
	superOff := log.superBlock * qaUninitBlockSize
	firstTarget, retirement := -1, -1
	var targetOrder []uint64
	for i, ev := range replay.events {
		if ev.flush {
			continue
		}
		if ev.offset == superOff {
			if retirement < 0 && firstTarget >= 0 && be32(ev.data, 0x1C) == 0 {
				retirement = i
			}
			continue
		}
		if retirement >= 0 {
			continue
		}
		block := ev.offset / qaUninitBlockSize
		want, ok := run.newHomeBlocks[block]
		if !ok || !bytes.Equal(ev.data, want) {
			continue
		}
		if firstTarget < 0 {
			firstTarget = i
		}
		targetOrder = append(targetOrder, block)
	}
	if firstTarget < 0 {
		t.Fatalf("%s: replay performed no target home metadata write; events: %s", profile.Name, qaUninitDescribeEvents(replay.events, log, 0, len(replay.events), qaUninitBlockSize))
	}
	if retirement < 0 {
		t.Fatalf("%s: journal retirement (journal-superblock write with s_start=0) not found after the replay home writes; events: %s", profile.Name, qaUninitDescribeEvents(replay.events, log, 0, len(replay.events), qaUninitBlockSize))
	}
	if retirement <= firstTarget {
		t.Fatalf("%s: journal retirement at event %d is not after the first target home write at %d", profile.Name, retirement, firstTarget)
	}
	if !qaUninitEqualBlocks(targetOrder, run.metaBlocks) {
		t.Fatalf("%s: target home writes before retirement = %v, want sorted target blocks %v", profile.Name, targetOrder, run.metaBlocks)
	}
	cut := firstTarget + 1
	if cut >= retirement {
		t.Fatalf("%s: no cut strictly between first target home write %d and journal retirement %d", profile.Name, firstTarget, retirement)
	}
	interrupted := replay.landed(cut)
	// The interrupted copy must still carry the directory/committed target in
	// the journal (not retired) while at least one target home block is new
	// and at least one is still old.
	superRaw, err := qaUninitBlockBytes(interrupted, log.superBlock)
	if err != nil {
		t.Fatal(err)
	}
	if got := be32(superRaw, 0x1C); got == 0 || got != run.initialJournalStart {
		t.Fatalf("%s: interrupted replay journal s_start=%d, want the still-active %d (retirement at event %d must not be applied)", profile.Name, got, run.initialJournalStart, retirement)
	}
	commitRaw, err := qaUninitBlockBytes(interrupted, run.commitBlock)
	if err != nil {
		t.Fatal(err)
	}
	if be32(commitRaw, 0) != jbd2Magic || be32(commitRaw, 4) != jbd2Commit || be32(commitRaw, 8) != run.targetSeq {
		t.Fatalf("%s: interrupted replay no longer has the target commit block in the journal", profile.Name)
	}
	newCount, oldCount := 0, 0
	for _, block := range run.metaBlocks {
		raw, err := qaUninitBlockBytes(interrupted, block)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case bytes.Equal(raw, run.newHomeBlocks[block]):
			newCount++
		case bytes.Equal(raw, run.preHomeBlocks[block]):
			oldCount++
		default:
			t.Fatalf("%s: interrupted replay home block %d is neither its old nor its new value", profile.Name, block)
		}
	}
	if newCount == 0 {
		t.Fatalf("%s: interrupted replay at event %d has no target home metadata block with its new value", profile.Name, cut)
	}
	if oldCount == 0 {
		t.Fatalf("%s: interrupted replay at event %d already applied every target home block; cut is not before retirement", profile.Name, cut)
	}
	t.Logf("%s: replay trace has %d events; first target home write (block %d) at event %d, journal retirement at event %d; cutting at %d (new home blocks=%d old=%d, target home order=%v)",
		profile.Name, len(replay.events), run.metaBlocks[0], firstTarget, retirement, cut, newCount, oldCount, targetOrder)

	// Recover the interrupted copy with actual GoOS replay and require the
	// exact committed outcome, clean accounting and idempotence.
	dev, fs := recoverAt(t, qaUninitCopy(interrupted))
	manifest := volumeManifest(t, fs)
	if err := qaUninitOutcomeError(profile, dev.data, manifest, true, run.newManifest, []byte(qaUninitCrashPayload), qaUninitDirName); err != nil {
		t.Fatalf("%s: recovery of interrupted replay: %v", profile.Name, err)
	}
	qaUninitCheckNewFS(t, fs)
	recovery := fs.Recovery()
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s: clean unmount after interrupted replay recovery: %v", profile.Name, err)
	}
	if err := verifyVolume(dev); err != nil {
		t.Fatalf("%s: volume accounting/ownership after interrupted replay recovery: %v", profile.Name, err)
	}
	// Distinct clean remount of the recovered image: no recovery is involved.
	roDevice := &scratchDevice{data: qaUninitCopy(dev.data)}
	roFS, err := Mount(roDevice, Options{})
	if err != nil {
		t.Fatalf("%s: clean read-only remount after interrupted replay recovery: %v", profile.Name, err)
	}
	if got := volumeManifest(t, roFS); got != run.newManifest {
		t.Fatalf("%s: clean remount after interrupted replay recovery differs from the predeclared new tree", profile.Name)
	}
	if roDevice.writes != 0 {
		t.Fatalf("%s: clean read-only remount after interrupted replay recovery wrote %d times", profile.Name, roDevice.writes)
	}
	if err := roFS.Unmount(); err != nil {
		t.Fatalf("%s: clean remount unmount after interrupted replay recovery: %v", profile.Name, err)
	}
	// Recovery is idempotent: recovering the fully recovered image again keeps
	// the exact committed tree and clean accounting.
	again, second := recoverAt(t, qaUninitCopy(dev.data))
	secondManifest := volumeManifest(t, second)
	if err := qaUninitOutcomeError(profile, again.data, secondManifest, true, run.newManifest, []byte(qaUninitCrashPayload), qaUninitDirName); err != nil {
		t.Fatalf("%s: repeated recovery after interrupted replay: %v", profile.Name, err)
	}
	if err := second.Unmount(); err != nil {
		t.Fatalf("%s: clean unmount after repeated recovery: %v", profile.Name, err)
	}
	if err := verifyVolume(again); err != nil {
		t.Fatalf("%s: volume accounting/ownership after repeated recovery: %v", profile.Name, err)
	}
	t.Logf("%s: interrupted replay recovery at cut %d yielded the predeclared committed tree; recovery record %+v; clean remount and repeated recovery verified", profile.Name, cut, recovery)

	// Optional torn cuts inside the replay interval: the commit stays durable
	// and every landed subset of replay home writes must recover to new state.
	seen := map[int]bool{cut: true}
	for _, point := range []int{firstTarget + 1, firstTarget + (retirement-firstTarget)/2, retirement - 1} {
		if point <= firstTarget || point >= retirement || seen[point] {
			continue
		}
		seen[point] = true
		seed := int64(point)*104729 + 0x2051
		image := replay.imageAt(point, rand.New(rand.NewSource(seed)))
		label := fmt.Sprintf("%s torn interrupted replay imageAt(%d) seed=%d", profile.Name, point, seed)
		qaUninitCheckRecovery(t, run, image, true, label, false)
	}
}

// TestQAUninitLostCommitNegativeControl proves that the same strict
// committed-outcome helper used after the second fence rejects a lost target
// update. The target commit header is zeroed in a disposable copy of the
// committed raw image (after the declared F2+1 cut) while its manifest and
// metadata stay untouched; recovery then yields the old tree and the strict
// committed predicate must return an error. The positive precondition runs
// the unmodified committed cut through the same predicate.
func TestQAUninitLostCommitNegativeControl(t *testing.T) {
	for _, profile := range qaUninitProfiles {
		profile := profile
		t.Run(profile.Name, func(t *testing.T) {
			run := qaUninitRunTarget(t, profile.Name)
			// Positive precondition: the genuine committed cut is accepted.
			goodDev, goodFS := recoverAt(t, qaUninitCopy(run.committedCutImage))
			goodManifest := volumeManifest(t, goodFS)
			if goodManifest != run.newManifest {
				t.Fatalf("positive precondition: genuine committed cut did not recover the predeclared new tree")
			}
			if err := qaUninitOutcomeError(profile, goodDev.data, goodManifest, true, run.newManifest, []byte(qaUninitCrashPayload), qaUninitDirName); err != nil {
				t.Fatalf("positive precondition: strict committed predicate rejected the genuine committed cut: %v", err)
			}
			if err := goodFS.Unmount(); err != nil {
				t.Fatalf("positive precondition unmount: %v", err)
			}
			if err := verifyVolume(goodDev); err != nil {
				t.Fatalf("positive precondition volume check: %v", err)
			}
			// Negative control: zero the target commit header (magic, type and
			// sequence) in a disposable copy, leaving every other byte intact.
			bad := qaUninitCopy(run.committedCutImage)
			off := int(run.commitOffset)
			if off+12 > len(bad) || be32(bad[off:], 0) != jbd2Magic || be32(bad[off:], 4) != jbd2Commit || be32(bad[off:], 8) != run.targetSeq {
				t.Fatalf("negative control precondition: commit offset %d does not hold the target commit header in the committed cut", off)
			}
			for i := 0; i < 12; i++ {
				bad[off+i] = 0
			}
			dev, fs := recoverAt(t, qaUninitCopy(bad))
			manifest := volumeManifest(t, fs)
			if manifest != run.oldManifest {
				t.Fatalf("negative control precondition: invalidating target commit block %d did not yield the old baseline tree", run.commitBlock)
			}
			if err := qaUninitOutcomeError(profile, dev.data, manifest, false, run.oldManifest, nil, qaUninitDirName); err != nil {
				t.Fatalf("negative control precondition: old tree after lost commit does not pass the incomplete predicate: %v", err)
			}
			err := qaUninitOutcomeError(profile, dev.data, manifest, true, run.newManifest, []byte(qaUninitCrashPayload), qaUninitDirName)
			if err == nil {
				t.Fatalf("strict committed predicate accepted a lost target update after the second fence (commit block %d invalidated)", run.commitBlock)
			}
			if !strings.Contains(err.Error(), "committed outcome") {
				t.Fatalf("strict committed predicate rejected the lost update for an unexpected reason: %v", err)
			}
			t.Logf("%s: EXPECTED REJECTION: invalidated target commit at block %d after declared cut F2+1 -> recovered old baseline tree; strict committed assertion error: %v", profile.Name, run.commitBlock, err)
			if err := fs.Unmount(); err != nil {
				t.Fatalf("negative control unmount: %v", err)
			}
			if err := verifyVolume(dev); err != nil {
				t.Fatalf("negative control volume check after old recovery: %v", err)
			}
		})
	}
}

// TestQAUninitExportImages writes the fixed R1 inventory for
// tools/ext4fixture/check-uninit-mutations.sh: the clean control, the
// incomplete first-use cut at F1+1 and the committed first-use cut at F2+1
// for both uninit-32 and uninit-wide, with independent expected manifests
// and the metadata (target sequence, journal tag width/mode, fence, commit
// and home event indices, raw commit/descriptor hashes) the checker needs.
func TestQAUninitExportImages(t *testing.T) {
	out := os.Getenv("GOOS_EXT4_UNINIT_EXPORT")
	if out == "" {
		t.Skip("GOOS_EXT4_UNINIT_EXPORT not set")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Run("clean", func(t *testing.T) {
		profile := qaUninitProfileFor(t, "uninit-32")
		fs, device := scratch(t, "uninit-32")
		journalSuperBlock := fs.log.superBlock
		dir, err := fs.Mkdir(root(t, fs), []byte(qaUninitCleanDirName), 0o755, 0, 0)
		if err != nil {
			t.Fatalf("clean control Mkdir: %v", err)
		}
		if dir.Number != qaUninitDirInodeNum || !dir.IsDir() {
			t.Fatalf("clean control directory inode %d, want 4097", dir.Number)
		}
		file, err := fs.Create(dir, []byte("payload"), ModeRegular|0o644, 0, 0)
		if err != nil {
			t.Fatalf("clean control Create: %v", err)
		}
		if file.Number != qaUninitFileInodeNum || !file.IsRegular() {
			t.Fatalf("clean control payload inode %d, want 4098", file.Number)
		}
		if n, err := fs.WriteFile(file, 0, []byte(qaUninitCleanPayload)); err != nil || n != len(qaUninitCleanPayload) {
			t.Fatalf("clean control WriteFile = %d, %v; want %d bytes", n, err, len(qaUninitCleanPayload))
		}
		if err := fs.Sync(); err != nil {
			t.Fatalf("clean control Sync: %v", err)
		}
		manifest := qaUninitExpectedManifest("clean")
		if got := volumeManifest(t, fs); got != manifest {
			t.Fatalf("clean control writer manifest differs from the predeclared clean manifest:\ngot:\n%swant:\n%s", got, manifest)
		}
		if err := qaUninitRawStateError(profile, device.data, true, []byte(qaUninitCleanPayload), qaUninitCleanDirName); err != nil {
			t.Fatalf("clean control raw state after Sync: %v", err)
		}
		gotFile := resolve(t, fs, "/"+qaUninitCleanDirName+"/payload")
		if gotBytes := readAll(t, fs, gotFile); !bytes.Equal(gotBytes, []byte(qaUninitCleanPayload)) {
			t.Fatalf("clean control payload bytes = %q, want %q", gotBytes, qaUninitCleanPayload)
		}
		qaUninitCheckSentinels(t, fs)
		if err := fs.Unmount(); err != nil {
			t.Fatalf("clean control Unmount: %v", err)
		}
		after, err := qaUninitSnapshot(device.data)
		if err != nil {
			t.Fatal(err)
		}
		if after.SB.NeedsRecovery() || after.SB.State&stateValid == 0 {
			t.Fatalf("clean control left incompat=%#x state=%#x after unmount", after.SB.Features.Incompat, after.SB.State)
		}
		if err := qaUninitRawStateError(profile, device.data, true, []byte(qaUninitCleanPayload), qaUninitCleanDirName); err != nil {
			t.Fatalf("clean control raw state after unmount: %v", err)
		}
		if err := verifyVolume(device); err != nil {
			t.Fatalf("clean control volume accounting/ownership: %v", err)
		}
		roDevice := &scratchDevice{data: qaUninitCopy(device.data)}
		roFS, err := Mount(roDevice, Options{})
		if err != nil {
			t.Fatalf("clean control read-only remount: %v", err)
		}
		if got := volumeManifest(t, roFS); got != manifest {
			t.Fatalf("clean control read-only remount manifest differs from the predeclared clean manifest")
		}
		if roDevice.writes != 0 {
			t.Fatalf("clean control read-only remount wrote %d times", roDevice.writes)
		}
		if err := roFS.Unmount(); err != nil {
			t.Fatalf("clean control read-only unmount: %v", err)
		}
		qaUninitWriteCleanExport(t, out, device.data, manifest, journalSuperBlock)
		t.Logf("clean-uninit: exported cleanly unmounted uninit-32 control with %d-byte payload hash=%s", len(qaUninitCleanPayload), qaUninitPayloadSHA(qaUninitCleanPayload))
	})
	for _, profile := range qaUninitProfiles {
		profile := profile
		t.Run(profile.Name, func(t *testing.T) {
			run := qaUninitRunTarget(t, profile.Name)
			oldName := "old-uninit-" + profile.Label
			newName := "committed-uninit-" + profile.Label
			qaUninitWriteExport(t, out, oldName, "incomplete", run, run.oldCutImage, run.cutOld, run.oldManifest)
			qaUninitWriteExport(t, out, newName, "committed", run, run.committedCutImage, run.cutNew, run.newManifest)
			t.Logf("%s: exported %s (cut F1+1=%d) and %s (cut F2+1=%d); target seq=%d tag width=%d journal csum=%d; descriptor block=%d sha256=%s; commit block=%d sha256=%s",
				profile.Name, oldName, run.cutOld, newName, run.cutNew, run.targetSeq, run.tagWidth, run.journalCsum,
				run.descriptorBlock, qaUninitSHA(run.descriptorData), run.commitBlock, qaUninitSHA(run.commitData))
		})
	}
}
