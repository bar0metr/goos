package ext4

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func qaOrphanWriteExport(t *testing.T, dir, name string, image []byte, tree string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".img"), image, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".tree.tsv"), []byte(tree), 0o644); err != nil {
		t.Fatal(err)
	}
}

func qaOrphanExportClean(t *testing.T, dir, name, fixtureName string, mutate func(t *testing.T, fs *FS)) {
	t.Helper()
	fs, device := scratch(t, fixtureName)
	mutate(t, fs)
	if err := fs.Sync(); err != nil {
		t.Fatalf("%s sync: %v", name, err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s unmount: %v", name, err)
	}
	image := append([]byte(nil), device.data...)
	compat, incompat, ro, stateBits, last, inode := qaOrphanFeatureBits(image)
	if compat&qaOrphanCompatFile == 0 || inode == 0 || ro&qaOrphanROPresent != 0 ||
		incompat&0x4 != 0 || stateBits&0x1 == 0 || last != 0 {
		t.Fatalf("%s clean export superblock: compat=%#x incompat=%#x ro=%#x state=%#x last=%d",
			name, compat, incompat, ro, stateBits, last)
	}
	if parsed := qaOrphanStateAt(t, image); len(parsed.slots) != 0 {
		t.Fatalf("%s clean export has %d orphan slots", name, len(parsed.slots))
	}
	roDev := &scratchDevice{data: append([]byte(nil), image...)}
	roFS, err := Mount(roDev, Options{})
	if err != nil {
		t.Fatalf("%s read-only export view: %v", name, err)
	}
	tree := volumeManifest(t, roFS)
	if err := roFS.Unmount(); err != nil {
		t.Fatal(err)
	}
	qaMustNoWrites(t, roDev, name+" read-only export view")
	qaOrphanWriteExport(t, dir, name, image, tree)
}

func TestQAExportOrphanImages(t *testing.T) {
	out := os.Getenv("GOOS_EXT4_ORPHAN_EXPORT")
	if out == "" {
		t.Skip("GOOS_EXT4_ORPHAN_EXPORT not set")
	}
	dir := filepath.Join(out, "clean")
	qaOrphanExportClean(t, dir, "clean-lifecycle", "orphan-clean", func(t *testing.T, fs *FS) {
		kept, err := fs.Create(root(t, fs), []byte("kept.bin"), ModeRegular|0o644, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fs.WriteFile(kept, 0, []byte("kept after lifecycle\n")); err != nil {
			t.Fatal(err)
		}
		held, err := fs.Create(root(t, fs), []byte("held.bin"), ModeRegular|0o644, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fs.WriteFile(held, 0, []byte("held payload\n")); err != nil {
			t.Fatal(err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := fs.Pin(held); err != nil {
			t.Fatal(err)
		}
		if err := fs.Unlink(root(t, fs), []byte("held.bin")); err != nil {
			t.Fatal(err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := fs.Unpin(held); err != nil {
			t.Fatal(err)
		}
		trunc, err := fs.Create(root(t, fs), []byte("trunc.bin"), ModeRegular|0o644, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fs.WriteFile(trunc, 0, bytes.Repeat([]byte("truncate-data-"), 700)); err != nil {
			t.Fatal(err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := fs.Truncate(trunc, 4097); err != nil {
			t.Fatal(err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
	})
	qaOrphanExportClean(t, dir, "clean-small", "orphan-small", func(t *testing.T, fs *FS) {
		held, err := fs.Create(root(t, fs), []byte("small-held.bin"), ModeRegular|0o644, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fs.WriteFile(held, 0, []byte("small file\n")); err != nil {
			t.Fatal(err)
		}
		if err := fs.Pin(held); err != nil {
			t.Fatal(err)
		}
		if err := fs.Unlink(root(t, fs), []byte("small-held.bin")); err != nil {
			t.Fatal(err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := fs.Unpin(held); err != nil {
			t.Fatal(err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
	})
}

func qaExportOrphanCrashMode(t *testing.T, dir, prefix string, syncEvery int) int {
	t.Helper()
	run := qaOrphanRecord(t, syncEvery)
	candidates := map[int]bool{}
	for index := range run.ends {
		if run.synced[index] >= 0 {
			candidates[run.synced[index]] = true
		}
	}
	points := make([]int, 0, len(candidates))
	for point := range candidates {
		points = append(points, point)
	}
	sort.Ints(points)
	exported := 0
	seen := map[string]bool{}
	random := rand.New(rand.NewSource(int64(9000 + syncEvery)))
	for _, point := range points {
		if exported >= 2 {
			break
		}
		image := run.device.imageAt(point, random)
		compat, _, _, _, last, inode := qaOrphanFeatureBits(image)
		if compat&qaOrphanCompatFile == 0 || inode == 0 {
			continue
		}
		rawState := qaOrphanStateAt(t, image)
		if len(rawState.slots) == 0 && last == 0 {
			continue
		}
		recoveredDev := &scratchDevice{data: append([]byte(nil), image...)}
		recovered, err := mountScratch(recoveredDev, testClock())
		if err != nil {
			t.Fatalf("%s cut %d: GoOS recovery: %v", prefix, point, err)
		}
		tree := volumeManifest(t, recovered)
		if err := recovered.Unmount(); err != nil {
			t.Fatalf("%s cut %d: unmount: %v", prefix, point, err)
		}
		signature := fmt.Sprintf("%s|%d|%d", tree, len(rawState.slots), last)
		if seen[signature] {
			continue
		}
		seen[signature] = true
		name := fmt.Sprintf("%s-%02d", prefix, exported)
		qaOrphanWriteExport(t, dir, name, image, tree)
		if err := os.WriteFile(filepath.Join(dir, name+".recovered"), recoveredDev.data, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(image)
		if err := os.WriteFile(filepath.Join(dir, name+".raw.sha256"),
			[]byte(fmt.Sprintf("%x  %s.img\n", sum, name)), 0o644); err != nil {
			t.Fatal(err)
		}
		exported++
		t.Logf("%s cut %d: exported dirty image and GoOS recovered clean image", prefix, point)
	}
	return exported
}

func TestQAExportOrphanCrashImages(t *testing.T) {
	out := os.Getenv("GOOS_EXT4_ORPHAN_EXPORT")
	if out == "" {
		t.Skip("GOOS_EXT4_ORPHAN_EXPORT not set")
	}
	dir := filepath.Join(out, "crash")
	total := 0
	for _, mode := range []struct {
		prefix    string
		syncEvery int
	}{
		{"sync", 1},
		{"batch", 5},
	} {
		exported := qaExportOrphanCrashMode(t, dir, mode.prefix, mode.syncEvery)
		if exported < 2 {
			t.Fatalf("%s: exported %d orphan crash cuts, want at least 2", mode.prefix, exported)
		}
		total += exported
	}
	if total < 4 {
		t.Fatalf("exported %d orphan crash cuts, want at least 4", total)
	}
}
