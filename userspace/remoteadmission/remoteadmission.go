// Package remoteadmission holds the host-testable remote admission state
// machine: the bounded one-use record a handshake probe issues, the principal
// a committed identity snapshot resolves to, and the ordered consume-resolve-
// commit-install transition that binds a principal exactly once.
package remoteadmission

import (
	"goos/userspace/identity"
	"goos/userspace/identityproto"
	"goos/userspace/remoteapi"
	"goos/userspace/remotepolicy"
)

// Principal is the trusted immutable principal bound at admission. It is
// separate from any grant: a UID, GID, group, or name never widens a VFS scope
// or an administrative grant.
type Principal struct {
	AccountID  uint64
	Epoch      [16]byte
	Revision   uint64
	UID        uint32
	GID        uint32
	Groups     [identity.MaxSupplementaryGroups]uint32
	GroupCount uint8
	Home       [identity.MaxHome]byte
	HomeLen    uint8
	Name       [identity.MaxName]byte
	NameLen    uint8
}

// Record is the bounded one-use admission record an allowed handshake probe
// issues. The signed OperationAuthenticate must present its token, name and
// key; the state machine consumes it exactly once.
type Record struct {
	Valid    bool
	Token    uint64
	Worker   uint64
	Owner    uint64
	Policy   uint64
	Username [remoteapi.MaxUsername]byte
	UserSize uint8
	Key      [32]byte
	Epoch    [16]byte
	Account  uint64
}

// Resolve validates a committed identity record against the epoch and account
// the probe observed and returns the principal candidate. A disabled, missing,
// recreated, corrupt or malformed account fails closed, and a worker-supplied
// name or AccountID never chooses the grant: the whole decision is re-derived
// from the identity database at admission.
func Resolve(record identityproto.Record, pendingEpoch [16]byte, pendingAccount uint64) (Principal, remoteapi.Result) {
	// The probed record must still be the same identity in the same database
	// epoch; a changed epoch or AccountID means deletion and recreation, which
	// fails the outstanding admission even if the same key was re-added.
	if record.Epoch != pendingEpoch || record.AccountID != pendingAccount {
		return Principal{}, remoteapi.ResultPermissionDenied
	}
	if record.Kind != identityproto.RecordAccount || !record.Enabled || record.AccountID == 0 ||
		record.UID == 0 || record.GID == 0 || len(record.Name) == 0 || len(record.Home) == 0 ||
		len(record.Name) > identity.MaxName || len(record.Home) > identity.MaxHome ||
		len(record.Groups) > identity.MaxSupplementaryGroups ||
		!remotepolicy.ValidSFTPRoot(string(record.Home)) {
		return Principal{}, remoteapi.ResultPermissionDenied
	}
	principal := Principal{
		AccountID:  record.AccountID,
		Epoch:      record.Epoch,
		Revision:   record.Revision,
		UID:        record.UID,
		GID:        record.GID,
		GroupCount: uint8(len(record.Groups)),
	}
	copy(principal.Groups[:], record.Groups)
	principal.HomeLen = uint8(copy(principal.Home[:], record.Home))
	principal.NameLen = uint8(copy(principal.Name[:], record.Name))
	return principal, remoteapi.ResultOK
}

// Admit consumes the outstanding record exactly once, resolves the candidate
// against the epoch and account the record carried, commits through registry,
// and installs the principal only after a successful commit. A mismatched
// token, name or key also clears the record: an uncertain admission never
// leaves a reusable authorization behind. The returned bool reports whether
// the principal was installed.
func Admit(record *Record, resolve func(epoch [16]byte, account uint64) (Principal, remoteapi.Result), registry func() remoteapi.Result, token uint64, username []byte, key [32]byte) (Principal, remoteapi.Result, bool) {
	pending := *record
	*record = Record{}
	if !pending.Valid || token == 0 || token != pending.Token || key != pending.Key || int(pending.UserSize) != len(username) {
		return Principal{}, remoteapi.ResultPermissionDenied, false
	}
	for index := 0; index < len(username); index++ {
		if username[index] != pending.Username[index] {
			return Principal{}, remoteapi.ResultPermissionDenied, false
		}
	}
	principal, result := resolve(pending.Epoch, pending.Account)
	if result != remoteapi.ResultOK {
		return Principal{}, result, false
	}
	if result := registry(); result != remoteapi.ResultOK {
		return Principal{}, result, false
	}
	return principal, remoteapi.ResultOK, true
}
