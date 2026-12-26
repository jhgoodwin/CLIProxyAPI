package helps

import (
	"strings"
)

type scannedJSONObject struct {
	typ         string
	fileIDFound bool
}

// rejectCodexWebsocketFileReferencesBody finds hosted file references in JSON
// image slots (including escaped keys) or proxy-local file IDs anywhere,
// without allocating the full payload or rejecting unrelated tool schemas.
func rejectCodexWebsocketFileReferencesBody(body []byte) bool {
	_, found, ok := scanJSONObjectForFileID(body, 0, 0)
	return !ok || found
}

func scanJSONValueForFileID(body []byte, i, depth int) (int, bool, bool) {
	if depth > 10000 {
		return i, true, false
	}
	i = skipJSONSpace(body, i)
	if i >= len(body) {
		return i, false, false
	}
	switch body[i] {
	case '"':
		next, _, ok := scanJSONString(body, i, 0)
		return next, false, ok
	case '{':
		return scanJSONObjectForFileID(body, i, depth)
	case '[':
		i++
		for {
			i = skipJSONSpace(body, i)
			if i >= len(body) {
				return i, false, false
			}
			if body[i] == ']' {
				return i + 1, false, true
			}
			next, found, ok := scanJSONValueForFileID(body, i, depth+1)
			if !ok || found {
				return next, found, ok
			}
			i = skipJSONSpace(body, next)
			if i >= len(body) {
				return i, false, false
			}
			if body[i] == ',' {
				i++
				continue
			}
			if body[i] == ']' {
				return i + 1, false, true
			}
			return i, false, false
		}
	case 't':
		return skipJSONLiteral(body, i, "true")
	case 'f':
		return skipJSONLiteral(body, i, "false")
	case 'n':
		return skipJSONLiteral(body, i, "null")
	default:
		return skipJSONNumber(body, i)
	}
}

func scanJSONObjectForFileID(body []byte, i, depth int) (int, bool, bool) {
	if depth > 10000 {
		return i, true, false
	}
	i = skipJSONSpace(body, i)
	if i >= len(body) {
		return i, false, false
	}
	if body[i] != '{' {
		return scanJSONValueForFileID(body, i, depth+1)
	}
	i++
	var obj scannedJSONObject
	for {
		i = skipJSONSpace(body, i)
		if i >= len(body) {
			return i, false, false
		}
		if body[i] == '}' {
			i++
			if obj.fileIDFound && (obj.typ == "input_image" || obj.typ == "file") {
				return i, true, true
			}
			return i, false, true
		}
		if body[i] != '"' {
			return i, false, false
		}
		next, key, ok := scanJSONString(body, i, 64)
		if !ok {
			return next, false, false
		}
		i = skipJSONSpace(body, next)
		if i >= len(body) || body[i] != ':' {
			return i, false, false
		}
		i = skipJSONSpace(body, i+1)
		switch key {
		case "type":
			if i < len(body) && body[i] == '"' {
				nextVal, prefix, okVal := scanJSONString(body, i, 64)
				if !okVal {
					return nextVal, false, false
				}
				obj.typ = prefix
				i = nextVal
			} else {
				next, found, okVal := scanJSONValueForFileID(body, i, depth+1)
				if !okVal || found {
					return next, found, okVal
				}
				i = next
			}
		case "file_id":
			obj.fileIDFound = true
			if i < len(body) && body[i] == '"' {
				nextVal, prefix, okVal := scanJSONString(body, i, 160)
				if !okVal {
					return nextVal, false, false
				}
				if strings.HasPrefix(prefix, PrototypeFilePrefix) || anthropicLocalFileIDSearch.FindString(prefix) != "" {
					return nextVal, true, true
				}
				i = nextVal
			} else {
				next, found, okVal := scanJSONValueForFileID(body, i, depth+1)
				if !okVal || found {
					return next, found, okVal
				}
				i = next
			}
		default:
			next, found, okVal := scanJSONValueForFileID(body, i, depth+1)
			if !okVal || found {
				return next, found, okVal
			}
			i = next
		}
		i = skipJSONSpace(body, i)
		if i >= len(body) {
			return i, false, false
		}
		if body[i] == ',' {
			i++
			continue
		}
		if body[i] == '}' {
			i++
			if obj.fileIDFound && (obj.typ == "input_image" || obj.typ == "file") {
				return i, true, true
			}
			return i, false, true
		}
		return i, false, false
	}
}

func skipJSONSpace(body []byte, i int) int {
	for i < len(body) {
		switch body[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanJSONString(body []byte, i, maxPrefix int) (int, string, bool) {
	if i >= len(body) || body[i] != '"' {
		return i, "", false
	}
	i++
	var prefix []byte
	if maxPrefix > 0 {
		prefix = make([]byte, 0, min(maxPrefix, 64))
	}
	appendByte := func(b byte) {
		if maxPrefix > 0 && len(prefix) < maxPrefix {
			prefix = append(prefix, b)
		}
	}
	for i < len(body) {
		c := body[i]
		if c == '"' {
			return i + 1, string(prefix), true
		}
		if c != '\\' {
			appendByte(c)
			i++
			continue
		}
		i++
		if i >= len(body) {
			return i, "", false
		}
		switch body[i] {
		case '"', '\\', '/':
			appendByte(body[i])
			i++
		case 'b':
			appendByte('\b')
			i++
		case 'f':
			appendByte('\f')
			i++
		case 'n':
			appendByte('\n')
			i++
		case 'r':
			appendByte('\r')
			i++
		case 't':
			appendByte('\t')
			i++
		case 'u':
			if i+4 >= len(body) {
				return len(body), "", false
			}
			value := 0
			for j := 0; j < 4; j++ {
				digit := body[i+1+j]
				value <<= 4
				switch {
				case digit >= '0' && digit <= '9':
					value |= int(digit - '0')
				case digit >= 'a' && digit <= 'f':
					value |= int(digit-'a') + 10
				case digit >= 'A' && digit <= 'F':
					value |= int(digit-'A') + 10
				default:
					return i, "", false
				}
			}
			if value < 0x80 {
				appendByte(byte(value))
			}
			i += 5
		default:
			return i, "", false
		}
	}
	return i, "", false
}

func skipJSONLiteral(body []byte, i int, literal string) (int, bool, bool) {
	if i+len(literal) > len(body) || string(body[i:i+len(literal)]) != literal {
		return i, false, false
	}
	return i + len(literal), false, true
}

func skipJSONNumber(body []byte, i int) (int, bool, bool) {
	start := i
	for i < len(body) {
		c := body[i]
		if (c >= '0' && c <= '9') || c == '-' || c == '+' || c == '.' || c == 'e' || c == 'E' {
			i++
			continue
		}
		break
	}
	return i, false, i > start
}
