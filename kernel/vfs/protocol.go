package vfs

import (
	"encoding/binary"
	"goos/internal/limits"
	"goos/kernel/ipc"
	"goos/kernel/ramfs"
)

const (
	ProtocolID = uint64(0x47564631)
	// Version 3 adds the no-space and corrupt statuses (ADR 0102); version 4
	// adds the bulk operations (ADR 0107); version 5 carries paths of up to
	// PathMax bytes and names of up to NameMax, the long ones in an attached
	// object, and gives a rename's target a field of its own (ADR 0110);
	// version 6 adds the timeout, peer-died, and unsupported statuses; version
	// 7 widens returned-name lengths for the 1024-byte native name limit;
	// version 8 adds immutable executable preparation and page reads; version
	// 9 adds fixed-width timestamps, native attributes and mount identity;
	// version 10 adds filesystem capacity and bounded mount enumeration;
	// version 11 adds whole-file replacement (ADR 0129); version 12 lets a
	// stat with no path name an open file by its handle (ADR 0141); version
	// 13 returns a node's identity with a stat or a directory entry
	// (ADR 0142); version 14 adds batched directory listing (ADR 0208);
	// version 15 adds symbolic and hard links, the no-follow flag, the loop
	// and cross-device statuses, and Unix metadata in a stat reply
	// (ADR 0223); version 16 makes open/create/truncate intent one serialized
	// VFS operation; version 17 adds the requested creation mode to open,
	// create, and mkdir requests (ADR 0234). Version 18 carries an explicit
	// mask-based Unix metadata change record; version 19 gives a nonempty
	// metadata Path with a nonzero Handle relative meaning under that open
	// directory (ADR 0235). Version 20 adds extended attribute get, list, set
	// and remove, with a second attachment for the value or its buffer.
	ProtocolVersion = uint16(20)
	protocolHeader  = 48
	// MaxProtocolData is the most write data one inline request carries.
	MaxProtocolData = ipc.MaxPayload - protocolHeader
	replyHeader     = 104
	MaxReplyData    = ipc.MaxPayload - replyHeader
	// MaxInlineName is the longest name a reply carries in the message.
	MaxInlineName = ipc.MaxPayload - replyHeader
	// MaxDirBatch is the most bytes of records one listing reply returns.
	MaxDirBatch = ramfs.MaxDirBatch

	// flagPathsAttached marks a request whose path and target are in the
	// attached object, one after the other, instead of in the message.
	flagPathsAttached = 1
	// flagNameReturn lets a directory listing return a name too long for the
	// message in the attached object, at its start.
	flagNameReturn          = 2
	flagOpenCreate          = uint32(1 << 8)
	flagOpenExclusive       = uint32(1 << 9)
	flagOpenTruncate        = uint32(1 << 10)
	flagOpenDirectory       = uint32(1 << 11)
	flagOpenTrailingSlash   = uint32(1 << 12)
	flagOpenDirectoryHandle = uint32(1 << 13)
	flagOpenMask            = flagOpenCreate | flagOpenExclusive | flagOpenTruncate | flagOpenDirectory | flagOpenTrailingSlash | flagOpenDirectoryHandle
	// flagMode marks a request whose creation Mode field is authoritative. A
	// request without it uses the documented default mode (ADR 0234).
	flagMode = uint32(1 << 2)
	// flagXattrData marks a request whose second attachment carries the
	// extended attribute value or the buffer for it. The path attachment, when
	// present, is always first.
	flagXattrData = uint32(1 << 3)
	// flagNameAttached marks a reply whose name is in the attached object.
	flagNameAttached = 1
	// replyBatchEnd marks a directory batch that reached the listing's end.
	replyBatchEnd = 8
	replyMetadata = 7
)

type Operation uint8

