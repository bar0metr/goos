package ext4

import (
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

func qaUninitCrashRun(t *testing.T) (*crashDevice, string, string) {
	t.Helper()
	device := newCrashDevice(fixture(t, "uninit-32").data)
	fs := ok(mountScratch(device, testClock()))
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	before := volumeManifest(t, fs)
	if _, err := fs.Mkdir(root(t, fs), []byte("qa-crash-dir"), 0o755, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	after := volumeManifest(t, fs)
	// Unmount appends the checkpoint, reclaim, journal-superblock advance and
	// clean-superblock events, so the sampled cuts also cover those boundaries.
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	return device, before, after
}

func TestQAUninitCrashCutsAroundFirstUse(t *testing.T) {
	device, before, after := qaUninitCrashRun(t)
	// The first-use operation starts after the mount/sync baseline. Record
	// cuts from that baseline through the final home write of the operation.
	// Most events belong to the mutation and its commit; sample the edges and
	// every class of event rather than every event in normal mode.
	points := map[int]bool{}
	end := len(device.events)
	for _, point := range []int{end - 6, end - 4, end - 2, end - 1, end} {
		if point >= 0 && point <= end {
			points[point] = true
		}
	}
	classes := device.classify()
	for _, class := range []string{classLogSuper, classDescriptor, classCopy, classRevoke, classCommit, classHome, classSuper, classFlush} {
		found := -1
		for index, got := range classes {
			if got == class && index > 0 {
				found = index
			}
		}
		if found >= 0 {
			points[found] = true
			points[found+1] = true
		}
	}
	// Add early and middle cuts.
	for _, point := range []int{0, 1, end / 4, end / 2, 3 * end / 4} {
		if point >= 0 && point <= end {
			points[point] = true
		}
	}
	for point := range points {
		image := device.imageAt(point, rand.New(rand.NewSource(int64(point+17))))
		roDevice := &scratchDevice{data: qaUninitCopy(image)}
		roFS, roErr := Mount(roDevice, Options{})
		if roErr == nil {
			roManifest := volumeManifest(t, roFS)
			if roManifest != before && roManifest != after {
				t.Fatalf("RO cut at event %d observed a tree that is neither old nor committed", point)
			}
			if err := roFS.Unmount(); err != nil {
				t.Fatalf("RO cut %d unmount: %v", point, err)
			}
		} else if kind := KindOf(roErr); kind != KindNeedsRecovery && kind != KindCorrupt {
			t.Fatalf("RO cut %d refused with %v (%v), want recovery or corrupt", point, kind, roErr)
		}
		if roDevice.writes != 0 {
			t.Fatalf("RO cut %d wrote %d times", point, roDevice.writes)
		}
		dev, fs := recoverAt(t, image)
		manifest := volumeManifest(t, fs)
		if manifest != before && manifest != after {
			t.Fatalf("cut at event %d recovered a state that is neither the old nor committed tree:\n%s", point, manifest)
		}
		if err := fs.Unmount(); err != nil {
			t.Fatalf("cut %d clean unmount: %v", point, err)
		}
		if err := verifyVolume(dev); err != nil {
			t.Fatalf("cut %d volume verification: %v", point, err)
		}
		// Repeated recovery is idempotent and keeps the same tree.
		again, second := recoverAt(t, qaUninitCopy(dev.data))
		if got := volumeManifest(t, second); got != manifest {
			t.Fatalf("cut %d second recovery changed tree:\n%s\nwant:\n%s", point, got, manifest)
		}
		if err := second.Unmount(); err != nil {
			t.Fatalf("cut %d second unmount: %v", point, err)
		}
		if err := verifyVolume(again); err != nil {
			t.Fatalf("cut %d second verification: %v", point, err)
		}
	}
}

func TestQAUninitExportImages(t *testing.T) {
	out := os.Getenv("GOOS_EXT4_UNINIT_EXPORT")
	if out == "" {
		t.Skip("GOOS_EXT4_UNINIT_EXPORT not set")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Run("clean", func(t *testing.T) {
		fs, device := scratch(t, "uninit-32")
		dir, err := fs.Mkdir(root(t, fs), []byte("qa-export-dir"), 0o755, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		file, err := fs.Create(dir, []byte("payload"), ModeRegular|0o644, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fs.WriteFile(file, 0, []byte("GDT_CSUM export payload\n")); err != nil {
			t.Fatal(err)
		}
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := qaUninitDescriptorValid(t, device.data); err != nil {
			t.Fatal(err)
		}
		if err := fs.Unmount(); err != nil {
			t.Fatal(err)
		}
		ro := &scratchDevice{data: qaUninitCopy(device.data)}
		roFS, err := Mount(ro, Options{})
		if err != nil {
			t.Fatal(err)
		}
		manifest := volumeManifest(t, roFS)
		if err := roFS.Unmount(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "clean-uninit.img"), device.data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "clean-uninit.manifest.tsv"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	for _, tc := range []struct {
		fixture string
		name    string
	}{
		{"uninit-32", "crash-uninit"},
		{"uninit-wide", "crash-uninit-wide"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			device := newCrashDevice(fixture(t, tc.fixture).data)
			fs := ok(mountScratch(device, testClock()))
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			dir, err := fs.Mkdir(root(t, fs), []byte("qa-crash-export"), 0o755, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			file, err := fs.Create(dir, []byte("payload"), ModeRegular|0o644, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fs.WriteFile(file, 0, []byte("crash export payload\n")); err != nil {
				t.Fatal(err)
			}
			beforeSync := len(device.events)
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			end := len(device.events)
			point := beforeSync + (end-beforeSync)/2
			if point >= end {
				point = end - 1
			}
			raw := device.imageAt(point, rand.New(rand.NewSource(9)))
			recovered, recFS := recoverAt(t, qaUninitCopy(raw))
			manifest := volumeManifest(t, recFS)
			if err := recFS.Unmount(); err != nil {
				t.Fatal(err)
			}
			if err := verifyVolume(recovered); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out, tc.name+".img"), raw, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out, tc.name+".manifest.tsv"), []byte(manifest), 0o644); err != nil {
				t.Fatal(err)
			}
		})
	}
}
