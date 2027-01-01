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

func qaLdExportCrashCut(t *testing.T, out string, run *qaLdCrashRun, name string, point int, wantNew bool) {
	t.Helper()
	var image []byte
	if point == run.end {
		image = run.device.landed(point)
	} else {
		image = run.device.landed(point)
	}
	fs, err := mountScratch(&scratchDevice{data: append([]byte(nil), image...)}, testClock())
	if err != nil {
		t.Fatalf("%s: recovery mount: %v", name, err)
	}
	dir, err := fs.Inode(run.dirNumber)
	if err != nil {
		t.Fatalf("%s: recovery dir: %v", name, err)
	}
	_, levels, count, _ := qaLdRootInfo(t, fs, dir)
	wantDepth := run.oldDepth
	if wantNew {
		wantDepth = run.newDepth
	}
	if levels != wantDepth {
		t.Fatalf("%s: recovered depth %d, want %d", name, levels, wantDepth)
	}
	manifest := volumeManifest(t, fs)
	state := "old"
	if wantNew {
		state = "new"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "state=%s\n", state)
	fmt.Fprintf(&b, "large_dir=%d\n", boolInt(run.built.largeDir))
	fmt.Fprintf(&b, "metadata_csum=%d\n", boolInt(fs.sb.HasMetadataCsum()))
	fmt.Fprintf(&b, "dir_inode=%d\n", run.dirNumber)
	fmt.Fprintf(&b, "depth=%d\n", levels)
	fmt.Fprintf(&b, "root_count=%d\n", count)
	fmt.Fprintf(&b, "root_limit=%d\n", qaLdRootLimit(fs))
	fmt.Fprintf(&b, "node_limit=%d\n", qaLdNodeLimit(fs))
	fmt.Fprintf(&b, "leaf_limit=%d\n", fs.leafLimit())
	fmt.Fprintf(&b, "name=%s\n", run.built.newName)
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s: recovery unmount: %v", name, err)
	}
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
	// Old: everything before the journal commit block is written.
	qaLdExportCrashCut(t, out, run, "crash-old-precommit", run.commitEvent, false)
	// New committed, before checkpointing home metadata: commit block has
	// been written and its flush handled it; no home write beyond that.
	qaLdExportCrashCut(t, out, run, "crash-new-committed", run.commitEvent+1, true)
	// New after some checkpoint home metadata has landed.
	checkpoint := run.end
	for i := run.commitEvent + 1; i < run.end; i++ {
		if run.eventClasses[i] == classHome {
			checkpoint = i + 1
			break
		}
	}
	if checkpoint == run.end {
		t.Fatalf("export crash run has no home metadata event after commit")
	}
	qaLdExportCrashCut(t, out, run, "crash-new-checkpoint", checkpoint, true)
	t.Logf("exported 6 clean and 3 crash large-dir images to %s", out)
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
