// Package canon writes canonical JSON: the same content always gives the same
// bytes, and they are the bytes the prototype writes with
// json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False).
//
// The identifier of a manifest or a tombstone is the hash of these bytes, so
// both implementations must agree byte for byte. encoding/json does not: it
// escapes <, > and &, and U+2028 and U+2029.
//
// Only the values the system writes are supported: strings, non-negative and
// negative integers, slices and objects with string keys.
package canon

import (
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"
)

// Object is a JSON object. Keys are written in sorted order.
type Object map[string]any

// Encode returns the canonical bytes of v. It panics on a value outside the
// supported set or on a string that is not valid UTF-8: both are programming
// errors, since every input is validated before it reaches here.
func Encode(v any) []byte {
	return appendValue(nil, v)
}

func appendValue(b []byte, v any) []byte {
	switch x := v.(type) {
	case string:
		return appendString(b, x)
	case int:
		return strconv.AppendInt(b, int64(x), 10)
	case int64:
		return strconv.AppendInt(b, x, 10)
	case Object:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		// Python sorts str keys by code point; for valid UTF-8, byte order is
		// the same order.
		slices.Sort(keys)
		b = append(b, '{')
		for i, k := range keys {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendString(b, k)
			b = append(b, ':')
			b = appendValue(b, x[k])
		}
		return append(b, '}')
	case []any:
		b = append(b, '[')
		for i, e := range x {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendValue(b, e)
		}
		return append(b, ']')
	default:
		panic(fmt.Sprintf("canon: unsupported value of type %T", v))
	}
}

// appendString escapes like Python's json with ensure_ascii=False: only the
// quote, the backslash and control characters below U+0020. Everything else
// is written as UTF-8.
func appendString(b []byte, s string) []byte {
	if !utf8.ValidString(s) {
		panic("canon: string is not valid UTF-8")
	}
	const hex = "0123456789abcdef"
	b = append(b, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			b = append(b, '\\', '"')
		case '\\':
			b = append(b, '\\', '\\')
		case '\n':
			b = append(b, '\\', 'n')
		case '\r':
			b = append(b, '\\', 'r')
		case '\t':
			b = append(b, '\\', 't')
		case '\b':
			b = append(b, '\\', 'b')
		case '\f':
			b = append(b, '\\', 'f')
		default:
			if c < 0x20 {
				b = append(b, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
			} else {
				b = append(b, c)
			}
		}
	}
	return append(b, '"')
}
