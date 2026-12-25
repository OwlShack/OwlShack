package server

// validTextPlaintext is the firmware's isValidUtf8TextAndPadding on what follows [timestamp:4][flags:1]. It stands in for meshcore.ValidTextPlaintext until the library has it.
func validTextPlaintext(plaintext []byte) bool {
	if len(plaintext) < 5 {
		return false
	}
	text := plaintext[5:]
	for i := 0; i < len(text); {
		size := 1
		switch b := text[i]; {
		case b == 0:
			return validTextPadding(text[i+1:])
		case b < 0x20 && b != '\t' && b != '\n' && b != '\r':
			return false
		case b <= 0x7F:
		case b >= 0xC2 && b <= 0xDF:
			size = 2
		case b >= 0xE0 && b <= 0xEF:
			size = 3
		case b >= 0xF0 && b <= 0xF4:
			size = 4
		default:
			return false
		}
		if i+size > len(text) {
			return false
		}
		for _, b := range text[i+1 : i+size] {
			if b&0xC0 != 0x80 {
				return false
			}
		}
		i += size
	}
	return true
}

// validTextPadding allows zeros, after one extended attempt byte.
func validTextPadding(pad []byte) bool {
	for i, b := range pad {
		if b != 0 && (i > 0 || b < 4 || b == 0xFF) {
			return false
		}
	}
	return true
}
