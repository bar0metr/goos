// Package commands describes the executables in /system/bin. Each one declares
// a Manifest in its own source; the build collects them into one index in the
// system image, which PID 1 reads to decide what a launched command is granted
// and the shell reads to answer help. No list of commands is kept by hand.
package commands

// Grant names an authority a command may ask PID 1 for, beyond the standard
// streams every command receives. It is a request: PID 1 grants only the roles
// it knows, and only to executables in the immutable system image.
type Grant uint32

const (
	// GrantVFS asks for a private session with the filesystem service.
	GrantVFS Grant = 1 << iota
	// GrantBlockCheck asks PID 1 for an exclusive, read-only storage slice.
	// PID 1 grants it only after a clean VFS unmount.
	GrantBlockCheck
	// GrantTerminal asks the shell to put the terminal in raw mode while the
	// command runs in the foreground, for a full-screen program (ADR 0124).
	// It carries no handle: the command still reads its standard input and
	// writes its standard output, and gets no console authority.
	GrantTerminal
	// GrantLaunch asks PID 1 for a launch channel, over which the command can
	// run one full-screen command of /system/bin in its place and wait for it
	// (ADR 0130). PID 1 grants it only to the single stage of a foreground
	// job, and never to a command launched that way.
	GrantLaunch
	// GrantNetworkPing asks for a private network session that may send echo
	// requests and read the interface status (ADR 0191).
	GrantNetworkPing
	// GrantNetworkAdmin asks for a private network session that may read the
	// interface status and reload the network configuration. It cannot ping.
	GrantNetworkAdmin
	// GrantResolve asks for a private resolver session that may resolve host
	// names and read the resolver's status (ADR 0194).
	GrantResolve
	// GrantResolveAdmin asks for a resolver session that may also flush the
	// cache and reload the resolver's settings.
	GrantResolveAdmin
	// GrantUDP asks for a UDP session (ADR 0195): a channel to the network
	// service and the two pools its datagrams travel in.
	GrantUDP
	// GrantTCP asks for a TCP session and its stream pools.
	GrantTCP
	// GrantRemote asks for remoted status and configuration reload, not a
	// worker-launch channel, TCP session, or host-key filesystem access.
	GrantRemote
	// GrantHostname grants one exact-key durable hostname session.
	GrantHostname
	// GrantTCPBulk asks for the TCP session in GTCP 3, whose 16 KiB slots,
	// pipelined writes and queued reads carry bulk streams, in place of
	// GTCP 2. The authority is GrantTCP's; a command names one of the two.
	GrantTCPBulk
	// GrantTCPRing asks for the TCP session in GTCP 4, whose stream data
	// moves through shared rings, for a command that speaks it through
	// package tcpring. The authority is GrantTCP's.
	GrantTCPRing
	// GrantUDPRing asks for a UDP session in GUDP 3, whose datagrams move
	// through shared rings (ADR 0216), alongside any other grant. The
	// authority is GrantUDP's.
	GrantUDPRing
	// GrantIdentityAdmin asks for an administration session with the
	// identity service, over which a command reads and mutates accounts and
	// groups (ADR 0233). It grants no VFS, storage, or session authority.
	GrantIdentityAdmin
	// GrantIdentityLookup asks for a lookup-only session with the identity
	// service, over which a command may authorize a key or read one account
	// but never provision, reset, or mutate (ADR 0233). It grants no VFS,
	// storage, or session authority.
	GrantIdentityLookup
	// GrantMetadataAdmin asks PID 1 for a VFS session that may change numeric
	// ownership within its ordinary write scope. It is local-only, independent
	// of identity administration, and is never inferred from UID or GID.
	GrantMetadataAdmin
	// GrantXattrAdmin asks PID 1 for a local VFS session that may read and
	// mutate the privileged extended attribute namespaces within its ordinary
	// read and write scope. It is independent of metadata administration and
	// never inferred from UID, mode, groups or existing attributes.
	GrantXattrAdmin

	knownGrants = GrantVFS | GrantBlockCheck | GrantTerminal | GrantLaunch | GrantNetworkPing | GrantNetworkAdmin |
		GrantResolve | GrantResolveAdmin | GrantUDP | GrantTCP | GrantRemote | GrantHostname | GrantTCPBulk | GrantTCPRing |
		GrantUDPRing | GrantIdentityAdmin | GrantIdentityLookup | GrantMetadataAdmin | GrantXattrAdmin
)

