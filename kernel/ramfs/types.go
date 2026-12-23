package ramfs

import "goos/internal/limits"

// The types below are the node-ID backend contract every filesystem the VFS
// mounts speaks, RAMFS and the FAT32 service alike.

// MaxName is the native name limit (ADR 0110).
const MaxName = limits.NameMax

// MaxVolumeName bounds the optional human-readable filesystem label carried
// across native protocols.
const MaxVolumeName = 64

// FilesystemType is a stable native filesystem identity, not an on-disk magic
// value.
type FilesystemType uint8

const (
	FilesystemRAMFS FilesystemType = iota + 1
	FilesystemSystemImage
	FilesystemFAT32
	FilesystemExt4
	LastFilesystemType = FilesystemExt4
)

// FilesystemInfo describes one mounted backend. CapacityAvailable separates a
// backend with no capacity model from an empty filesystem.
type FilesystemInfo struct {
	Type              FilesystemType
	TotalBytes        uint64
	FreeBytes         uint64
	AvailableBytes    uint64
	ReadOnly          bool
	CapacityAvailable bool
	VolumeName        [MaxVolumeName]byte
	VolumeNameSize    uint8
}

func (info FilesystemInfo) Valid() bool {
	if info.Type == 0 {
		return info.TotalBytes == 0 && info.FreeBytes == 0 && info.AvailableBytes == 0 &&
			!info.ReadOnly && !info.CapacityAvailable && info.VolumeNameSize == 0
	}
	if info.Type < FilesystemRAMFS || info.Type > LastFilesystemType || info.VolumeNameSize > MaxVolumeName {
		return false
	}
	if !info.CapacityAvailable {
		return info.TotalBytes == 0 && info.FreeBytes == 0 && info.AvailableBytes == 0
	}
	return info.FreeBytes <= info.TotalBytes && info.AvailableBytes <= info.FreeBytes
}

func (info *FilesystemInfo) SetVolumeName(name []byte) bool {
	if info == nil || len(name) > MaxVolumeName {
		return false
	}
	for index := range info.VolumeName {
		info.VolumeName[index] = 0
	}
	copy(info.VolumeName[:], name)
	info.VolumeNameSize = uint8(len(name))
	return true
}

func (info FilesystemInfo) Name() []byte { return info.VolumeName[:info.VolumeNameSize] }

type Status uint8

const (
	StatusOK Status = iota
	StatusInvalidArgument
	StatusNotFound
	StatusAlreadyExists
	StatusNotDirectory
	StatusIsDirectory
	StatusNotEmpty
	StatusResourceExhausted
	// StatusPermissionDenied is what a read-only backend answers to a
	// mutation, so an immutable mount is distinguishable from a bad request.
	StatusPermissionDenied
	// StatusIOError is a backend that could not be reached or did not answer
	// usably: a filesystem served by another process that has died, stalled
	// past its deadline, or sent a malformed reply (ADR 0096). Nothing in the
	// kernel produces it.
	StatusIOError
	// StatusNoSpace is a backend whose storage is full: no free cluster or
	// directory slot is left for the request.
	StatusNoSpace
	// StatusCorrupt is on-disk metadata that fails validation: a cluster
	// chain that loops, leaves the data area, or ends before the file does.
	StatusCorrupt
	// StatusTimeout is a backend served by another process that did not
	// answer within its deadline; StatusPeerDied one whose process has gone.
	// Both used to be reported as StatusIOError (GoOS 0.1.3 §12).
	StatusTimeout
	StatusPeerDied
	// StatusUnsupported is an operation or an on-disk feature the backend
	// does not implement.
	StatusUnsupported
	// StatusNoAttr is a node that has no extended attribute of the requested
	// name.
	StatusNoAttr
	// LastStatus is the highest status a backend may report; decoders refuse
	// anything above it.
	LastStatus = StatusNoAttr
)

type Kind uint8

const (
	KindFile Kind = iota + 1
	KindDirectory
	// KindSymlink is a symbolic link. Its target is a path the VFS resolves
	// under the caller's own authority; no backend follows one (ADR 0223).
	KindSymlink
	// KindSpecial is a device node, FIFO or socket that a filesystem stores.
	// GoOS lists and describes it but opens nothing through it.
	KindSpecial
	LastKind = KindSpecial
)

// MaxLinkTarget is the longest symbolic-link target: a path without the
// terminating NUL Linux counts in PATH_MAX.
const MaxLinkTarget = limits.PathMax - 1

