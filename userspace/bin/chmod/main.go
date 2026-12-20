//go:build goos_userspace

// Command chmod changes stored permission and special mode bits. Mode bits are
// descriptive metadata; they do not grant native authority.
package main

import (
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	"goos/userspace/commands"
	"goos/userspace/startup"
	"goos/userspace/utility"
)

var manifest = commands.Manifest{
	Usage:   "chmod MODE FILE...",
	Summary: "change stored Unix mode bits",
	Options: "MODE is exactly three or four octal digits; mode does not grant filesystem authority",
	MinArgs: 2,
	MaxArgs: commands.Unbounded,
	Grants:  commands.GrantVFS,
}

//export userspaceMain
func userspaceMain() { utility.Run(manifest, run) }

func main() {}

func run(data startup.Data) {
	text, _ := data.Arg(1)
	mode, ok := parseMode(text)
	if !ok {
		utility.Usage()
	}
	change := ramfs.MetadataChange{Mask: ramfs.MetadataMode, Mode: mode}
	for index := 2; index <= data.ArgCount(); index++ {
		path := utility.Path(data, index)
		reply, received := utility.CallVFS(vfs.MetadataRequest(path, 0, change))
		utility.Check(reply, received, path, true)
	}
}