const (
	OperationOpen Operation = iota + 1
	OperationClose
	OperationRead
	OperationWrite
	OperationSeek
	OperationCreate
	OperationMkdir
	OperationReadDir
	OperationRename
	OperationUnlink
	OperationStat
	OperationTruncate
	// OperationReadInto reads Size bytes from the file's position into the
	// memory object attached to the request, at byte Offset of it; the
	// reply's Size is how many it read (ADR 0107). OperationWriteFrom writes
	// them from the object. OperationFillExecutable reads the file from its
	// position into the attached executable object until the object seals,
	// Size bytes, so a launcher never handles the program's bytes itself.
	OperationReadInto
	OperationWriteFrom
	OperationFillExecutable
	// OperationPrepareExecutable pins an open file against mutation and reads
	// its first Size bytes into an attached header object.
	// OperationReadExecutable reads Size bytes at Offset without changing the
	// open file's position and uses the VFS/kernel transport slot.
	OperationPrepareExecutable
	OperationReadExecutable
	OperationFilesystemInfo
	OperationReadMount
	// OperationReplace moves the regular file Path onto Target, removing the
	// file Target named in the same step, or renames it when there was none.
	OperationReplace
	// OperationSetMetadata applies the fixed metadata record in Data to Path,
	// to the open file Handle when Path is empty, or to relative Path below
	// the open directory Handle when both are present.
	OperationSetMetadata
	// OperationSync makes the open file Handle durable, or, with no handle,
	// the file or directory Path. Only the filesystem that holds the object
	// is asked; one without a durability operation answers
	// StatusUnsupported (ADR 0223).
	OperationSync
	// OperationReadDirBatch lists Path from Offset into the object the request
	// attaches with NameReturn, at its start. The reply's Size is the bytes of
	// records, BatchCount the records, Cursor where to continue, and BatchEnd
	// whether the listing ended; an empty directory answers StatusOK with no
	// records. Records use the format of ramfs.DirRecord. A nonzero Size asks
	// for at most that many bytes of records, or one longest record if more.
	OperationReadDirBatch
	// OperationReadLink returns the target of the symbolic link Path as the
	// reply's name, in the object the request attaches with NameReturn when
	// it is too long for the message.
	OperationReadLink
	// OperationSymlink makes Path a symbolic link whose target is Target.
	OperationSymlink
	// OperationLink gives the existing object Path the further name Target
	// in the same filesystem.
	OperationLink
	// OperationGetXattr reads the extended attribute Target of Path, the open
	// file Handle when Path is empty, or relative Path below Handle. Size is
	// the capacity of the attached value buffer; the reply's Size is the
	// attribute value's full length.
	OperationGetXattr
	// OperationListXattr lists the NUL-terminated full names of Path, Handle
	// or relative Path below Handle. Size is the capacity of the attached
	// buffer; the reply's Size is the list's full length.
	OperationListXattr
	// OperationSetXattr sets Target on Path, Handle or relative Path below
	// Handle to the Size bytes of the attached value buffer under XattrFlags.
	OperationSetXattr
	// OperationRemoveXattr removes Target from Path, Handle or relative Path
	// below Handle.
	OperationRemoveXattr
	lastOperation = OperationRemoveXattr
)

// NoFollow, in the Rights of an open, a stat, a create, a link, a metadata
// change or an extended attribute request, leaves a symbolic link that Path
// ends in unfollowed: an open then fails with StatusLoop, a stat describes
// the link, a create finds the name taken, a link names the link itself, a
// metadata change applies to the link and an xattr request names the link.
const NoFollow Rights = 1 << 7

// Valid reports whether the operation exists in this protocol version.
func (operation Operation) Valid() bool {
	return operation >= OperationOpen && operation <= lastOperation
}

// listsNames reports whether a request of this operation may attach an object
// for the VFS to write listed names to.
func (operation Operation) listsNames() bool {
	return operation == OperationReadDir || operation == OperationReadMount || operation == OperationReadDirBatch || operation == OperationReadLink
}

const metadataChangeSize = 40

// MetadataRequest applies change to path, to the open file handle when path
// is empty, or to a relative name below the open directory handle when both
// are present.
func MetadataRequest(path []byte, handle Handle, change ramfs.MetadataChange) Request {
	record := make([]byte, metadataChangeSize)
	binary.LittleEndian.PutUint16(record[0:], uint16(change.Mask))
	binary.LittleEndian.PutUint16(record[2:], change.Mode)
	binary.LittleEndian.PutUint32(record[4:], change.UID)
	binary.LittleEndian.PutUint32(record[8:], change.GID)
	binary.LittleEndian.PutUint64(record[12:], uint64(change.Accessed.Seconds))
	binary.LittleEndian.PutUint32(record[20:], change.Accessed.Nanoseconds)
	binary.LittleEndian.PutUint64(record[24:], uint64(change.Modified.Seconds))
	binary.LittleEndian.PutUint32(record[32:], change.Modified.Nanoseconds)
	if change.ReadOnly {
		record[36] = 1
	}
	return Request{Operation: OperationSetMetadata, Path: path, Handle: handle, Data: record}
}

