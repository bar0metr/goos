package resolve

// Numeric parses a full decimal uint32. A leading sign, whitespace, and
// overflow are rejected; zero is a valid stored identity number.
func Numeric(value []byte) (uint32, bool) {
	if len(value) == 0 {
		return 0, false
	}
	var result uint64
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return 0, false
		}
		result = result*10 + uint64(digit-'0')
		if result > 0xffffffff {
			return 0, false
		}
	}
	return uint32(result), true
}

// OwnerSpec splits OWNER or OWNER:GROUP. Both names must be nonempty and a
// second separator is rejected.
func OwnerSpec(value []byte) (owner, group []byte, ok bool) {
	for index, b := range value {
		if b != ':' {
			continue
		}
		if index == 0 || index == len(value)-1 {
			return nil, nil, false
		}
		for _, rest := range value[index+1:] {
			if rest == ':' {
				return nil, nil, false
			}
		}
		return value[:index], value[index+1:], true
	}
	return value, nil, len(value) != 0
}
