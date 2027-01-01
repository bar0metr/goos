package ext4

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func qaLdWriteExportMeta(t *testing.T, path string, built *qaLdBuiltTree, fs *FS, dir *Inode, state string) {
	t.Helper()
	version, levels, count, limit := qaLdRootInfo(t, fs, dir)
	_ = version
	var b strings.Builder
	fmt.Fprintf(&b, "state=%s\n", state)
	fmt.Fprintf(&b, "large_dir=%d\n", boolInt(built.largeDir))
	fmt.Fprintf(&b, "metadata_csum=%d\n", boolInt(fs.sb.HasMetadataCsum()))
	fmt.Fprintf(&b, "dir_inode=%d\n", dir.Number)
	fmt.Fprintf(&b, "depth=%d\n", levels)
	fmt.Fprintf(&b, "root_count=%d\n", count)
	fmt.Fprintf(&b, "root_limit=%d\n", limit)
	fmt.Fprintf(&b, "node_limit=%d\n", qaLdNodeLimit(fs))
	fmt.Fprintf(&b, "leaf_limit=%d\n", fs.leafLimit())
	fmt.Fprintf(&b, "name=%s\n", built.newName)
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write meta %s: %v", path, err)
	}
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func qaLdExportClean(t *testing.T, out string, built *qaLdBuiltTree, name string) {
	t.Helper()
	device := built.device()
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("%s: mount: %v", name, err)
	}
	dir := built.dir(t, fs)
	if _, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0); err != nil {
		t.Fatalf("%s: insert: %v", name, err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("%s: sync: %v", name, err)
	}
	manifest := volumeManifest(t, fs)
	qaLdWriteExportMeta(t, filepath.Join(out, "clean", name+".meta"), built, fs, ok(fs.Inode(dir.Number)), "clean")
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s: unmount: %v", name, err)
	}
	checkVolume(t, device)
	if err := os.WriteFile(filepath.Join(out, "clean", name+".img"), device.data, 0o644); err != nil {
		t.Fatalf("write clean image %s: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(out, "clean", name+".manifest.tsv"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write clean manifest %s: %v", name, err)
	}
}

func qaLdBlockList(blocks []uint64) string {
	parts := make([]string, len(blocks))
	for i, block := range blocks {
		parts[i] = fmt.Sprintf("%d", block)
	}
	return strings.Join(parts, ",")
}