// RemoteGrantAllowlist is the ceiling of grants an admitted remote account
// session may receive, whatever its trusted manifest declares (ADR 0234).
// Ordinary remote commands get scoped VFS, the terminal, and ordinary
// networking roles; every administrative, identity, launch, block-check and
// name-based grant is denied by default.
const RemoteGrantAllowlist = GrantVFS | GrantTerminal |
	GrantNetworkPing | GrantResolve | GrantUDP | GrantTCP |
	GrantTCPBulk | GrantTCPRing | GrantUDPRing

// Unbounded is the MaxArgs of a command that takes any number of arguments.
const Unbounded = -1

// Manifest documents one command. MinArgs and MaxArgs count the arguments
// after the command name.
type Manifest struct {
	Usage, Summary   string
	Options          string
	MinArgs, MaxArgs int
	Grants           Grant
}

// Accepts reports whether count arguments after the name are allowed.
func (manifest Manifest) Accepts(count int) bool {
	return count >= manifest.MinArgs && (manifest.MaxArgs == Unbounded || count <= manifest.MaxArgs)
}

const (
	// IndexPath is where the installed index is published, and
	// BootstrapIndexPath where the boot archive's recovery index is.
	IndexPath          = "/system/commands"
	BootstrapIndexPath = "/bootstrap/commands"
	// MaxIndex bounds the index a reader has to hold. PID 1 and the shell
	// each keep one such buffer; 4096 bytes no longer held every command.
	MaxIndex = 8192
	// MaxName, MaxUsage, MaxSummary and MaxOptions bound one entry's fields.
	MaxName    = 32
	MaxUsage   = 96
	MaxSummary = 96
	MaxOptions = 512
	// MaxArgs is the largest bounded argument count an entry may declare.
	MaxArgs = 99
	// IndexFormat names the line format below and the meaning of its grant
	// bits. An installed system records it, so a system built for another
	// format is refused (ADR 0175). Format 7 adds the exact-key hostname grant,
	// format 8 the GTCP 3 session grant, format 9 the GTCP 4 one, format 10
	// the GUDP 3 one, format 11 the identity-admin one, format 12 the
	// identity-lookup one, format 13 the local metadata-admin one, format 14
	// the local xattr-admin one.
	IndexFormat = 14
)

// Entry is one decoded index line. Its byte slices alias the index.
type Entry struct {
	Name, Usage, Summary, Options []byte
	MinArgs, MaxArgs              int
	Grants                        Grant
}

// Accepts reports whether count arguments after the name are allowed.
func (entry Entry) Accepts(count int) bool {
	return Manifest{MinArgs: entry.MinArgs, MaxArgs: entry.MaxArgs}.Accepts(count)
}

// Next decodes the entry starting at offset and returns the offset after it.
// It returns false at the end of the index and on any malformed line, so a
// reader stops rather than trusting what follows.
//
// A line is NAME TAB GRANTS TAB MIN TAB MAX TAB USAGE TAB SUMMARY TAB OPTIONS
// LF, with
// GRANTS, MIN and MAX in decimal and MAX written as "*" when unbounded.
func Next(index []byte, offset int) (Entry, int, bool) {
	if offset < 0 || offset >= len(index) {
		return Entry{}, offset, false
	}
	end := offset
	for end < len(index) && index[end] != '\n' {
		end++
	}
	if end == len(index) {
		return Entry{}, offset, false
	}
	var fields [7][]byte
	count, start := 0, offset
	for position := offset; position <= end; position++ {
		if position < end && index[position] != '\t' {
			continue
		}
		if count == len(fields) {
			return Entry{}, offset, false
		}
		fields[count] = index[start:position]
		count++
		start = position + 1
	}
	if count != len(fields) {
		return Entry{}, offset, false
	}
	grants, grantsOK := decimal(fields[1], uint64(knownGrants))
	minimum, minimumOK := decimal(fields[2], MaxArgs)
	maximum, maximumOK := int(Unbounded), true
	if !(len(fields[3]) == 1 && fields[3][0] == '*') {
		var value uint64
		value, maximumOK = decimal(fields[3], MaxArgs)
		maximum = int(value)
	}
	entry := Entry{Name: fields[0], Usage: fields[4], Summary: fields[5], Options: fields[6], MinArgs: int(minimum), MaxArgs: maximum, Grants: Grant(grants)}
	if !grantsOK || !minimumOK || !maximumOK || maximum != Unbounded && maximum < entry.MinArgs ||
		!ValidName(entry.Name) || !validText(entry.Usage, MaxUsage) || !validText(entry.Summary, MaxSummary) ||
		!validOptionalText(entry.Options, MaxOptions) {
		return Entry{}, offset, false
	}
	return entry, end + 1, true
}