// MetadataChangeOf decodes what an OperationSetMetadata request changes.
func MetadataChangeOf(request Request) (ramfs.MetadataChange, bool) {
	var change ramfs.MetadataChange
	if request.Operation != OperationSetMetadata || len(request.Data) != metadataChangeSize || request.Rights&^NoFollow != 0 ||
		request.Offset != 0 || request.Size != 0 || request.Data[36] > 1 || request.Data[37] != 0 || request.Data[38] != 0 || request.Data[39] != 0 {
		return change, false
	}
	change.Mask = ramfs.MetadataMask(binary.LittleEndian.Uint16(request.Data[0:]))
	change.Mode = binary.LittleEndian.Uint16(request.Data[2:])
	change.UID = binary.LittleEndian.Uint32(request.Data[4:])
	change.GID = binary.LittleEndian.Uint32(request.Data[8:])
	change.Accessed = ramfs.Timestamp{Seconds: int64(binary.LittleEndian.Uint64(request.Data[12:])), Nanoseconds: binary.LittleEndian.Uint32(request.Data[20:]), Available: change.Mask&ramfs.MetadataAccessed != 0}
	change.Modified = ramfs.Timestamp{Seconds: int64(binary.LittleEndian.Uint64(request.Data[24:])), Nanoseconds: binary.LittleEndian.Uint32(request.Data[32:]), Available: change.Mask&ramfs.MetadataModified != 0}
	change.ReadOnly = request.Data[36] != 0
	return change, change.Valid()
}

// MetadataOwnership reports whether request changes either descriptive owner
// field. The request must already have passed MetadataChangeOf.
func MetadataOwnership(request Request) bool {
	return ramfs.MetadataMask(binary.LittleEndian.Uint16(request.Data[0:]))&(ramfs.MetadataUID|ramfs.MetadataGID) != 0
}

// describesNode reports whether a reply to the operation carries a node's
// identity where an open reply carries a handle.
func (operation Operation) describesNode() bool {
	return operation == OperationStat || operation == OperationReadDir
}

// Bulk reports whether an operation moves its data through an attached object
// and so carries exactly one handle.
func (operation Operation) Bulk() bool {
	return operation == OperationReadInto || operation == OperationWriteFrom || operation == OperationFillExecutable || operation == OperationPrepareExecutable
}

// Request is one client call. Path names what it acts on, Target where a
// rename moves it, and Data is a write's bytes.
//
// A path or target too long for the message travels in an attached memory
// object instead (PathsAttached); the receiver copies it out of the object
// with TakePaths before using it. NameReturn attaches an object a listing may
// write a long name or a directory batch to.
type Request struct {
	Operation     Operation
	Rights        Rights
	OpenFlags     OpenFlags
	Handle        Handle
	Offset        uint64
	Size          uint32
	Path          []byte
	Target        []byte
	Data          []byte
	PathsAttached bool
	NameReturn    bool
	MountID       MountID
	// Mode is the requested creation permission bits for open, create, and
	// mkdir. ModeSet reports that Mode is authoritative; when false the
	// receiver uses the documented default mode (ADR 0234).
	Mode    uint16
	ModeSet bool
	// XattrFlags are the create/replace flags of OperationSetXattr.
	XattrFlags ramfs.XattrFlags
	// XattrData reports that the request attaches a memory object carrying an
	// extended attribute value or receiving its value or name list. It is
	// true exactly when an xattr request's Size is nonzero.
	XattrData  bool
	pathSize   int
	targetSize int
}

// Reply answers a request. A listed name too long for the message is in the
// object the request attached, and AttachedName is its length.
type Reply struct {
	Operation Operation
	Status    Status
	Kind      ramfs.Kind
	Handle    Handle
	// Node identifies what a stat or a directory entry describes: equal for
	// two answers about one file of a mount, and different for two files.
	// It travels in the field an open reply uses for its handle.
	Node         uint64
	Size         uint64
	Cursor       uint32
	Name         []byte
	Data         []byte
	AttachedName uint16
	Created      ramfs.Timestamp
	Modified     ramfs.Timestamp
	Attributes   ramfs.Attributes
	// AttributesAvailable distinguishes a filesystem with no attribute model
	// from one whose native attribute set is empty.
	AttributesAvailable bool
	MountID             MountID
	Filesystem          ramfs.FilesystemInfo
	// BatchCount and BatchEnd describe a directory batch.
	BatchCount uint16
	BatchEnd   bool
	// Unix is the POSIX metadata a stat found, carried in the data area of
	// the reply when the filesystem keeps it.
	Unix ramfs.Unix
}