// qaLdExportCrashCut writes an actual landed event prefix and a writer-side
// predeclared manifest. It never mounts or recovers the crash image: old
// outcomes use the snapshot before the operation, new outcomes use the
// successful Sync snapshot, and the cut point and durability facts come from
// the recorded descriptor/copy/commit/fence/checkpoint event trace.
func qaLdExportCrashCut(t *testing.T, out string, run *qaLdCrashRun, name string, point int, phase string) {
	t.Helper()
	var manifest, state string
	var wantDepth, wantCount int
	switch phase {
	case "precommit":
		manifest, state, wantDepth, wantCount = run.oldManifest, "old", run.oldDepth, run.oldRootCount
	case "durable-committed", "partial-checkpoint":
		manifest, state, wantDepth, wantCount = run.newManifest, "new", run.newDepth, run.newRootCount
	default:
		t.Fatalf("%s: unknown crash export phase %q", name, phase)
	}
	if manifest == "" {
		t.Fatalf("%s: writer-side manifest for phase %s was not captured", name, phase)
	}
	landedHome := 0
	for i := run.firstHome; i < point && i < run.end; i++ {
		if !run.device.events[i].flush {
			landedHome++
		}
	}
	switch phase {
	case "precommit":
		if point != run.commitEvent {
			t.Fatalf("%s: precommit cut %d is not the commit-block event %d", name, point, run.commitEvent)
		}
	case "durable-committed":
		if point != run.secondFlush+1 || point != run.firstHome {
			t.Fatalf("%s: durable cut %d is not after the second fence at %d before first home event %d",
				name, point, run.secondFlush+1, run.firstHome)
		}
	case "partial-checkpoint":
		if point <= run.firstHome || point >= run.end || landedHome <= 0 || landedHome >= len(run.metadataBlocks) {
			t.Fatalf("%s: partial checkpoint cut %d landed %d of %d home blocks", name, point, landedHome, len(run.metadataBlocks))
		}
	}
	image := run.device.landed(point)
	if len(image) != len(run.device.base) {
		t.Fatalf("%s: exported crash image has wrong size", name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "state=%s\n", state)
	fmt.Fprintf(&b, "phase=%s\n", phase)
	fmt.Fprintf(&b, "large_dir=%d\n", boolInt(run.largeDir))
	fmt.Fprintf(&b, "metadata_csum=%d\n", boolInt(run.metadataCsum))
	fmt.Fprintf(&b, "dir_inode=%d\n", run.dirNumber)
	fmt.Fprintf(&b, "depth=%d\n", wantDepth)
	fmt.Fprintf(&b, "root_count=%d\n", wantCount)
	fmt.Fprintf(&b, "root_limit=%d\n", run.rootLimit)
	fmt.Fprintf(&b, "node_limit=%d\n", run.nodeLimit)
	fmt.Fprintf(&b, "leaf_limit=%d\n", run.leafLimit)
	fmt.Fprintf(&b, "name=%s\n", run.built.newName)
	fmt.Fprintf(&b, "target_seq=%d\n", run.targetSeq)
	fmt.Fprintf(&b, "journal_super_block=%d\n", run.journalSuperBlock)
	fmt.Fprintf(&b, "descriptor_count=%d\n", len(run.descriptorBlocks))
	fmt.Fprintf(&b, "descriptor_blocks=%s\n", qaLdBlockList(run.descriptorBlocks))
	fmt.Fprintf(&b, "metadata_count=%d\n", len(run.metadataBlocks))
	fmt.Fprintf(&b, "metadata_blocks=%s\n", qaLdBlockList(run.metadataBlocks))
	fmt.Fprintf(&b, "commit_block=%d\n", run.commitBlock)
	fmt.Fprintf(&b, "window_start=%d\n", run.start)
	fmt.Fprintf(&b, "window_end=%d\n", run.end)
	fmt.Fprintf(&b, "first_flush_event=%d\n", run.firstFlush)
	fmt.Fprintf(&b, "commit_event=%d\n", run.commitEvent)
	fmt.Fprintf(&b, "second_flush_event=%d\n", run.secondFlush)
	fmt.Fprintf(&b, "commit_landed_event=%d\n", run.commitEvent+1)
	fmt.Fprintf(&b, "durable_cut_event=%d\n", run.secondFlush+1)
	fmt.Fprintf(&b, "first_home_event=%d\n", run.firstHome)
	fmt.Fprintf(&b, "cut_event=%d\n", point)
	fmt.Fprintf(&b, "home_blocks_landed=%d\n", landedHome)
	if err := os.WriteFile(filepath.Join(out, "crash", name+".img"), image, 0o644); err != nil {
		t.Fatalf("write crash image %s: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(out, "crash", name+".manifest.tsv"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write crash manifest %s: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(out, "crash", name+".meta"), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write crash meta %s: %v", name, err)
	}
}

// TestQALargeDirExportImages writes the fixed M8d independent-checker
// inventory: six clean writable-profile deep/CRC16 images and three
// deterministic crash cuts around commit/checkpoint of a large_dir 1->2
// cascade. tools/ext4fixture/check-large-dir-mutations.sh checks the
// inventory with pinned e2fsprogs and an independent raw Python validator.
func TestQALargeDirExportImages(t *testing.T) {
	out := os.Getenv("GOOS_EXT4_LARGE_DIR_EXPORT")
	if out == "" {
		t.Skip("GOOS_EXT4_LARGE_DIR_EXPORT not set")
	}
	for _, sub := range []string{"clean", "crash"} {
		if err := os.MkdirAll(filepath.Join(out, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Clean exports. The tree builder leaves the target leaf/index posi-
	// tions determined only by raw structure, not by a previous split.
	cleanScenarios := []struct {
		name     string
		builtKey string
		base     string
		largeDir bool
		plan     qaLdTreePlan
	}{
		{"clean-leaf-d0", "export-clean-leaf-d0", "canonical", false, qaLdLeafSplitPlan()},
		{"clean-node-d1", "export-clean-node-d1", "canonical", false, qaLdDepth1NodeSplitPlan(qaLdMetaNodeLimit)},
		{"clean-root-large-d2", "export-clean-root-large-d2", "canonical", true, qaLdDepth1RootFullPlan(qaLdMetaRootLimit, qaLdMetaNodeLimit)},
		{"clean-crc16-d1", "export-clean-crc16-d1", "legacy", false, qaLdDepth0RootFullPlan(qaLdCRCRootLimit)},
		{"clean-crc16-node-d1", "export-clean-crc16-node-d1", "legacy", false, qaLdDepth1NodeSplitPlan(qaLdCRCNodeLimit)},
		{"clean-crc16-large-d2", "export-clean-crc16-large-d2", "legacy", true, qaLdDepth1RootFullPlan(qaLdCRCRootLimit, qaLdCRCNodeLimit)},
	}
	for _, scenario := range cleanScenarios {
		built := qaLdBuilt(t, scenario.builtKey, scenario.base, scenario.largeDir, scenario.plan)
		qaLdExportClean(t, out, built, scenario.name)
	}
	// Crash cuts around the root-growth 1->2 cascade.
	built := qaLdBuilt(t, "export-crash-root-large", "canonical", true, qaLdDepth1RootFullPlan(qaLdMetaRootLimit, qaLdMetaNodeLimit))
	run := qaLdRecordCrashRun(t, built)
	if run.oldDepth != 1 || run.newDepth != 2 {
		t.Fatalf("export crash depths old=%d new=%d", run.oldDepth, run.newDepth)
	}
	// Old: everything before the journal commit block is written. The
	// manifest is the writer's pre-operation snapshot, not a recovery result.
	qaLdExportCrashCut(t, out, run, "crash-old-precommit", run.commitEvent, "precommit")
	// New, proven durable only after the second flush, before any checkpoint
	// home metadata has landed. This is not the earlier commit-landed-prefence
	// cut at commitEvent+1.
	qaLdExportCrashCut(t, out, run, "crash-new-committed", run.secondFlush+1, "durable-committed")
	// New after some, but not all, checkpoint home metadata has landed.
	landed := len(run.metadataBlocks) / 2
	if landed < 1 {
		landed = 1
	}
	if landed >= len(run.metadataBlocks) {
		landed = len(run.metadataBlocks) - 1
	}
	checkpoint := run.firstHome + landed
	if checkpoint <= run.firstHome || checkpoint >= run.end {
		t.Fatalf("export checkpoint %d is not strictly inside (%d,%d)", checkpoint, run.firstHome, run.end)
	}
	qaLdExportCrashCut(t, out, run, "crash-new-checkpoint", checkpoint, "partial-checkpoint")
	replay := qaLdBuildInterruptedReplay(t, run)
	qaLdWriteReplayEvidence(t, out, replay)
	t.Logf("exported 6 clean, 3 predeclared crash cuts and interrupted replay evidence to %s", out)
}

// TestQALargeDirVMImage writes one clean deep large_dir image for the
// QEMU functional gate and the Linux 6.12 handoff gate. The Make targets
// invoke this test with GOOS_EXT4_LARGE_DIR_VM_IMAGE set before booting.
func TestQALargeDirVMImage(t *testing.T) {
	path := os.Getenv("GOOS_EXT4_LARGE_DIR_VM_IMAGE")
	if path == "" {
		t.Skip("GOOS_EXT4_LARGE_DIR_VM_IMAGE not set")
	}
	built := qaLdBuilt(t, "vm-image-root-large", "canonical", true, qaLdDepth1RootFullPlan(qaLdMetaRootLimit, qaLdMetaNodeLimit))
	device := built.device()
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("vm image mount: %v", err)
	}
	dir := built.dir(t, fs)
	if _, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0); err != nil {
		t.Fatalf("vm image insert: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("vm image sync: %v", err)
	}
	_, levels, count, _ := qaLdRootInfo(t, fs, ok(fs.Inode(dir.Number)))
	if levels != 2 || count != 1 {
		t.Fatalf("vm image root depth=%d count=%d, want 2/1", levels, count)
	}
	var meta strings.Builder
	fmt.Fprintf(&meta, "large_dir=1\nmetadata_csum=1\ndepth=2\nroot_count=1\nnames=%d\nnew_name=%s\n", len(built.names)+1, built.newName)
	if err := fs.Unmount(); err != nil {
		t.Fatalf("vm image unmount: %v", err)
	}
	if err := os.WriteFile(path, device.data, 0o644); err != nil {
		t.Fatalf("write vm image: %v", err)
	}
	if err := os.WriteFile(path+".meta", []byte(meta.String()), 0o644); err != nil {
		t.Fatalf("write vm image meta: %v", err)
	}
	t.Logf("wrote VM large_dir image %s (%d names, depth 2)", path, len(built.names)+1)
}