// The file-type bits of Unix.Mode, as Linux stores them.
const (
	ModeTypeMask  = 0xF000
	ModeFIFO      = 0x1000
	ModeCharacter = 0x2000
	ModeDirectory = 0x4000
	ModeBlock     = 0x6000
	ModeRegular   = 0x8000
	ModeSymlink   = 0xA000
	ModeSocket    = 0xC000

	// The special permission bits, in the low 12 bits Linux stores alongside
	// the type. GoOS stores and reports them but never grants authority or
	// executes set-id transitions from them (ADR 0234).
	ModeSetUID = 0o4000
	ModeSetGID = 0o2000
	ModeSticky = 0o1000
	// ModePermissions is the mask of the low 12 permission and special bits.
	ModePermissions = 0o7777
)

// CreateContext is the resolved creation metadata a backend receives for one
// created object: the requested mode's low 12 bits and the owning UID and
// primary GID. The VFS derives UID and GID from the trusted session identity;
// an identity-free system session passes zero for both, which a backend that
// stores Unix metadata writes verbatim and a backend without one (FAT32,
// RAMFS) ignores. Only trusted backend IPC carries it; ordinary client wire
// never accepts UID or GID.
type CreateContext struct {
	Mode uint16
	UID  uint32
	GID  uint32
}

// Valid reports whether the mode's permission bits are the only bits set and
// UID and GID are within range. Any uint32 is a representable owner, so UID
// and GID always validate; the mode must not carry file-type bits.
func (create CreateContext) Valid() bool {
	return create.Mode&^ModePermissions == 0
}

// Unix is the POSIX metadata a filesystem keeps for a node: the mode with its
// type bits, ownership, link count, inode number and generation, allocated
// blocks, access and change times, and the device number of a device node
// in Linux's 32-bit encoding. It
// describes what the filesystem stores and grants nothing: GoOS authority is
// capabilities and VFS rights, never these numbers (ADR 0223). A filesystem
// without such a model leaves Available false and every field zero.
type Unix struct {
	Mode       uint16
	UID        uint32
	GID        uint32
	Links      uint32
	Generation uint32
	Device     uint32
	// Inode is the filesystem's own inode number, which Linux reports as
	// st_ino. The node ID stays the VFS identity: for ext4 it adds the
	// generation, so a reused inode number never reaches a new file.
	Inode uint64
	// Blocks is the storage the inode holds in 512-byte units, as Linux
	// reports st_blocks: less than the size for a sparse file, more for one
	// with preallocated or metadata blocks.
	Blocks    uint64
	Accessed  Timestamp
	Changed   Timestamp
	Available bool
}

// Valid reports whether the metadata is absent and zero, or present with type
// bits that agree with kind.
func (unix Unix) Valid(kind Kind) bool {
	if !unix.Available {
		return unix == Unix{}
	}
	if !unix.Accessed.Valid() || !unix.Changed.Valid() {
		return false
	}
	device := false
	switch unix.Mode & ModeTypeMask {
	case ModeRegular:
		if kind != KindFile {
			return false
		}
	case ModeDirectory:
		if kind != KindDirectory {
			return false
		}
	case ModeSymlink:
		if kind != KindSymlink {
			return false
		}
	case ModeCharacter, ModeBlock:
		device = true
		fallthrough
	case ModeFIFO, ModeSocket:
		if kind != KindSpecial {
			return false
		}
	default:
		return false
	}
	return device || unix.Device == 0
}

type NodeID uint64

// Timestamp is a native UTC timestamp. Available distinguishes a missing
// filesystem field from the Unix epoch; unavailable timestamps must be zero.
type Timestamp struct {
	Seconds     int64
	Nanoseconds uint32
	Available   bool
}

// MetadataMask names fields changed by a SetMetadata call. A zero mask is an
// explicit no-op; selected zero values remain distinct from omitted fields.
type MetadataMask uint16

const (
	MetadataMode MetadataMask = 1 << iota
	MetadataUID
	MetadataGID
	MetadataAccessed
	MetadataModified
	MetadataReadOnly
	metadataMask = MetadataMode | MetadataUID | MetadataGID | MetadataAccessed | MetadataModified | MetadataReadOnly
)

// MetadataChange is one whole metadata update. Mode contains only the low
// twelve permission and special bits; a filesystem always preserves the file
// type. ReadOnly retains the native attribute operation for backends that
// implement it.
type MetadataChange struct {
	Mask     MetadataMask
	Mode     uint16
	UID      uint32
	GID      uint32
	Accessed Timestamp
	Modified Timestamp
	ReadOnly bool
}

