//go:build goos_userspace

// Command xattr reads and writes extended attributes. The values are opaque
// bytes; an ACL or security attribute grants no native authority.
package main

import (
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	"goos/userspace/commands"
	"goos/userspace/shell"
	"goos/userspace/startup"
	"goos/userspace/utility"
)

var manifest = commands.Manifest{
	Usage:   "xattr get|list|set|remove ...",
	Summary: "read and write extended attributes",
	Options: "get [-h] [-e] NAME FILE; list [-h] FILE...; set [-h] [-c|-r] [-e] NAME VALUE FILE...; remove [-h] NAME FILE...; -h no-follow, -c create, -r replace, -e hex",
	MinArgs: 2,
	MaxArgs: commands.Unbounded,
	Grants:  commands.GrantVFS | commands.GrantXattrAdmin,
}

//export userspaceMain
func userspaceMain() { utility.Run(manifest, run) }

func main() {}

var (
	dataBuffer [ramfs.MaxXattrValue]byte
	hexBuffer  [2048]byte
)

func run(data startup.Data) {
	count := data.ArgCount()
	args := make([][]byte, 0, count)
	for index := 1; index <= count; index++ {
		argument, _ := data.Arg(index)
		args = append(args, argument)
	}
	invocation, valid := parseArgs(args)
	if !valid {
		utility.Usage()
	}
	switch invocation.command {
	case commandGet:
		runGet(data, invocation)
	case commandList:
		runList(data, invocation)
	case commandSet:
		runSet(data, invocation)
	case commandRemove:
		runRemove(data, invocation)
	}
}

func check(path []byte, status vfs.Status, mutation bool) {
	if status == vfs.StatusOK {
		return
	}
	if status == vfs.StatusNoAttr {
		utility.Fail(path, "no such attribute")
	}
	if status == vfs.StatusPeerDied {
		utility.Fail(path, "filesystem service unavailable")
	}
	utility.Fail(path, shell.VFSReason(status, mutation))
}

func attributeName(argument []byte) []byte {
	if !ramfs.ValidXattrName(argument) {
		utility.Fail(nil, "invalid attribute name")
	}
	return argument
}

func runGet(data startup.Data, invocation invocation) {
	name := attributeName(invocation.positional[0])
	path := utility.Resolve(data, invocation.positional[1])
	required, status := utility.GetXattr(path, invocation.noFollow, name, dataBuffer[:])
	check(path, status, false)
	if required < 0 || required > len(dataBuffer) {
		utility.Fail(path, "invalid attribute length")
	}
	if !invocation.hex {
		utility.Write(dataBuffer[:required])
		return
	}
	for offset := 0; offset < required; {
		chunk := required - offset
		if chunk > len(hexBuffer)/2 {
			chunk = len(hexBuffer) / 2
		}
		size := encodeHex(dataBuffer[offset:offset+chunk], hexBuffer[:])
		utility.Write(hexBuffer[:size])
		offset += chunk
	}
	utility.Write([]byte{'\n'})
}

func runList(data startup.Data, invocation invocation) {
	for _, argument := range invocation.positional {
		path := utility.Resolve(data, argument)
		required, status := utility.ListXattr(path, invocation.noFollow, dataBuffer[:])
		check(path, status, false)
		if required < 0 || required > len(dataBuffer) {
			utility.Fail(path, "invalid attribute list length")
		}
		if required != 0 {
			utility.Write(dataBuffer[:required])
		}
	}
}

func runSet(data startup.Data, invocation invocation) {
	name := attributeName(invocation.positional[0])
	argument := invocation.positional[1]
	value := argument
	if invocation.hex {
		size, ok := decodeHex(argument, dataBuffer[:])
		if !ok {
			utility.Fail(nil, "invalid hex value")
		}
		value = dataBuffer[:size]
	}
	if len(value) > ramfs.MaxXattrValue {
		utility.Fail(nil, "attribute value too large")
	}
	var flags ramfs.XattrFlags
	if invocation.create {
		flags = ramfs.XattrCreate
	} else if invocation.replace {
		flags = ramfs.XattrReplace
	}
	for _, pathArgument := range invocation.positional[2:] {
		path := utility.Resolve(data, pathArgument)
		check(path, utility.SetXattr(path, invocation.noFollow, name, value, flags), true)
	}
}

func runRemove(data startup.Data, invocation invocation) {
	name := attributeName(invocation.positional[0])
	for _, pathArgument := range invocation.positional[1:] {
		path := utility.Resolve(data, pathArgument)
		check(path, utility.RemoveXattr(path, invocation.noFollow, name), true)
	}
}
