package main

type command uint8

const (
	commandGet command = iota + 1
	commandList
	commandSet
	commandRemove
)

type invocation struct {
	command    command
	noFollow   bool
	hex        bool
	create     bool
	replace    bool
	positional [][]byte
}

// parseArgs decodes the subcommand, its leading options and the positional
// arguments. Options stop at the first positional argument, so a value that
// starts with '-' is still a value. Unknown options and options of another
// subcommand are refused.
func parseArgs(args [][]byte) (invocation, bool) {
	var result invocation
	if len(args) == 0 {
		return result, false
	}
	switch string(args[0]) {
	case "get":
		result.command = commandGet
	case "list":
		result.command = commandList
	case "set":
		result.command = commandSet
	case "remove":
		result.command = commandRemove
	default:
		return invocation{}, false
	}
	index := 1
	for index < len(args) {
		flag := args[index]
		if len(flag) < 2 || flag[0] != '-' {
			break
		}
		switch string(flag) {
		case "-h":
			result.noFollow = true
		case "-e":
			if result.command != commandGet && result.command != commandSet {
				return invocation{}, false
			}
			result.hex = true
		case "-c":
			if result.command != commandSet {
				return invocation{}, false
			}
			result.create = true
		case "-r":
			if result.command != commandSet {
				return invocation{}, false
			}
			result.replace = true
		default:
			return invocation{}, false
		}
		index++
	}
	if result.create && result.replace {
		return invocation{}, false
	}
	result.positional = args[index:]
	switch result.command {
	case commandGet:
		return result, len(result.positional) == 2
	case commandList:
		return result, len(result.positional) >= 1
	case commandSet:
		return result, len(result.positional) >= 3
	case commandRemove:
		return result, len(result.positional) >= 2
	}
	return invocation{}, false
}

func hexDigit(value byte) (byte, bool) {
	switch {
	case value >= '0' && value <= '9':
		return value - '0', true
	case value >= 'a' && value <= 'f':
		return value - 'a' + 10, true
	case value >= 'A' && value <= 'F':
		return value - 'A' + 10, true
	}
	return 0, false
}

// decodeHex decodes an even-length hexadecimal string into target.
func decodeHex(source []byte, target []byte) (int, bool) {
	if len(source)%2 != 0 || len(source)/2 > len(target) {
		return 0, false
	}
	size := len(source) / 2
	for index := 0; index < size; index++ {
		high, ok := hexDigit(source[2*index])
		if !ok {
			return 0, false
		}
		low, ok := hexDigit(source[2*index+1])
		if !ok {
			return 0, false
		}
		target[index] = high<<4 | low
	}
	return size, true
}

// encodeHex writes source as lowercase hexadecimal into target, which must
// hold twice as many bytes.
func encodeHex(source []byte, target []byte) int {
	const digits = "0123456789abcdef"
	if len(target) < 2*len(source) {
		return 0
	}
	for index, value := range source {
		target[2*index] = digits[value>>4]
		target[2*index+1] = digits[value&0xf]
	}
	return 2 * len(source)
}