// Valid reports whether the mask and its selected values are canonical.
func (change MetadataChange) Valid() bool {
	return change.Mask&^metadataMask == 0 &&
		(change.Mask&MetadataMode != 0 || change.Mode == 0) && change.Mode&^ModePermissions == 0 &&
		(change.Mask&MetadataUID != 0 || change.UID == 0) &&
		(change.Mask&MetadataGID != 0 || change.GID == 0) &&
		validChangedTimestamp(change.Mask&MetadataAccessed != 0, change.Accessed) &&
		validChangedTimestamp(change.Mask&MetadataModified != 0, change.Modified) &&
		(change.Mask&MetadataReadOnly != 0 || !change.ReadOnly) &&
		change.Mask&(MetadataMode|MetadataReadOnly) != MetadataMode|MetadataReadOnly
}

func validChangedTimestamp(selected bool, stamp Timestamp) bool {
	return selected && stamp.Available && stamp.Valid() || !selected && stamp == (Timestamp{})
}

// Extended attribute bounds, matching Linux's XATTR_NAME_MAX, XATTR_SIZE_MAX
// and XATTR_LIST_MAX. A value and a name list each fit one 64 KiB buffer.
const (
	MaxXattrName  = 255
	MaxXattrValue = 1 << 16
	MaxXattrList  = 1 << 16
)

// XattrFlags are the create and replace constraints of setting one extended
// attribute. Zero creates or replaces; either alone requires the attribute
// to be absent or present. Both together is a supported flag value whose
// outcome follows Linux/ext4 semantics (existing refuses with AlreadyExists,
// missing with NoAttr); only bits outside this mask are invalid.
type XattrFlags uint8

const (
	XattrCreate XattrFlags = 1 << iota
	XattrReplace
	xattrFlagsMask = XattrCreate | XattrReplace
)

// Valid reports whether flags are a supported explicit constraint.
func (flags XattrFlags) Valid() bool {
	return flags&^xattrFlagsMask == 0
}

// ValidXattrName reports whether name is a full extended attribute name a
// request may address: one to MaxXattrName bytes without NUL. The namespace
// policy is the VFS's; a backend or codec checks only this bound.
func ValidXattrName(name []byte) bool {
	if len(name) == 0 || len(name) > MaxXattrName {
		return false
	}
	for _, value := range name {
		if value == 0 {
			return false
		}
	}
	return true
}

func (stamp Timestamp) Valid() bool {
	return stamp.Available && stamp.Nanoseconds < 1_000_000_000 ||
		!stamp.Available && stamp.Seconds == 0 && stamp.Nanoseconds == 0
}

// Attributes are stable native object properties, not raw filesystem bits.
type Attributes uint8

const (
	AttrDirectory Attributes = 1 << iota
	AttrReadOnly
	AttrHidden
	AttrSystem
	AttrArchive
	LastAttribute = AttrArchive
)

type Stat struct {
	ID                  NodeID
	Kind                Kind
	Size                uint64
	Created             Timestamp
	Modified            Timestamp
	Attributes          Attributes
	AttributesAvailable bool
	// MountID is assigned by VFS. Backends and the filesystem-service wire
	// protocol leave it zero because it describes namespace placement.
	MountID uint64
	Unix    Unix
}

func (stat Stat) Valid() bool {
	return stat.Kind >= KindFile && stat.Kind <= LastKind && stat.Created.Valid() && stat.Modified.Valid() &&
		stat.Attributes <= (LastAttribute*2-1) && (stat.AttributesAvailable || stat.Attributes == 0) && stat.Unix.Valid(stat.Kind)
}

type Entry struct {
	Stat Stat
	Name [MaxName]byte
	Size uint16
}

// Name is the allocation-free representation used at filesystem boundaries.
// Its fields are private so every value accepted by a backend is valid.
type Name struct {
	data [MaxName]byte
	size uint16
}

func (name Name) CopyTo(target []byte) int {
	if !name.valid() || len(target) < int(name.size) {
		return 0
	}
	return copy(target, name.data[:name.size])
}

func MakeName(value []byte) (Name, bool) {
	var name Name
	if !validName(value) {
		return name, false
	}
	copy(name.data[:], value)
	name.size = uint16(len(value))
	return name, true
}

// ValidLinkTarget accepts a symbolic-link target: one to MaxLinkTarget bytes
// without NUL. A target is a path, absolute or relative, and is not checked
// further here; the VFS resolves it under the caller's authority.
func ValidLinkTarget(target []byte) bool {
	if len(target) == 0 || len(target) > MaxLinkTarget {
		return false
	}
	for _, value := range target {
		if value == 0 {
			return false
		}
	}
	return true
}

func validName(name []byte) bool {
	if len(name) == 0 || len(name) > MaxName || (len(name) == 1 && name[0] == '.') || (len(name) == 2 && name[0] == '.' && name[1] == '.') {
		return false
	}
	for _, value := range name {
		if value == 0 || value == '/' {
			return false
		}
	}
	return true
}

func (name Name) valid() bool {
	return name.size != 0 && name.size <= MaxName
}
