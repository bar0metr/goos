// Package remotepolicy validates remote access settings and persistent keys.
package remotepolicy

import (
	"errors"
	"goos/userspace/config"
	"net/netip"
	"strings"
)

const (
	Prefix          = "system.remote."
	MaxPath         = 64
	MaxUser         = 32
	KEXAlgorithm    = "curve25519-sha256"
	KeyAlgorithm    = "ssh-ed25519"
	CipherAlgorithm = "aes128-gcm@openssh.com"
)

// Policy is a complete validated snapshot. Load rejects the whole snapshot when
// any setting is missing, malformed, or outside the compiled implementation.
type Policy struct {
	Enabled            bool
	ListenAddress      [4]byte
	Port               uint16
	User               string
	AuthorizedKeys     string
	HostKey            string
	MaxSessions        uint8
	MaxAuthAttempts    uint8
	HandshakeTimeoutMS uint32
	IdleTimeoutSec     uint32
	KEX                []string
	Ciphers            []string
	HostKeyAlgorithms  []string
	UserKeyAlgorithms  []string
	SFTPEnabled        bool
	SFTPRoot           string
}

// declaration holds one setting's default in a small form. A config.Value spans
// its whole text buffer, and this table is in every image that links the package.
type declaration struct {
	name   string
	kind   config.Kind
	number uint64
	text   string
}

func (item *declaration) value() config.Value {
	switch item.kind {
	case config.KindBool:
		return config.Bool(item.number == 1)
	case config.KindUint:
		return config.Uint(item.number)
	}
	return text(item.text)
}

func flag(name string) declaration { return declaration{name: name, kind: config.KindBool} }
func number(name string, value uint64) declaration {
	return declaration{name: name, kind: config.KindUint, number: value}
}
func textSetting(name, value string) declaration {
	return declaration{name: name, kind: config.KindText, text: value}
}

func text(value string) config.Value {
	result, _ := config.Text([]byte(value))
	return result
}

func defaults() [16]declaration {
	return [16]declaration{
		flag("enabled"),
		textSetting("listen-address", "0.0.0.0"),
		number("port", 22),
		textSetting("user", "user"),
		textSetting("authorized-keys", "/home/user/.ssh/authorized_keys"),
		textSetting("host-key", "/state/security/ssh/ssh_host_ed25519_key"),
		number("max-sessions", 4),
		number("max-auth-attempts", 3),
		number("handshake-timeout-ms", 15000),
		number("idle-timeout-sec", 0),
		textSetting("kex", KEXAlgorithm),
		textSetting("ciphers", CipherAlgorithm),
		textSetting("host-key-algorithms", KeyAlgorithm),
		textSetting("user-key-algorithms", KeyAlgorithm),
		flag("sftp-enabled"),
		textSetting("sftp-root", "/home/user"),
	}
}

// DeclareDefaults adds the remote namespace with writable typed defaults.
func DeclareDefaults(store *config.Store) config.Status {
	for _, item := range defaults() {
		if status := store.Declare(Prefix+item.name, item.value(), false); status != config.StatusOK {
			return status
		}
	}
	return config.StatusOK
}

type Getter func(key string) (config.Value, config.Status)

func Load(get Getter) (Policy, error) {
	return load(get, true)
}

// LoadListener ignores legacy account settings. The worker codec still
// carries a username and SFTP root, so use its fixed defaults.
func LoadListener(get Getter) (Policy, error) {
	return load(get, false)
}