// FitsInline reports whether a request's path, target, and data fit in one
// message.
func FitsInline(request Request) bool {
	return protocolHeader+len(request.Path)+len(request.Target)+len(request.Data) <= ipc.MaxPayload
}

// AttachedPaths returns the lengths of the path and target a request carries
// in its attached object.
func (request Request) AttachedPaths() (int, int) { return request.pathSize, request.targetSize }

// TakePaths copies the path and target a request carries in object into
// path and target, which the request then names. The object is shared with
// the client, so the copy is what is checked and used.
func (request *Request) TakePaths(object []byte, path, target *[limits.PathMax]byte) bool {
	if !request.PathsAttached || request.pathSize+request.targetSize > len(object) {
		return false
	}
	request.Path = path[:copy(path[:request.pathSize], object)]
	request.Target = target[:copy(target[:request.targetSize], object[request.pathSize:])]
	return true
}

func EncodeReply(reply Reply, correlation uint64) (ipc.Message, bool) {
	nameSize := len(reply.Name)
	if reply.AttachedName != 0 {
		nameSize = int(reply.AttachedName)
	}
	maxName := replyNameLimit(reply.Operation)
	identity := uint64(reply.Handle)
	if reply.Operation.describesNode() {
		identity = reply.Node
	} else if reply.Node != 0 {
		return ipc.Message{}, false
	}
	dataSize := len(reply.Data)
	if reply.Unix.Available {
		if reply.Operation != OperationStat || len(reply.Data) != 0 || !reply.Unix.Valid(reply.Kind) {
			return ipc.Message{}, false
		}
		dataSize = ramfs.UnixRecordSize
	} else if reply.Unix != (ramfs.Unix{}) {
		return ipc.Message{}, false
	}
	if reply.Operation < OperationOpen || reply.Operation > lastOperation || correlation == 0 ||
		reply.Operation.describesNode() && reply.Handle != 0 || reply.Status > lastStatus || len(reply.Name) > MaxInlineName || nameSize > maxName || len(reply.Data) > MaxReplyData ||
		replyHeader+len(reply.Name)+len(reply.Data) > ipc.MaxPayload || reply.AttachedName != 0 && (len(reply.Name) != 0 || int(reply.AttachedName) <= MaxInlineName) ||
		!reply.Created.Valid() || !reply.Modified.Valid() || reply.Attributes > (ramfs.LastAttribute*2-1) || !reply.AttributesAvailable && reply.Attributes != 0 || !reply.Filesystem.Valid() ||
		reply.Status == StatusOK && (reply.Operation == OperationFilesystemInfo || reply.Operation == OperationReadMount) && reply.Filesystem.Type == 0 ||
		reply.Operation != OperationReadDirBatch && (reply.BatchCount != 0 || reply.BatchEnd) || reply.Operation == OperationReadDirBatch && reply.Size > MaxDirBatch ||
		reply.Kind > ramfs.LastKind || !validXattrReplyOperation(reply.Operation, reply.Size, reply.Data, reply.Name) {
		return ipc.Message{}, false
	}
	message := ipc.Message{ProtocolID: ProtocolID, Version: ProtocolVersion, Kind: ipc.KindReply, Correlation: correlation,
		PayloadSize: uint16(replyHeader + len(reply.Name) + dataSize)}
	message.Payload[0] = byte(reply.Operation)
	message.Payload[1] = byte(reply.Status)
	message.Payload[2] = byte(reply.Kind)
	binary.LittleEndian.PutUint16(message.Payload[3:], uint16(nameSize))
	binary.LittleEndian.PutUint16(message.Payload[5:], uint16(dataSize))
	if reply.AttachedName != 0 {
		message.Payload[7] = flagNameAttached
	}
	binary.LittleEndian.PutUint64(message.Payload[8:], identity)
	binary.LittleEndian.PutUint64(message.Payload[16:], reply.Size)
	binary.LittleEndian.PutUint32(message.Payload[24:], reply.Cursor)
	binary.LittleEndian.PutUint16(message.Payload[28:], reply.BatchCount)
	binary.LittleEndian.PutUint64(message.Payload[32:], uint64(reply.Created.Seconds))
	binary.LittleEndian.PutUint64(message.Payload[40:], uint64(reply.Modified.Seconds))
	binary.LittleEndian.PutUint32(message.Payload[48:], reply.Created.Nanoseconds)
	binary.LittleEndian.PutUint32(message.Payload[52:], reply.Modified.Nanoseconds)
	message.Payload[56] = byte(reply.Attributes)
	if reply.Created.Available {
		message.Payload[57] |= 1
	}
	if reply.Modified.Available {
		message.Payload[57] |= 2
	}
	if reply.AttributesAvailable {
		message.Payload[57] |= 4
	}
	if reply.BatchEnd {
		message.Payload[57] |= replyBatchEnd
	}
	binary.LittleEndian.PutUint64(message.Payload[64:], uint64(reply.MountID))
	binary.LittleEndian.PutUint64(message.Payload[72:], reply.Filesystem.TotalBytes)
	binary.LittleEndian.PutUint64(message.Payload[80:], reply.Filesystem.FreeBytes)
	binary.LittleEndian.PutUint64(message.Payload[88:], reply.Filesystem.AvailableBytes)
	message.Payload[96] = byte(reply.Filesystem.Type)
	if reply.Filesystem.ReadOnly {
		message.Payload[97] |= 1
	}
	if reply.Filesystem.CapacityAvailable {
		message.Payload[97] |= 2
	}
	copy(message.Payload[replyHeader:], reply.Name)
	if reply.Unix.Available {
		ramfs.EncodeUnix(message.Payload[replyHeader+len(reply.Name):], &reply.Unix)
	} else {
		copy(message.Payload[replyHeader+len(reply.Name):], reply.Data)
	}
	return message, true
}

