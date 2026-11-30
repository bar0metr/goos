package remoteadmission

import (
	"testing"

	"goos/userspace/identityproto"
	"goos/userspace/remoteapi"
)

func validRecord() identityproto.Record {
	return identityproto.Record{
		Kind:      identityproto.RecordAccount,
		AccountID: 7,
		UID:       70000,
		GID:       80000,
		Enabled:   true,
		Epoch:     [16]byte{1, 2, 3},
		Revision:  9,
		Groups:    []uint32{81000, 81001},
		Name:      []byte("alice"),
		Home:      []byte("/home/alice"),
	}
}

func TestResolveRejectsEpochMismatch(t *testing.T) {
	record := validRecord()
	if _, result := Resolve(record, [16]byte{9}, record.AccountID); result != remoteapi.ResultPermissionDenied {
		t.Fatalf("epoch mismatch resolved, want PermissionDenied, got %v", result)
	}
}

func TestResolveRejectsAccountIDMismatch(t *testing.T) {
	record := validRecord()
	if _, result := Resolve(record, record.Epoch, record.AccountID+1); result != remoteapi.ResultPermissionDenied {
		t.Fatalf("account-id mismatch resolved, want PermissionDenied, got %v", result)
	}
}

func TestResolveRejectsDisabledAccount(t *testing.T) {
	record := validRecord()
	record.Enabled = false
	if _, result := Resolve(record, record.Epoch, record.AccountID); result != remoteapi.ResultPermissionDenied {
		t.Fatalf("disabled account resolved, want PermissionDenied, got %v", result)
	}
}

func TestResolveRejectsMalformedAccount(t *testing.T) {
	for name, mutate := range map[string]func(*identityproto.Record){
		"group-kind":        func(r *identityproto.Record) { r.Kind = identityproto.RecordGroup },
		"zero-account":      func(r *identityproto.Record) { r.AccountID = 0 },
		"zero-uid":          func(r *identityproto.Record) { r.UID = 0 },
		"zero-gid":          func(r *identityproto.Record) { r.GID = 0 },
		"empty-name":        func(r *identityproto.Record) { r.Name = nil },
		"empty-home":        func(r *identityproto.Record) { r.Home = nil },
		"home-not-sftp":     func(r *identityproto.Record) { r.Home = []byte("/etc/alice") },
		"home-outside-root": func(r *identityproto.Record) { r.Home = []byte("/home/alice/..") },
	} {
		record := validRecord()
		mutate(&record)
		if _, result := Resolve(record, record.Epoch, record.AccountID); result != remoteapi.ResultPermissionDenied {
			t.Fatalf("%s resolved, want PermissionDenied, got %v", name, result)
		}
	}
}

func TestResolveReturnsPrincipal(t *testing.T) {
	record := validRecord()
	principal, result := Resolve(record, record.Epoch, record.AccountID)
	if result != remoteapi.ResultOK {
		t.Fatalf("valid record rejected: %v", result)
	}
	if principal.AccountID != record.AccountID || principal.UID != record.UID || principal.GID != record.GID ||
		principal.Revision != record.Revision || principal.Epoch != record.Epoch ||
		principal.GroupCount != 2 || principal.HomeLen != uint8(len(record.Home)) || principal.NameLen != uint8(len(record.Name)) {
		t.Fatalf("principal mismatch: %+v", principal)
	}
	if principal.Groups[0] != 81000 || principal.Groups[1] != 81001 {
		t.Fatalf("supplementary groups not copied: %v", principal.Groups[:principal.GroupCount])
	}
	if string(principal.Home[:principal.HomeLen]) != "/home/alice" || string(principal.Name[:principal.NameLen]) != "alice" {
		t.Fatalf("home/name not copied: %q %q", principal.Home[:principal.HomeLen], principal.Name[:principal.NameLen])
	}
}

func testRecord() Record {
	return Record{Valid: true, Token: 0xabc, UserSize: 5, Key: [32]byte{1}, Epoch: [16]byte{1, 2, 3}, Account: 7}
}

func testUsername() []byte { return []byte("alice") }
func testKey() [32]byte    { return [32]byte{1} }

func okResolve(epoch [16]byte, account uint64) (Principal, remoteapi.Result) {
	return Principal{AccountID: 7, UID: 70000, GID: 80000}, remoteapi.ResultOK
}

func TestAdmitInstallsOnce(t *testing.T) {
	record := testRecord()
	copy(record.Username[:], testUsername())
	resolved := false
	registered := false
	principal, result, bound := Admit(&record, func(epoch [16]byte, account uint64) (Principal, remoteapi.Result) {
		resolved = true
		return okResolve(epoch, account)
	}, func() remoteapi.Result {
		registered = true
		return remoteapi.ResultOK
	}, record.Token, testUsername(), testKey())
	if !bound || result != remoteapi.ResultOK || principal.AccountID != 7 || !resolved || !registered {
		t.Fatalf("admission failed: bound=%v result=%v principal=%+v resolved=%v registered=%v", bound, result, principal, resolved, registered)
	}
	if record.Valid {
		t.Fatalf("record not consumed")
	}
}

