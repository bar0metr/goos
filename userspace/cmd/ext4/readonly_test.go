package main

import (
	"goos/userspace/fsproto"
	"testing"
)

func TestReadOnlyWhitelistIsOwnerSerialForXattr(t *testing.T) {
	// Only the four bounded read-only requests may run on a read worker.
	for _, operation := range []fsproto.Operation{
		fsproto.OperationStat, fsproto.OperationOpen, fsproto.OperationRead, fsproto.OperationFilesystemInfo,
	} {
		if !readOnly(operation) {
			t.Fatalf("operation %d left the read-only owner path", operation)
		}
	}
	// Extended attribute operations are owner-serialized, including reads and
	// lists: they never enter the read-worker path.
	for _, operation := range []fsproto.Operation{
		fsproto.OperationGetXattr, fsproto.OperationListXattr, fsproto.OperationSetXattr, fsproto.OperationRemoveXattr,
	} {
		if readOnly(operation) {
			t.Fatalf("xattr operation %d admitted to the read pool", operation)
		}
	}
	// Mutations and the remaining operations also stay on the owner.
	for _, operation := range []fsproto.Operation{
		fsproto.OperationWrite, fsproto.OperationCreate, fsproto.OperationMkdir,
		fsproto.OperationReadDir, fsproto.OperationReadDirBatch, fsproto.OperationRename, fsproto.OperationUnlink,
		fsproto.OperationTruncate, fsproto.OperationFlush, fsproto.OperationMount, fsproto.OperationSetMetadata,
		fsproto.OperationLink, fsproto.OperationSymlink, fsproto.OperationReadLink, fsproto.OperationUnmount,
	} {
		if readOnly(operation) {
			t.Fatalf("operation %d admitted to the read pool", operation)
		}
	}
}