// replyNameLimit is the longest name a reply to operation may return.
func replyNameLimit(operation Operation) int {
	switch operation {
	case OperationReadMount:
		return limits.PathMax
	case OperationFilesystemInfo:
		return ramfs.MaxVolumeName
	case OperationReadLink:
		return ramfs.MaxLinkTarget
	}
	return ramfs.MaxName
}

func DecodeReply(message ipc.Message) (Reply, bool) {
	return DecodeReplyFrom(&message)
}

// DecodeReplyFrom validates a message without copying it. Kernel fault paths
// use the pointer form so reply slices refer to fixed storage rather than a
// heap-escaped parameter copy.
func DecodeReplyFrom(message *ipc.Message) (Reply, bool) {
	if message == nil {
		return Reply{}, false
	}
	if message.ProtocolID != ProtocolID || message.Version != ProtocolVersion || message.Kind != ipc.KindReply ||
		message.Correlation == 0 || message.PayloadSize < replyHeader {
		return Reply{}, false
	}
	operation := Operation(message.Payload[0])
	status := Status(message.Payload[1])
	kind := ramfs.Kind(message.Payload[2])
	nameSize := int(binary.LittleEndian.Uint16(message.Payload[3:]))
	dataSize := int(binary.LittleEndian.Uint16(message.Payload[5:]))
	attached := message.Payload[7] == flagNameAttached
	inlineName := nameSize
	if attached {
		inlineName = 0
	}
	maxName := replyNameLimit(operation)
	if operation < OperationOpen || operation > lastOperation || status > lastStatus ||
		kind > ramfs.LastKind || inlineName > MaxInlineName || dataSize > MaxReplyData ||
		nameSize > maxName || message.Payload[7]&^flagNameAttached != 0 || message.Payload[57]&^byte(replyMetadata|replyBatchEnd) != 0 || operation != OperationReadDirBatch && (message.Payload[57]&replyBatchEnd != 0 || binary.LittleEndian.Uint16(message.Payload[28:]) != 0) || binary.LittleEndian.Uint16(message.Payload[58:]) != 0 || binary.LittleEndian.Uint32(message.Payload[60:]) != 0 ||
		message.Payload[97]&^byte(3) != 0 || binary.LittleEndian.Uint16(message.Payload[98:]) != 0 || binary.LittleEndian.Uint32(message.Payload[100:]) != 0 || attached && nameSize <= MaxInlineName || replyHeader+inlineName+dataSize != int(message.PayloadSize) {
		return Reply{}, false
	}
	metadata := message.Payload[57]
	reply := Reply{Operation: operation, Status: status, Kind: kind,
		Handle: Handle(binary.LittleEndian.Uint64(message.Payload[8:])),
		Size:   binary.LittleEndian.Uint64(message.Payload[16:]), Cursor: binary.LittleEndian.Uint32(message.Payload[24:]),
		MountID:    MountID(binary.LittleEndian.Uint64(message.Payload[64:])),
		Created:    ramfs.Timestamp{Seconds: int64(binary.LittleEndian.Uint64(message.Payload[32:])), Nanoseconds: binary.LittleEndian.Uint32(message.Payload[48:]), Available: metadata&1 != 0},
		Modified:   ramfs.Timestamp{Seconds: int64(binary.LittleEndian.Uint64(message.Payload[40:])), Nanoseconds: binary.LittleEndian.Uint32(message.Payload[52:]), Available: metadata&2 != 0},
		Attributes: ramfs.Attributes(message.Payload[56]), AttributesAvailable: metadata&4 != 0,
		BatchCount: binary.LittleEndian.Uint16(message.Payload[28:]), BatchEnd: metadata&replyBatchEnd != 0,
		Filesystem: ramfs.FilesystemInfo{Type: ramfs.FilesystemType(message.Payload[96]), TotalBytes: binary.LittleEndian.Uint64(message.Payload[72:]), FreeBytes: binary.LittleEndian.Uint64(message.Payload[80:]), AvailableBytes: binary.LittleEndian.Uint64(message.Payload[88:]), ReadOnly: message.Payload[97]&1 != 0, CapacityAvailable: message.Payload[97]&2 != 0},
		Name:       message.Payload[replyHeader : replyHeader+inlineName],
		Data:       message.Payload[replyHeader+inlineName : replyHeader+inlineName+dataSize]}
	if attached {
		reply.AttachedName = uint16(nameSize)
	}
	if operation.describesNode() {
		reply.Node, reply.Handle = uint64(reply.Handle), 0
	}
	if operation == OperationStat && dataSize != 0 {
		unix, ok := ramfs.DecodeUnix(reply.Data, kind)
		if dataSize != ramfs.UnixRecordSize || !ok || !unix.Available {
			return Reply{}, false
		}
		reply.Unix, reply.Data = unix, nil
	}
	if reply.Operation == OperationFilesystemInfo && !reply.Filesystem.SetVolumeName(reply.Name) {
		return Reply{}, false
	}
	if !reply.Created.Valid() || !reply.Modified.Valid() || reply.Attributes > (ramfs.LastAttribute*2-1) || !reply.AttributesAvailable && reply.Attributes != 0 || !reply.Filesystem.Valid() ||
		reply.Status == StatusOK && (reply.Operation == OperationFilesystemInfo || reply.Operation == OperationReadMount) && reply.Filesystem.Type == 0 ||
		operation == OperationReadDirBatch && reply.Size > MaxDirBatch ||
		!validXattrReplyOperation(operation, reply.Size, reply.Data, reply.Name) {
		return Reply{}, false
	}
	return reply, true
}

