// Package b91 is basE91 (6.5 bits per character) with an alphabet that needs
// no escaping inside a JSON string.
package b91

import "errors"

// Printable ASCII without space, '"', '\\' and '&'. The last is left out
// because HTML-safe JSON encoders rewrite it, as they do '<' and '>'; 91
// symbols are needed, so those two stay.
const alphabet = "!#$%'()*+,-./0123456789:;<=>?@ABCDEFGHIJKLMNOPQRSTUVWXYZ[]^_`abcdefghijklmnopqrstuvwxyz{|}~"

var rev [256]byte

func init() {
	if len(alphabet) != 91 {
		panic("b91: bad alphabet")
	}
	for i := range rev {
		rev[i] = 255
	}
	for i := 0; i < len(alphabet); i++ {
		rev[alphabet[i]] = byte(i)
	}
}

// ErrInput reports a character outside the alphabet.
var ErrInput = errors.New("b91: invalid character")

// Append encodes src onto dst.
func Append(dst, src []byte) []byte {
	var acc, n uint
	for _, b := range src {
		acc |= uint(b) << n
		n += 8
		if n > 13 {
			v := acc & 8191
			if v > 88 {
				acc >>= 13
				n -= 13
			} else {
				v = acc & 16383
				acc >>= 14
				n -= 14
			}
			dst = append(dst, alphabet[v%91], alphabet[v/91])
		}
	}
	if n > 0 {
		dst = append(dst, alphabet[acc%91])
		if n > 7 || acc > 90 {
			dst = append(dst, alphabet[acc/91])
		}
	}
	return dst
}

// Decode appends the decoded bytes of src to dst.
func Decode(dst []byte, src []byte) ([]byte, error) {
	var acc, n uint
	v := -1
	for _, c := range src {
		d := rev[c]
		if d == 255 {
			return dst, ErrInput
		}
		if v < 0 {
			v = int(d)
			continue
		}
		v += int(d) * 91
		acc |= uint(v) << n
		if v&8191 > 88 {
			n += 13
		} else {
			n += 14
		}
		for n > 7 {
			dst = append(dst, byte(acc))
			acc >>= 8
			n -= 8
		}
		v = -1
	}
	if v >= 0 {
		dst = append(dst, byte(acc|uint(v)<<n))
	}
	return dst, nil
}
