package remoteadmission

import (
	"testing"

	"goos/kernel/ipc"
	"goos/userspace/identityproto"
	supervisor "goos/userspace/init"
	"goos/userspace/remoteapi"
)

func TestProbeLifetime(t *testing.T) {
	var registry supervisor.RemoteRegistry
	const owner, generation = 7, 9
	id, result := registry.Admit(owner, generation)
	if result != remoteapi.ResultOK {
		t.Fatal(result)
	}
	request := remoteapi.Request{UserSize: 5, Key: [32]byte{1}}
	copy(request.Username[:], "alice")
	var pending Record
	var tokens uint64 = ^uint64(0) - 2
	lookups := 0
	lookupResult := identityproto.ResultOK
	lookup := func(name []byte, key [32]byte) (identityproto.Record, identityproto.Result) {
		lookups++
		if string(name) != "alice" || key != request.Key {
			t.Fatal("probe looked up a different identity")
		}
		return identityproto.Record{Epoch: [16]byte{2}, AccountID: 42}, lookupResult
	}
	probe := func(bound bool, policy uint64) remoteapi.Result {
		return Probe(&registry, id, owner, policy, bound, &pending, &tokens, &request, lookup)
	}
	if probe(false, generation) != remoteapi.ResultOK || pending.Token != ^uint64(0)-1 || pending.Account != 42 || pending.Epoch != [16]byte{2} {
		t.Fatalf("initial probe: %+v", pending)
	}
	if probe(false, generation+1) != remoteapi.ResultPermissionDenied || pending != (Record{}) || lookups != 1 {
		t.Fatal("wrong generation retained state or performed lookup")
	}
	lookupResult = identityproto.ResultUnavailable
	if probe(false, generation) != remoteapi.ResultPermissionDenied || pending != (Record{}) || tokens != ^uint64(0)-1 {
		t.Fatal("unavailable lookup issued an admission")
	}
	lookupResult = identityproto.ResultOK
	if probe(false, generation) != remoteapi.ResultOK || pending.Token != ^uint64(0) {
		t.Fatal("last token was not issued")
	}
	if probe(false, generation) != remoteapi.ResultPermissionDenied || pending != (Record{}) || lookups != 3 || tokens != ^uint64(0) {
		t.Fatal("exhaustion did not fail before wrap")
	}
	// Use a non-exhausted counter to isolate the post-authentication guard.
	tokens = 0
	if registry.Authenticate(id, owner, 1) != remoteapi.ResultOK || probe(true, generation) != remoteapi.ResultPermissionDenied ||
		probe(false, generation) != remoteapi.ResultPermissionDenied || lookups != 3 || tokens != 0 {
		t.Fatal("authenticated worker obtained a new token")
	}
}

func TestCheckOpenRequiresPrincipalInEveryMode(t *testing.T) {
	var registry supervisor.RemoteRegistry
	id, result := registry.Admit(1, 1)
	if result != remoteapi.ResultOK || registry.Authenticate(id, 1, 1) != remoteapi.ResultOK {
		t.Fatal("could not establish authenticated registry state")
	}
	geometry, ok := remoteapi.MakeGeometry(80, 24, []byte("xterm"))
	if !ok {
		t.Fatal("invalid geometry fixture")
	}
	for _, mode := range []remoteapi.ExecutionMode{remoteapi.ModeTerminal, remoteapi.ModeExec, remoteapi.ModeSFTP} {
		var requested remoteapi.Geometry
		if mode == remoteapi.ModeTerminal {
			requested = geometry
		}
		if got := CheckOpen(&registry, id, 1, true, mode, requested); got != remoteapi.ResultOK {
			t.Fatalf("bound mode %d: %v", mode, got)
		}
		if got := CheckOpen(&registry, id, 1, false, mode, requested); got != remoteapi.ResultPermissionDenied {
			t.Fatalf("unbound mode %d: %v", mode, got)
		}
	}
}

func TestAuthenticateDispatchReply(t *testing.T) {
	for _, tc := range []struct {
		name string
		want remoteapi.Result
	}{
		{"committed", remoteapi.ResultOK},
		{"registry limit", remoteapi.ResultLimit},
		{"stale generation", remoteapi.ResultPermissionDenied},
		{"wrong worker", remoteapi.ResultPermissionDenied},
		{"wrong pending owner", remoteapi.ResultPermissionDenied},
		{"wrong registry owner", remoteapi.ResultPermissionDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registry supervisor.RemoteRegistry
			const owner, generation, correlation = 7, 9, 15
			if tc.want == remoteapi.ResultLimit {
				other, result := registry.Admit(6, generation)
				if result != remoteapi.ResultOK || registry.Authenticate(other, 6, 1) != remoteapi.ResultOK {
					t.Fatal("could not occupy session capacity")
				}
			}
			id, result := registry.Admit(owner, generation)
			if result != remoteapi.ResultOK {
				t.Fatal(result)
			}
			pending := Record{Valid: true, Token: 12, Worker: id, Owner: owner, Policy: generation, UserSize: 5, Key: [32]byte{1}}
			copy(pending.Username[:], "alice")
			request := remoteapi.Request{Operation: remoteapi.OperationAuthenticate, Token: pending.Token, UserSize: pending.UserSize, Username: pending.Username, Key: pending.Key}
			if tc.name == "stale generation" {
				pending.Policy--
			}
			if tc.name == "wrong worker" {
				pending.Worker++
			}
			if tc.name == "wrong pending owner" {
				pending.Owner++
			}
			caller := uint64(owner)
			if tc.name == "wrong registry owner" {
				caller++
			}
			var principal Principal
			var bound bool
			candidate := Principal{AccountID: 42, UID: 70000, GID: 80000}
			lookups := 0
			resolve := func([16]byte, uint64) (Principal, remoteapi.Result) {
				lookups++
				return candidate, remoteapi.ResultOK
			}
			call := func(want remoteapi.Result) {
				t.Helper()
				var wire ipc.Message
				var reply remoteapi.Reply
				if !Authenticate(&registry, id, caller, generation, 1, &pending, &principal, &bound, &request, resolve, correlation, &wire) ||
					!remoteapi.DecodeReply(&wire, correlation, request.Operation, &reply) || reply.Session != id || reply.Result != want {
					t.Fatalf("reply = %+v, want session %d result %v", reply, id, want)
				}
			}
			call(tc.want)
			if pending != (Record{}) {
				t.Fatal("pending admission survived")
			}
			if tc.want == remoteapi.ResultOK {
				if !bound || principal != candidate || lookups != 1 || registry.CheckOpen(id, owner, remoteapi.ModeExec, remoteapi.Geometry{}) != remoteapi.ResultOK {
					t.Fatal("successful reply did not commit the session and install its principal")
				}
				call(remoteapi.ResultPermissionDenied)
				if !bound || principal != candidate || lookups != 1 {
					t.Fatal("duplicate authentication disturbed the installed principal")
				}
			} else if bound || principal != (Principal{}) || (tc.want == remoteapi.ResultPermissionDenied && lookups != 0) {
				t.Fatal("rejected admission installed or revalidated a principal")
			}
		})
	}
}