// validXattrReplyOperation bounds the count an extended attribute reply
// reports. The value or name list travels in the attached buffer, never in
// the message.
func validXattrReplyOperation(operation Operation, size uint64, data []byte, name []byte) bool {
	switch operation {
	case OperationGetXattr, OperationListXattr:
		return size <= ramfs.MaxXattrValue && len(data) == 0 && len(name) == 0
	case OperationSetXattr, OperationRemoveXattr:
		return size == 0 && len(data) == 0 && len(name) == 0
	}
	return true
}

// EncodeRequest encodes a request. One whose paths do not fit the message
// must be marked PathsAttached, and the caller attaches the object holding
// them.
func EncodeRequest(request Request, correlation uint64) (ipc.Message, bool) {
	if request.Operation < OperationOpen || request.Operation > lastOperation || correlation == 0 ||
		len(request.Path) > limits.PathMax || len(request.Target) > limits.PathMax || len(request.Data) > MaxProtocolData ||
		request.NameReturn && !request.Operation.listsNames() || request.Operation == OperationReadDirBatch && !request.NameReturn || request.PathsAttached && request.Operation.Bulk() ||
		request.OpenFlags != 0 && request.Operation != OperationOpen || !request.OpenFlags.Valid() || request.OpenFlags&(OpenCreate|OpenDirectory) == OpenCreate|OpenDirectory ||
		request.Mode&^ramfs.ModePermissions != 0 || !request.ModeSet && request.Mode != 0 ||
		request.ModeSet && request.Operation != OperationOpen && request.Operation != OperationCreate && request.Operation != OperationMkdir {
		return ipc.Message{}, false
	}
	if request.Operation == OperationSetMetadata {
		if _, ok := MetadataChangeOf(request); !ok {
			return ipc.Message{}, false
		}
	}
	if !validXattrRequest(request) {
		return ipc.Message{}, false
	}
	inline := len(request.Path) + len(request.Target)
	flags := uint32(0)
	if request.PathsAttached {
		inline, flags = 0, flagPathsAttached
	}
	if request.NameReturn {
		flags |= flagNameReturn
	}
	if request.ModeSet {
		flags |= flagMode
	}
	if request.XattrData {
		flags |= flagXattrData
	}
	flags |= uint32(request.OpenFlags) << 8
	if protocolHeader+inline+len(request.Data) > ipc.MaxPayload {
		return ipc.Message{}, false
	}
	message := ipc.Message{ProtocolID: ProtocolID, Version: ProtocolVersion, Kind: ipc.KindRequest, Correlation: correlation, PayloadSize: uint16(protocolHeader + inline + len(request.Data))}
	message.Payload[0] = byte(request.Operation)
	message.Payload[1] = byte(request.Rights)
	binary.LittleEndian.PutUint16(message.Payload[2:], uint16(len(request.Path)))
	binary.LittleEndian.PutUint16(message.Payload[4:], uint16(len(request.Data)))
	binary.LittleEndian.PutUint16(message.Payload[6:], uint16(len(request.Target)))
	binary.LittleEndian.PutUint64(message.Payload[8:], uint64(request.Handle))
	binary.LittleEndian.PutUint64(message.Payload[16:], request.Offset)
	binary.LittleEndian.PutUint32(message.Payload[24:], request.Size)
	binary.LittleEndian.PutUint32(message.Payload[28:], flags)
	binary.LittleEndian.PutUint64(message.Payload[32:], uint64(request.MountID))
	binary.LittleEndian.PutUint16(message.Payload[40:], request.Mode)
	message.Payload[42] = byte(request.XattrFlags)
	offset := protocolHeader
	if !request.PathsAttached {
		offset += copy(message.Payload[offset:], request.Path)
		offset += copy(message.Payload[offset:], request.Target)
	}
	copy(message.Payload[offset:], request.Data)
	return message, true
}

