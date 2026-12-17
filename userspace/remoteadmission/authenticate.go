package remoteadmission

import (
	"goos/kernel/ipc"
	"goos/userspace/identityproto"
	supervisor "goos/userspace/init"
	"goos/userspace/remoteapi"
)

func inHandshake(registry *supervisor.RemoteRegistry, id, owner, generation uint64) bool {
	worker, status := registry.Snapshot(id, owner)
	return status == remoteapi.ResultOK && worker.State == supervisor.RemoteHandshake && worker.Policy == generation
}

// Probe replaces a handshake's outstanding token after an authoritative lookup.
func Probe(registry *supervisor.RemoteRegistry, id, owner, generation uint64, bound bool,
	pending *Record, tokens *uint64, request *remoteapi.Request,
	lookup func([]byte, [32]byte) (identityproto.Record, identityproto.Result)) remoteapi.Result {
	if bound {
		return remoteapi.ResultPermissionDenied
	}
	*pending = Record{}
	if !inHandshake(registry, id, owner, generation) || *tokens == ^uint64(0) {
		return remoteapi.ResultPermissionDenied
	}
	record, result := lookup(request.Username[:request.UserSize], request.Key)
	if result != identityproto.ResultOK {
		return remoteapi.ResultPermissionDenied
	}
	*tokens++
	*pending = Record{Valid: true, Token: *tokens, Worker: id, Owner: owner, Policy: generation,
		Username: request.Username, UserSize: request.UserSize, Key: request.Key, Epoch: record.Epoch, Account: record.AccountID}
	return remoteapi.ResultOK
}

// CheckOpen requires a bound principal before any execution mode can open.
func CheckOpen(registry *supervisor.RemoteRegistry, id, owner uint64, bound bool, mode remoteapi.ExecutionMode, geometry remoteapi.Geometry) remoteapi.Result {
	if !bound {
		return remoteapi.ResultPermissionDenied
	}
	return registry.CheckOpen(id, owner, mode, geometry)
}

// Authenticate commits the handshake and encodes its correlated reply. The
// caller must tear down the worker if encoding or delivery fails.
func Authenticate(registry *supervisor.RemoteRegistry, id, owner, generation uint64, limit int,
	pending *Record, principal *Principal, bound *bool, request *remoteapi.Request,
	resolve func(epoch [16]byte, account uint64) (Principal, remoteapi.Result), correlation uint64, reply *ipc.Message) bool {
	result := remoteapi.ResultPermissionDenied
	if !*bound {
		if !inHandshake(registry, id, owner, generation) || pending.Worker != id || pending.Owner != owner || pending.Policy != generation {
			*pending = Record{}
		} else {
			candidate, admitted, committed := Admit(pending, resolve, func() remoteapi.Result {
				return registry.Authenticate(id, owner, limit)
			}, request.Token, request.Username[:request.UserSize], request.Key)
			result = admitted
			if committed {
				*principal, *bound = candidate, true
			}
		}
	}
	return remoteapi.EncodeReply(&remoteapi.Reply{Operation: remoteapi.OperationAuthenticate, Result: result, Session: id}, nil, correlation, reply)
}
