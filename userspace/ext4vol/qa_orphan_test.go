package ext4vol

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"goos/kernel/ramfs"
)

func qaOrphanFixture(t *testing.T, name string) *memDevice {
	t.Helper()
	compressed, err := os.ReadFile("../ext4/testdata/" + name + ".img.gz")
	if err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile("../ext4/testdata/SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	want := ""
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == name+".img.gz" {
			want = fields[0]
		}
	}
	if want == "" {
		t.Fatalf("%s.img.gz is not pinned in SHA256SUMS", name)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(compressed)); got != want {
		t.Fatalf("%s.img.gz sha256 %s, want %s", name, got, want)
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	image, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	return &memDevice{data: image}
}

func qaOrphanWritable(t *testing.T) (*Volume, *writableDevice) {
	t.Helper()
	device := &writableDevice{memDevice: *qaOrphanFixture(t, "orphan-clean")}
	var volume Volume
	if !volume.MountWritable(device, clock()) {
		t.Fatalf("writable orphan mount refused: %s", volume.Refusal())
	}
	return &volume, device
}

func qaOrphanWord(data []byte, offset int) uint32 {
	return binary.LittleEndian.Uint32(data[offset : offset+4])
}

func TestQAOrphanExt4volPinLifecycle(t *testing.T) {
	volume, device := qaOrphanWritable(t)
	root, status := volume.Root()
	must(t, status)
	file, status := volume.CreateName(root, name(t, "held"))
	must(t, status)
	if count, status := volume.Write(file, 0, []byte("original")); status != ramfs.StatusOK || count != len("original") {
		t.Fatalf("write held: count=%d status=%d", count, status)
	}
	_, status = volume.AcquireObject(file)
	must(t, status)
	_, status = volume.AcquireObject(file)
	must(t, status)
	must(t, volume.UnlinkName(root, name(t, "held")))
	if got := readAll(t, volume, file); got != "original" {
		t.Fatalf("held unlinked read %q", got)
	}
	if count, status := volume.Write(file, 0, []byte("modified")); status != ramfs.StatusOK || count != len("modified") {
		t.Fatalf("write held unlinked: count=%d status=%d", count, status)
	}
	if got := readAll(t, volume, file); got != "modified" {
		t.Fatalf("held unlinked read after write %q", got)
	}
	_, status = volume.ReleaseObject(file)
	must(t, status)
	if got := readAll(t, volume, file); got != "modified" {
		t.Fatalf("first release freed held file: %q", got)
	}
	_, status = volume.ReleaseObject(file)
	must(t, status)
	buffer := make([]byte, 32)
	if _, status := volume.Read(file, 0, buffer); status == ramfs.StatusOK {
		t.Fatal("last release left the unlinked object readable")
	}
	if _, status := volume.Stat(file); status == ramfs.StatusOK {
		t.Fatal("last release left the unlinked object stat-able")
	}
	if !volume.Flush() {
		t.Fatal("flush")
	}
	must(t, volume.Unmount())

	// A clean unmount clears orphan_present and preserves the orphan_file bit.
	if got := qaOrphanWord(device.data, 1024+0x5C) & 0x1000; got == 0 {
		t.Fatal("clean unmount cleared orphan_file")
	}
	if got := qaOrphanWord(device.data, 1024+0x64) & 0x10000; got != 0 {
		t.Fatal("clean unmount left orphan_present set")
	}
	var reread Volume
	if !reread.Mount(&device.memDevice) {
		t.Fatalf("read-only mount after clean unmount: %s", reread.Refusal())
	}
	root, status = reread.Root()
	must(t, status)
	if _, status := reread.OpenName(root, name(t, "held")); status != ramfs.StatusNotFound {
		t.Fatalf("unlinked held name survived clean unmount: %d", status)
	}
	must(t, reread.Unmount())
}