// DecodeRequest validates a request. Its path, target, and data alias the
// message; a request whose paths are attached has neither until TakePaths.
func DecodeRequest(message ipc.Message) (Request, bool) {
	if message.ProtocolID != ProtocolID || message.Version != ProtocolVersion || message.Kind != ipc.KindRequest || message.Correlation == 0 || message.PayloadSize < protocolHeader {
		return Request{}, false
	}
	pathSize := int(binary.LittleEndian.Uint16(message.Payload[2:]))
	dataSize := int(binary.LittleEndian.Uint16(message.Payload[4:]))
	targetSize := int(binary.LittleEndian.Uint16(message.Payload[6:]))
	flags := binary.LittleEndian.Uint32(message.Payload[28:])
	attached := flags&flagPathsAttached != 0
	inline := pathSize + targetSize
	if attached {
		inline = 0
	}
	if flags&^(flagPathsAttached|flagNameReturn|flagOpenMask|flagMode|flagXattrData) != 0 || pathSize > limits.PathMax || targetSize > limits.PathMax || dataSize > MaxProtocolData ||
		message.Payload[43] != 0 || message.Payload[44] != 0 || message.Payload[45] != 0 || message.Payload[46] != 0 || message.Payload[47] != 0 ||
		protocolHeader+inline+dataSize != int(message.PayloadSize) || attached && protocolHeader+pathSize+targetSize+dataSize <= ipc.MaxPayload {
		return Request{}, false
	}
	operation := Operation(message.Payload[0])
	rights := Rights(message.Payload[1])
	openFlags := OpenFlags(flags >> 8)
	mode := binary.LittleEndian.Uint16(message.Payload[40:])
	if operation < OperationOpen || operation > lastOperation || rights&^allowedRights(operation) != 0 || flags&flagNameReturn != 0 && !operation.listsNames() || operation == OperationReadDirBatch && flags&flagNameReturn == 0 || attached && operation.Bulk() ||
		openFlags != 0 && operation != OperationOpen || !openFlags.Valid() || openFlags&(OpenCreate|OpenDirectory) == OpenCreate|OpenDirectory ||
		mode&^ramfs.ModePermissions != 0 || flags&flagMode == 0 && mode != 0 ||
		flags&flagMode != 0 && operation != OperationOpen && operation != OperationCreate && operation != OperationMkdir {
		return Request{}, false
	}
	request := Request{
		Operation:     operation,
		Rights:        rights,
		OpenFlags:     openFlags,
		Handle:        Handle(binary.LittleEndian.Uint64(message.Payload[8:])),
		Offset:        binary.LittleEndian.Uint64(message.Payload[16:]),
		Size:          binary.LittleEndian.Uint32(message.Payload[24:]),
		MountID:       MountID(binary.LittleEndian.Uint64(message.Payload[32:])),
		Mode:          mode,
		ModeSet:       flags&flagMode != 0,
		XattrFlags:    ramfs.XattrFlags(message.Payload[42]),
		XattrData:     flags&flagXattrData != 0,
		PathsAttached: attached,
		NameReturn:    flags&flagNameReturn != 0,
		pathSize:      pathSize,
		targetSize:    targetSize,
		Data:          message.Payload[protocolHeader+inline : protocolHeader+inline+dataSize],
	}
	if !attached {
		request.Path = message.Payload[protocolHeader : protocolHeader+pathSize]
		request.Target = message.Payload[protocolHeader+pathSize : protocolHeader+inline]
	}
	if request.Operation == OperationSetMetadata {
		if _, ok := MetadataChangeOf(request); !ok {
			return Request{}, false
		}
	}
	if attached && !validXattrShape(request) || !attached && !validXattrRequest(request) {
		return Request{}, false
	}
	return request, true
}

