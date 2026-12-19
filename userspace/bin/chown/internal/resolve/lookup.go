//go:build goos_userspace

package resolve

import (
	"goos/kernel/clock"
	"goos/kernel/handle"
	"goos/kernel/ipc"
	"goos/kernel/kcall"
	"goos/userspace/identityproto"
	"goos/userspace/runtime/sys"
	"goos/userspace/utility"
)

const correlation = uint64(1)

// ID returns a numeric value directly, or resolves an account/group name on
// the lookup-only endpoint. Numeric values therefore remain usable while the
// identity database is unavailable.
func ID(value []byte, group bool, lookup handle.ID) uint32 {
	if id, ok := Numeric(value); ok {
		return id
	}
	if lookup == 0 {
		utility.Fail(nil, "identity service unavailable")
	}
	opcode := identityproto.LookupGetAccount
	if group {
		opcode = identityproto.LookupGetGroup
	}
	reply := exchange(lookup, identityproto.Request{Opcode: opcode, Name: value})
	if reply.Result != identityproto.ResultOK || len(reply.Records) != 1 {
		switch reply.Result {
		case identityproto.ResultNotFound:
			utility.Fail(value, "no such identity")
		case identityproto.ResultUnavailable:
			utility.Fail(nil, "identity store unavailable")
		case identityproto.ResultUnprovisioned:
			utility.Fail(nil, "identity store unprovisioned")
		default:
			utility.Fail(nil, "identity lookup failed")
		}
	}
	if group {
		return reply.Records[0].GID
	}
	return reply.Records[0].UID
}

func exchange(channel handle.ID, request identityproto.Request) identityproto.Reply {
	var message ipc.Message
	if !identityproto.EncodeRequest(&request, correlation, &message) {
		utility.Fail(nil, "invalid identity request")
	}
	var wire [ipc.WireMaxSize]byte
	size, ok := ipc.EncodeFrom(&message, wire[:])
	if !ok || sys.IPCSend(channel, wire[:size]) != kcall.StatusOK {
		utility.Fail(nil, "identity service unavailable")
	}
	deadline := now() + 30*clock.TicksPerSecond
	for now() < deadline {
		status := sys.IPCReceive(channel, wire[:])
		if status == ipc.StatusResourceExhausted {
			var interests [kcall.WaitAnyMaxObjects]sys.Interest
			sys.WaitAny(&interests, 0, 1)
			continue
		}
		if status != ipc.StatusOK || !ipc.DecodeBuffer(wire[:], &message) {
			utility.Fail(nil, "identity service unavailable")
		}
		var reply identityproto.Reply
		if !identityproto.DecodeReply(&message, correlation, request.Opcode, &reply) {
			utility.Fail(nil, "invalid identity reply")
		}
		return reply
	}
	utility.Fail(nil, "identity service timeout")
	return identityproto.Reply{}
}

func now() uint64 {
	ticks, _ := sys.ClockRead()
	return ticks
}
