package ext4

import (
	"fmt"
	"math/rand"
	"testing"
)

func attributeManifest(t testing.TB, fs *FS) string {
	t.Helper()
	inode := resolve(t, fs, "/hello.txt")
	return fmt.Sprintf("%sattrs\t%o\t%d\t%d\t%+v\t%+v\t%+v\t%+v\t%t\n",
		volumeManifest(t, fs), inode.Mode, inode.UID, inode.GID, inode.Access, inode.Modify, inode.Change, inode.Create, inode.HasCreate)
}

// TestSetAttributesCrashCuts cuts power before and after every recorded
// metadata transaction event. Recovery must yield one complete committed
// attribute state, pass the independent volume checker and leave no orphan.
func TestSetAttributesCrashCuts(t *testing.T) {
	device := newCrashDevice(crashBase(t))
	fs := ok(mountScratch(device, testClock()))
	makeChange := func(change AttributeChange) crashOp {
		return crashOp{name: "set attributes", run: func(fs *FS) error {
			return fs.SetAttributes(resolve(t, fs, "/hello.txt"), change)
		}}
	}
	access := Timestamp{Seconds: 1000, Nanos: 123456789}
	modify := Timestamp{Seconds: 2000, Nanos: 987654321}
	ops := []crashOp{
		makeChange(AttributeChange{SetMode: true, Mode: 0o6755}),
		makeChange(AttributeChange{SetAccess: true, Access: access, SetModify: true, Modify: modify}),
		makeChange(AttributeChange{SetUID: true, UID: 0x80000001, SetGID: true, GID: 0xfffffffe}),
		makeChange(AttributeChange{SetMode: true, Mode: 0o4750}),
		makeChange(AttributeChange{SetModify: true, Modify: Timestamp{Seconds: 3000}}),
		makeChange(AttributeChange{SetUID: true, UID: 0xfffffffd}),
	}
	run := &crashRun{device: device, ops: ops}
	run.manifests = append(run.manifests, attributeManifest(t, fs))
	run.ends = append(run.ends, len(device.events))
	run.synced = append(run.synced, len(device.events))
	for _, op := range ops {
		if err := op.run(fs); err != nil {
			t.Fatalf("%s: %v", op.name, err)
		}
		run.manifests = append(run.manifests, attributeManifest(t, fs))
		run.ends = append(run.ends, len(device.events))
		if err := fs.Sync(); err != nil {
			t.Fatal(err)
		}
		run.synced = append(run.synced, len(device.events))
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	random := rand.New(rand.NewSource(23))
	cuts := 0
	for point := 0; point <= len(device.events); point++ {
		image := device.imageAt(point, random)
		recovered, reopened := recoverAt(t, image)
		manifest := attributeManifest(t, reopened)
		if !run.allowed(point)[manifest] {
			t.Fatalf("cut at event %d recovered metadata no committed prefix has:\n%s", point, manifest)
		}
		if err := verifyVolume(recovered); err != nil {
			t.Fatalf("cut at event %d: %v", point, err)
		}
		if len(reopened.orphans) != 0 || reopened.sb.LastOrphan != 0 {
			t.Fatalf("cut at event %d left orphans %v", point, reopened.orphans)
		}
		cuts++
	}
	if cuts < 2 {
		t.Fatalf("only %d crash cuts", cuts)
	}
	t.Logf("%d events, %d failure cuts recovered", len(device.events), cuts)
}
