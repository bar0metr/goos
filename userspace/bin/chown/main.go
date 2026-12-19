//go:build goos_userspace

// Command chown changes descriptive Unix ownership through the separately
// authorized metadata-admin VFS path.
package main

import (
	"goos/kernel/handle"
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	"goos/userspace/bin/chown/internal/resolve"
	"goos/userspace/commands"
	"goos/userspace/startup"
	"goos/userspace/utility"
)

var manifest = commands.Manifest{
	Usage:   "chown OWNER[:GROUP] FILE...",
	Summary: "change stored Unix ownership",
	Options: "OWNER and GROUP are strict decimal uint32 values or identity names; ownership does not grant authority",
	MinArgs: 2,
	MaxArgs: commands.Unbounded,
	Grants:  commands.GrantVFS | commands.GrantIdentityLookup | commands.GrantMetadataAdmin,
}

//export userspaceMain
func userspaceMain() { utility.Run(manifest, run) }

func main() {}

func run(data startup.Data) {
	spec, _ := data.Arg(1)
	owner, group, ok := resolve.OwnerSpec(spec)
	if !ok {
		utility.Usage()
	}
	lookup, _ := data.Handle("lookup")
	change := ramfs.MetadataChange{Mask: ramfs.MetadataUID, UID: resolve.ID(owner, false, handle.ID(lookup))}
	if len(group) != 0 {
		change.Mask |= ramfs.MetadataGID
		change.GID = resolve.ID(group, true, handle.ID(lookup))
	}
	for index := 2; index <= data.ArgCount(); index++ {
		path := utility.Path(data, index)
		reply, received := utility.CallVFS(vfs.MetadataRequest(path, 0, change))
		utility.Check(reply, received, path, true)
	}
}