func load(get Getter, legacy bool) (Policy, error) {
	if get == nil {
		return Policy{}, errors.New("remote configuration unavailable")
	}
	var values [16]config.Value
	for index, item := range defaults() {
		if !legacy {
			switch item.name {
			case "authorized-keys":
				continue
			case "user", "sftp-root":
				values[index] = item.value()
				continue
			}
		}
		value, status := get(Prefix + item.name)
		if status != config.StatusOK || value.Kind != item.kind || !validValue(value) {
			return Policy{}, errors.New("invalid remote setting: " + item.name)
		}
		values[index] = value
	}
	addressText := string(values[1].Bytes())
	address, err := netip.ParseAddr(addressText)
	if err != nil || !address.Is4() || address.String() != addressText {
		return Policy{}, errors.New("invalid remote listen address")
	}
	if !bounded(values[2].Uint, 1, 65535) || !bounded(values[6].Uint, 1, 4) ||
		!bounded(values[7].Uint, 1, 10) || !bounded(values[8].Uint, 1000, 120000) ||
		!bounded(values[9].Uint, 0, 86400) {
		return Policy{}, errors.New("remote numeric setting outside bounds")
	}
	policy := Policy{
		Enabled: values[0].Uint == 1, ListenAddress: address.As4(), Port: uint16(values[2].Uint),
		User: string(values[3].Bytes()), AuthorizedKeys: string(values[4].Bytes()), HostKey: string(values[5].Bytes()),
		MaxSessions: uint8(values[6].Uint), MaxAuthAttempts: uint8(values[7].Uint),
		HandshakeTimeoutMS: uint32(values[8].Uint), IdleTimeoutSec: uint32(values[9].Uint),
		SFTPEnabled: values[14].Uint == 1, SFTPRoot: string(values[15].Bytes()),
	}
	if !ValidUser(policy.User) {
		return Policy{}, errors.New("invalid remote user")
	}
	if !ValidPath(policy.HostKey) || !strings.HasPrefix(policy.HostKey, "/state/") {
		return Policy{}, errors.New("invalid remote key paths")
	}
	if legacy && (!ValidPath(policy.AuthorizedKeys) || policy.AuthorizedKeys == policy.HostKey ||
		policy.AuthorizedKeys == policy.HostKey+".pub" || policy.AuthorizedKeys == policy.HostKey+".new" || policy.AuthorizedKeys == policy.HostKey+".pub.new") {
		return Policy{}, errors.New("invalid remote key paths")
	}
	if !ValidSFTPRoot(policy.SFTPRoot) {
		return Policy{}, errors.New("invalid remote SFTP root")
	}
	for _, item := range []struct {
		index     int
		supported string
		target    *[]string
	}{{10, KEXAlgorithm, &policy.KEX}, {11, CipherAlgorithm, &policy.Ciphers},
		{12, KeyAlgorithm, &policy.HostKeyAlgorithms}, {13, KeyAlgorithm, &policy.UserKeyAlgorithms}} {
		algorithms, err := ParseAlgorithms(string(values[item.index].Bytes()), item.supported)
		if err != nil {
			return Policy{}, err
		}
		*item.target = algorithms
	}
	return policy, nil
}

func validValue(value config.Value) bool {
	switch value.Kind {
	case config.KindBool:
		return value.Uint <= 1 && value.Size == 0
	case config.KindUint:
		return value.Size == 0
	case config.KindText:
		if value.Uint != 0 || int(value.Size) > config.MaxText {
			return false
		}
		for index := 0; index < int(value.Size); index++ {
			if value.Text[index] < 0x20 || value.Text[index] > 0x7e {
				return false
			}
		}
		return true
	}
	return false
}

func bounded(value, low, high uint64) bool { return value >= low && value <= high }

// ValidUser accepts the SSH login label only; it is not an account or home selector.
func ValidUser(user string) bool {
	if len(user) == 0 || len(user) > MaxUser {
		return false
	}
	for _, c := range []byte(user) {
		if !(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') && !(c >= '0' && c <= '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// ValidPath accepts a canonical absolute file path, not a directory or an alias.
func ValidPath(path string) bool {
	if len(path) < 2 || len(path) > MaxPath || path[0] != '/' || path[len(path)-1] == '/' {
		return false
	}
	for _, component := range strings.Split(path[1:], "/") {
		if component == "" || component == "." || component == ".." {
			return false
		}
		for _, c := range []byte(component) {
			if c < 0x21 || c > 0x7e || c == '\\' {
				return false
			}
		}
	}
	return true
}

// ValidSFTPRoot accepts a canonical absolute path strictly below /home. It says
// nothing of whether that directory exists.
func ValidSFTPRoot(path string) bool {
	return ValidPath(path) && strings.HasPrefix(path, "/home/")
}

// ParseAlgorithms accepts only canonical comma-separated compiled names. The
// caller supplies a category's compiled allowlist, never a user's allowlist.
func ParseAlgorithms(csv string, supported ...string) ([]string, error) {
	if csv == "" || len(csv) > config.MaxText {
		return nil, errors.New("remote algorithm list empty or too long")
	}
	items := strings.Split(csv, ",")
	for index, name := range items {
		known := false
		for _, candidate := range supported {
			if name == candidate {
				known = true
			}
		}
		if !known || name == "" {
			return nil, errors.New("unsupported or malformed remote algorithm")
		}
		for previous := 0; previous < index; previous++ {
			if items[previous] == name {
				return nil, errors.New("duplicate remote algorithm")
			}
		}
	}
	return items, nil
}
