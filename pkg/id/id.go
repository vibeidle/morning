package id

import (
	"encoding/base32"
	"strings"

	"github.com/vibeidle/morning/pkg/errors"
)

const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"

var encoding = base32.NewEncoding(alphabet).WithPadding(base32.NoPadding)

// Kind selects the ID suffix encoding and generation method.
type Kind uint8

const (
	// Short uses 8 random bytes encoded as 13 characters with one trailing zero bit.
	Short Kind = iota + 1
	// TypeID uses a 128-bit UUIDv7, encoded as a big-endian integer in 26 characters with two leading zero bits.
	TypeID
)

// ValidShort checks the prefix and canonical short ID, not resource existence.
func ValidShort(raw string, prefix Prefix) bool {
	if !ValidPrefix(prefix) {
		return false
	}
	p, suffix, found := strings.Cut(raw, "_")
	if !found || p != string(prefix) || len(suffix) != 13 {
		return false
	}
	data, err := encoding.DecodeString(suffix)
	return err == nil && len(data) == 8 && encoding.EncodeToString(data) == suffix
}

// ValidTypeID checks the prefix, canonical encoding, and UUIDv7 version/variant.
func ValidTypeID(raw string, prefix Prefix) bool {
	if !ValidPrefix(prefix) {
		return false
	}
	p, suffix, found := strings.Cut(raw, "_")
	if !found || p != string(prefix) {
		return false
	}
	data, err := decode128(suffix)
	return err == nil && encode128(data) == suffix && data[6]>>4 == 7 && data[8]>>6 == 2
}

// ValidCrockford checks the prefix and canonical lowercase Crockford Base32 suffix within [minLen, maxLen].
func ValidCrockford(raw string, prefix Prefix, minLen, maxLen int) bool {
	if !ValidPrefix(prefix) || minLen < 1 || maxLen < minLen {
		return false
	}
	p, suffix, found := strings.Cut(raw, "_")
	if !found || p != string(prefix) || len(suffix) < minLen || len(suffix) > maxLen {
		return false
	}
	for i := range len(suffix) {
		if strings.IndexByte(alphabet, suffix[i]) < 0 {
			return false
		}
	}
	return true
}

// encode128 emits 26 base32 characters. The first carries only the top three bits of the first byte.
func encode128(data [16]byte) string {
	return string([]byte{alphabet[data[0]>>5], alphabet[data[0]&31]}) + encoding.EncodeToString(data[1:])
}

func decode128(raw string) ([16]byte, error) {
	var data [16]byte
	if len(raw) != 26 || raw[0] < '0' || raw[0] > '7' {
		return data, errors.ErrInvalidArgument.New("id: invalid 128-bit length or overflow")
	}
	second := strings.IndexByte(alphabet, raw[1])
	if second < 0 {
		return data, errors.ErrInvalidArgument.New("id: invalid 128-bit encoding")
	}
	tail, err := encoding.DecodeString(raw[2:])
	if err != nil || len(tail) != 15 {
		return data, errors.ErrInvalidArgument.New("id: invalid 128-bit encoding")
	}
	data[0] = (raw[0]-'0')<<5 | byte(second)
	copy(data[1:], tail)
	return data, nil
}