func TestAdmitDuplicateAuthenticateDenied(t *testing.T) {
	record := testRecord()
	copy(record.Username[:], testUsername())
	_, _, bound := Admit(&record, okResolve, func() remoteapi.Result { return remoteapi.ResultOK }, record.Token, testUsername(), testKey())
	if !bound {
		t.Fatalf("first admission did not bind")
	}
	// The record is consumed: a second Authenticate with the same token fails.
	resolved := false
	_, result, bound := Admit(&record, func(epoch [16]byte, account uint64) (Principal, remoteapi.Result) {
		resolved = true
		return okResolve(epoch, account)
	}, func() remoteapi.Result { return remoteapi.ResultOK }, testRecord().Token, testUsername(), testKey())
	if bound || result != remoteapi.ResultPermissionDenied || resolved {
		t.Fatalf("duplicate admission not denied: bound=%v result=%v resolved=%v", bound, result, resolved)
	}
}

func TestAdmitRejectsMismatchAndClears(t *testing.T) {
	for name, mutate := range map[string]func(*Record, *[32]byte, *[]byte){
		"wrong-token": func(r *Record, k *[32]byte, u *[]byte) { r.Token++ },
		"wrong-key":   func(r *Record, k *[32]byte, u *[]byte) { (*k)[0]++ },
		"wrong-name":  func(r *Record, k *[32]byte, u *[]byte) { *u = []byte("bobby") },
	} {
		record := testRecord()
		copy(record.Username[:], testUsername())
		token := record.Token
		key := testKey()
		username := testUsername()
		mutate(&record, &key, &username)
		resolved := false
		_, result, bound := Admit(&record, func(epoch [16]byte, account uint64) (Principal, remoteapi.Result) {
			resolved = true
			return okResolve(epoch, account)
		}, func() remoteapi.Result { return remoteapi.ResultOK }, token, username, key)
		if bound || result != remoteapi.ResultPermissionDenied || resolved {
			t.Fatalf("%s not denied: bound=%v result=%v resolved=%v", name, bound, result, resolved)
		}
		if record.Valid {
			t.Fatalf("%s did not clear the record", name)
		}
	}
}

func TestAdmitRejectsZeroToken(t *testing.T) {
	record := testRecord()
	copy(record.Username[:], testUsername())
	_, result, bound := Admit(&record, okResolve, func() remoteapi.Result { return remoteapi.ResultOK }, 0, testUsername(), testKey())
	if bound || result != remoteapi.ResultPermissionDenied {
		t.Fatalf("zero token not denied: bound=%v result=%v", bound, result)
	}
}

func TestAdmitResolveFailureNotInstalled(t *testing.T) {
	record := testRecord()
	copy(record.Username[:], testUsername())
	_, result, bound := Admit(&record, func(epoch [16]byte, account uint64) (Principal, remoteapi.Result) {
		return Principal{}, remoteapi.ResultPermissionDenied
	}, func() remoteapi.Result { return remoteapi.ResultOK }, record.Token, testUsername(), testKey())
	if bound || result != remoteapi.ResultPermissionDenied {
		t.Fatalf("resolve failure installed: bound=%v result=%v", bound, result)
	}
}

func TestAdmitRegistryRejectionNotInstalled(t *testing.T) {
	record := testRecord()
	copy(record.Username[:], testUsername())
	resolved := false
	_, result, bound := Admit(&record, func(epoch [16]byte, account uint64) (Principal, remoteapi.Result) {
		resolved = true
		return okResolve(epoch, account)
	}, func() remoteapi.Result { return remoteapi.ResultLimit }, record.Token, testUsername(), testKey())
	if bound || result != remoteapi.ResultLimit || !resolved {
		t.Fatalf("registry rejection installed: bound=%v result=%v resolved=%v", bound, result, resolved)
	}
	if record.Valid {
		t.Fatalf("registry rejection left a reusable record")
	}
}

func TestAdmitRegistryCommitThenInstall(t *testing.T) {
	// The principal must be installed only after the registry commits: the
	// resolved candidate is held until the registry succeeds.
	record := testRecord()
	copy(record.Username[:], testUsername())
	principal, result, bound := Admit(&record, okResolve, func() remoteapi.Result { return remoteapi.ResultOK }, record.Token, testUsername(), testKey())
	if !bound || result != remoteapi.ResultOK || principal.AccountID != 7 {
		t.Fatalf("commit-then-install failed: bound=%v result=%v principal=%+v", bound, result, principal)
	}
}
