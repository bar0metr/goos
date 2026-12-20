package vfs

import (
	"goos/kernel/handle"
	"goos/kernel/ipc"
	"strings"
	"testing"
)

func TestAuthoritySessionControlRoundTrip(t *testing.T) {
	authority := Authority{Confined: true, MetadataAdmin: true}
	authority.Grants[0], authority.Grants[3] = Read|Write, Read
	message, ok := AddSessionWithAuthorityRequest(7, authority, 9)
	if !ok {
		t.Fatal("encode")
	}
	endpoint, decoded, identity, ok := DecodeAddSessionAuthority(message)
	if !ok || endpoint != 7 || decoded != authority || identity != (SessionIdentity{}) {
		t.Fatalf("decode: %d %+v %+v %v", endpoint, decoded, identity, ok)
	}
	if _, ok := DecodeAddSession(message); ok {
		t.Fatal("legacy decoder discarded authority")
	}
	if _, ok := DecodeRequest(message); ok {
		t.Fatal("session accepted privileged control")
	}
	mutations := []func(*ipc.Message){
		func(m *ipc.Message) { m.Version-- },
		func(m *ipc.Message) { m.Kind = ipc.KindNotification },
		func(m *ipc.Message) { m.Correlation = 0 },
		func(m *ipc.Message) { m.HandleCount = 0 },
		func(m *ipc.Message) { m.Handles[0] = 0 },
		func(m *ipc.Message) { m.PayloadSize-- },
		func(m *ipc.Message) { m.Payload[1] = 1 << 7 },
		func(m *ipc.Message) { m.Payload[2] = byte(Write << 1) },
	}
	old := message
	old.Version--
	if _, _, _, ok := DecodeAddSessionAuthority(old); ok {
		t.Fatal("accepted old GVFSCTL1 version")
	}
	for index, mutate := range mutations {
		corrupt := message
		mutate(&corrupt)
		if _, _, _, ok := DecodeAddSessionAuthority(corrupt); ok {
			t.Fatalf("accepted corruption %d", index)
		}
	}
	legacy, _ := AddSessionRequest(8, 10)
	if endpoint, decoded, identity, ok := DecodeAddSessionAuthority(legacy); !ok || endpoint != 8 || decoded != (Authority{}) || identity != (SessionIdentity{}) {
		t.Fatal("legacy default")
	}
}

func TestIdentitySessionControlRoundTrip(t *testing.T) {
	authority := Authority{Confined: true}
	authority.Grants[0] = Read | Write
	identity := SessionIdentity{AccountID: 7, UID: 1000, PrimaryGID: 1000}
	copy(identity.Epoch[:], []byte("epoch0123456789"))
	message, ok := AddIdentitySessionRequest(7, authority, identity, 9)
	if !ok {
		t.Fatal("encode")
	}
	endpoint, decoded, got, ok := DecodeAddSessionAuthority(message)
	if !ok || endpoint != 7 || decoded != authority || got != identity {
		t.Fatalf("decode: %d %+v %+v %v", endpoint, decoded, got, ok)
	}
	corrupt := message
	corrupt.PayloadSize--
	if _, _, _, ok := DecodeAddSessionAuthority(corrupt); ok {
		t.Fatal("accepted truncated identity")
	}
	for _, field := range []int{8, 12} {
		corrupt = message
		offset := int(message.PayloadSize) - sessionIdentitySize + field
		for i := 0; i < 4; i++ {
			corrupt.Payload[offset+i] = 0xff
		}
		if _, _, _, ok := DecodeAddSessionAuthority(corrupt); ok {
			t.Fatalf("accepted reserved Unix ID at offset %d", field)
		}
	}
}