// Valid reports whether index is a whole well-formed index: every line
// decodes, no name appears twice, and nothing follows the last line.
func Valid(index []byte) bool {
	if len(index) > MaxIndex {
		return false
	}
	offset := 0
	for offset < len(index) {
		entry, next, ok := Next(index, offset)
		if !ok {
			return false
		}
		if _, found := Lookup(index[:offset], entry.Name); found {
			return false
		}
		offset = next
	}
	return true
}

// Lookup finds the entry for name. A malformed index answers not found.
func Lookup(index []byte, name []byte) (Entry, bool) {
	for offset := 0; ; {
		entry, next, ok := Next(index, offset)
		if !ok {
			return Entry{}, false
		}
		if equal(entry.Name, name) {
			return entry, true
		}
		offset = next
	}
}

// Append encodes one entry after target. It refuses a manifest the reader
// would reject, so the build fails instead of the index being cut short.
func Append(target []byte, name string, manifest Manifest) ([]byte, bool) {
	if !ValidName([]byte(name)) || !validText([]byte(manifest.Usage), MaxUsage) || !validText([]byte(manifest.Summary), MaxSummary) ||
		!validOptionalText([]byte(manifest.Options), MaxOptions) ||
		manifest.Grants&^knownGrants != 0 || manifest.MinArgs < 0 || manifest.MinArgs > MaxArgs ||
		manifest.MaxArgs != Unbounded && (manifest.MaxArgs < manifest.MinArgs || manifest.MaxArgs > MaxArgs) {
		return target, false
	}
	target = append(target, name...)
	target = append(target, '\t')
	target = appendDecimal(target, uint64(manifest.Grants))
	target = append(target, '\t')
	target = appendDecimal(target, uint64(manifest.MinArgs))
	target = append(target, '\t')
	if manifest.MaxArgs == Unbounded {
		target = append(target, '*')
	} else {
		target = appendDecimal(target, uint64(manifest.MaxArgs))
	}
	target = append(target, '\t')
	target = append(target, manifest.Usage...)
	target = append(target, '\t')
	target = append(target, manifest.Summary...)
	target = append(target, '\t')
	target = append(target, manifest.Options...)
	return append(target, '\n'), true
}

// ValidName accepts the names a command directory may have: lower-case
// letters, digits and '-', starting with a letter.
func ValidName(name []byte) bool {
	if len(name) == 0 || len(name) > MaxName || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, value := range name {
		if (value < 'a' || value > 'z') && (value < '0' || value > '9') && value != '-' {
			return false
		}
	}
	return true
}

// validText accepts printable ASCII without tabs, so a field cannot split a
// line or carry terminal control sequences to the console.
func validText(text []byte, limit int) bool {
	if len(text) == 0 || len(text) > limit {
		return false
	}
	for _, value := range text {
		if value < ' ' || value > '~' {
			return false
		}
	}
	return true
}

func validOptionalText(text []byte, limit int) bool {
	return len(text) == 0 || validText(text, limit)
}

func decimal(text []byte, limit uint64) (uint64, bool) {
	if len(text) == 0 || len(text) > 6 {
		return 0, false
	}
	value := uint64(0)
	for _, digit := range text {
		if digit < '0' || digit > '9' {
			return 0, false
		}
		value = value*10 + uint64(digit-'0')
	}
	return value, value <= limit
}

func appendDecimal(target []byte, value uint64) []byte {
	if value >= 10 {
		target = appendDecimal(target, value/10)
	}
	return append(target, byte('0'+value%10))
}

func equal(left, right []byte) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
