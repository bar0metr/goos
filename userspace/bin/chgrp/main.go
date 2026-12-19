//go:build goos_userspace

// Command chgrp changes descriptive Unix group ownership through the separately
// authorized metadata-admin VFS path.
package main

import (
	"goos/kernel/clock"
	"goos/kernel/handle"
	"goos/kernel/ipc"
	"goos/kernel/kcall"
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	"goos/userspace/commands"
	"goos/userspace/identityproto"
	"goos/userspace/runtime/sys"
	"goos/userspace/startup"
	"goos/userspace/utility"
)

var manifest = commands.Manifest{
	Usage:   "chgrp GROUP FILE...",
	Summary: "change stored Unix group",
	Options: "GROUP is a strict decimal uint32 value or identity group name; group ownership does not grant authority",
	MinArgs: 2,
	MaxArgs: commands.Unbounded,
	Grants:  commands.GrantVFS | commands.GrantIdentityLookup | commands.GrantMetadataAdmin,
}

//export userspaceMain
func userspaceMain() { utility.Run(manifest, run) }

func main() {}

func run(data startup.Data) {
	group, _ := data.Arg(1)
	lookup, _ := data.Handle("lookup")
	change := ramfs.MetadataChange{Mask: ramfs.MetadataGID, GID: groupID(group, handle.ID(lookup))}
	for index := 2; index <= data.ArgCount(); index++ {
		path := utility.Path(data, index)
		reply, received := utility.CallVFS(vfs.MetadataRequest(path, 0, change))
		utility.Check(reply, received, path, true)
	}
}

func groupID(value []byte, lookup handle.ID) uint32 {
	if id, ok := numeric(value); ok {
		return id
	}
	if lookup == 0 {
		utility.Fail(nil, "identity service unavailable")
	}
	reply := exchange(lookup, identityproto.Request{Opcode: identityproto.LookupGetGroup, Name: value})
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
	return reply.Records[0].GID
}

func exchange(channel handle.ID, request identityproto.Request) identityproto.Reply {
	const correlation = uint64(1)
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