func TestSetIdentityRejectsRebind(t *testing.T) {
	namespace := &Namespace{}
	identity := SessionIdentity{AccountID: 7, UID: 1000, PrimaryGID: 1000}
	copy(identity.Epoch[:], []byte("epoch0123456789"))
	if status := namespace.SetIdentity(Owner(1), identity); status != StatusOK {
		t.Fatalf("first set = %v, want OK", status)
	}
	// Setting the same identity again is idempotent.
	if status := namespace.SetIdentity(Owner(1), identity); status != StatusOK {
		t.Fatalf("idempotent set = %v, want OK", status)
	}
	// A different principal on the same live owner is refused, and the
	// original identity is unchanged.
	other := identity
	other.UID = 1001
	if status := namespace.SetIdentity(Owner(1), other); status != StatusPermissionDenied {
		t.Fatalf("rebind = %v, want PermissionDenied", status)
	}
	if got := namespace.Identity(Owner(1)); got != identity {
		t.Fatalf("identity after refusal = %+v, want %+v", got, identity)
	}
	// A fresh owner gets a fresh identity.
	if status := namespace.SetIdentity(Owner(2), other); status != StatusOK {
		t.Fatalf("second owner = %v, want OK", status)
	}
	if got := namespace.Identity(Owner(2)); got != other {
		t.Fatalf("second identity = %+v, want %+v", got, other)
	}
}

func TestScopeControlRoundTripAndValidation(t *testing.T) {
	paths := []string{"/state/security/ssh", "/" + strings.Repeat("x", 300)}
	for _, path := range paths {
		object := handle.ID(0)
		if len(path) > ipc.MaxPayload-scopeControlHeader {
			object = 12
		}
		message, ok := InstallScopeRequest(2, []byte(path), true, Read|Write, object, 1)
		if !ok {
			t.Fatal("encode")
		}
		request, ok := DecodeInstallScope(&message)
		if !ok || request.Slot != 2 || !request.Subtree || request.Denied != Read|Write {
			t.Fatal("decode")
		}
		if request.Attached {
			var copied [MaxPath]byte
			if request.TakePath([]byte(path)[:len(path)-1], &copied) {
				t.Fatal("short attached path")
			}
			if !request.TakePath([]byte(path), &copied) {
				t.Fatal("attached path")
			}
			if request.TakePath(append([]byte{0}, []byte(path)[1:]...), &copied) {
				t.Fatal("accepted nul")
			}
			request.TakePath([]byte(path), &copied)
		}
		if string(request.Path) != path {
			t.Fatal("path changed")
		}
		if _, ok := DecodeRequest(message); ok {
			t.Fatal("session accepted install control")
		}
		mutations := []func(*ipc.Message){
			func(m *ipc.Message) { m.Version-- }, func(m *ipc.Message) { m.Correlation = 0 },
			func(m *ipc.Message) { m.Kind = ipc.KindReply }, func(m *ipc.Message) { m.Payload[1] = MaxScopes },
			func(m *ipc.Message) { m.Payload[2] = 2 }, func(m *ipc.Message) { m.Payload[3] = byte(Write << 1) },
			func(m *ipc.Message) { m.PayloadSize-- }, func(m *ipc.Message) { m.HandleCount++ },
			func(m *ipc.Message) { m.Payload[4], m.Payload[5] = 0, 0 },
		}
		for index, mutate := range mutations {
			corrupt := message
			mutate(&corrupt)
			if _, ok := DecodeInstallScope(&corrupt); ok {
				t.Fatalf("accepted corruption %d", index)
			}
		}
	}
	for _, path := range []string{"", "relative", "/bad\x00name", "/" + strings.Repeat("x", MaxPath)} {
		if _, ok := InstallScopeRequest(0, []byte(path), false, Read, 0, 1); ok {
			t.Fatalf("accepted path %q", path)
		}
	}
	if _, ok := InstallScopeRequest(0, []byte("/short"), false, Read, 3, 1); ok {
		t.Fatal("unnecessary attached object")
	}
	if _, ok := InstallScopeRequest(MaxScopes, []byte("/short"), false, Read, 0, 1); ok {
		t.Fatal("invalid slot")
	}
}