// allowedRights is what the Rights byte may hold: access rights, or the
// metadata flags of OperationSetMetadata.
func allowedRights(operation Operation) Rights {
	switch operation {
	case OperationSetMetadata:
		return NoFollow
	case OperationGetXattr, OperationListXattr, OperationSetXattr, OperationRemoveXattr:
		return NoFollow
	case OperationOpen, OperationStat, OperationLink, OperationCreate:
		return Read | Write | NoFollow
	}
	return Read | Write
}

// validXattrShape checks the xattr request fields that do not depend on
// attached paths: a capacity or value length in Size, flags only for Set, and
// the XattrData attachment exactly when Size is nonzero.
func validXattrShape(request Request) bool {
	switch request.Operation {
	case OperationGetXattr, OperationListXattr, OperationSetXattr, OperationRemoveXattr:
	default:
		return !request.XattrData && request.XattrFlags == 0
	}
	if request.Offset != 0 || request.MountID != 0 || len(request.Data) != 0 ||
		request.Size > ramfs.MaxXattrValue || request.XattrData != (request.Size != 0) ||
		request.Operation == OperationRemoveXattr && request.Size != 0 {
		return false
	}
	switch request.Operation {
	case OperationSetXattr:
		return request.XattrFlags.Valid()
	case OperationGetXattr, OperationListXattr, OperationRemoveXattr:
		return request.XattrFlags == 0
	}
	return true
}

// validXattrRequest checks the extended attribute fields and the full name in
// Target, which EncodeRequest has and a decoder has only after TakePaths.
func validXattrRequest(request Request) bool {
	if !validXattrShape(request) {
		return false
	}
	switch request.Operation {
	case OperationGetXattr, OperationListXattr, OperationSetXattr, OperationRemoveXattr:
	default:
		return true
	}
	if len(request.Path) == 0 && request.Handle == 0 {
		return false
	}
	if request.Operation == OperationListXattr {
		return len(request.Target) == 0
	}
	if !ramfs.ValidXattrName(request.Target) {
		return false
	}
	return true
}

// Valid reports whether a decoded request is well formed once its attached
// path and target have been taken from the attached object.
func (request Request) Valid() bool { return validXattrRequest(request) }

// AttachedCount is the number of memory objects a request attaches: the path
// or name-return object when present, and the extended attribute value buffer
// after it when present.
func (request Request) AttachedCount() int {
	count := 0
	if request.Operation.Bulk() || request.PathsAttached || request.NameReturn {
		count++
	}
	if request.XattrData {
		count++
	}
	return count
}

// Attaches reports whether a request carries at least one attached object.
func (request Request) Attaches() bool {
	return request.AttachedCount() != 0
}
