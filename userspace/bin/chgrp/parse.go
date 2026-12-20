package main

func numeric(value []byte) (uint32, bool) {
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

func parseGroupNumber(value []byte) (uint32, bool) { return numeric(value) }
