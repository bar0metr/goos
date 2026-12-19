package main

func parseMode(value []byte) (uint16, bool) {
	if len(value) < 3 || len(value) > 4 {
		return 0, false
	}
	var mode uint16
	for _, digit := range value {
		if digit < '0' || digit > '7' {
			return 0, false
		}
		mode = mode*8 + uint16(digit-'0')
	}
	return mode, mode <= 0o7777
}
