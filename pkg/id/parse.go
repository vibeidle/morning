package id

import (
	"crypto/rand"
	"strings"
	"uuid"

	"github.com/vibeidle/morning/pkg/errors"
)

// Prefix is a resource prefix; domains define concrete resource constants and named IDs.
type Prefix string

// TypedID constrains named strings with a prefix declaration for generic validation at domain or protocol boundaries.
type TypedID interface {
	~string
	// IDPrefix returns the resource prefix defined by the domain for this type.
	IDPrefix() Prefix
}

// ValidPrefix checks prefix syntax without maintaining a global business resource registry.
// Domain-specific strong types bind resource prefixes to formats.
func ValidPrefix(prefix Prefix) bool {
	if len(prefix) < 1 || len(prefix) > 63 {
		return false
	}
	for i := range len(prefix) {
		if prefix[i] < 'a' || prefix[i] > 'z' {
			return false
		}
	}
	return true
}

// Parse splits an ID at the first underscore without checking prefix registration, suffix content, or length.
func Parse(raw string) (Prefix, string, error) {
	prefix, suffix, found := strings.Cut(raw, "_")
	if !found || prefix == "" {
		return "", "", errors.ErrInvalidArgument.New("id: missing or empty prefix")
	}
	return Prefix(prefix), suffix, nil
}

// HasPrefix checks only the prefix and separator, not full ID validity.
func HasPrefix(raw string, prefix Prefix) bool {
	return strings.HasPrefix(raw, string(prefix)+"_")
}

// ParseStrict checks this resource's prefix, length, Crockford characters, and 128-bit overflow.
// It accepts uppercase and O/I/L aliases and returns the original suffix; use ValidShort / ValidTypeID for canonical form and UUID bit validation.
func ParseStrict(raw string, expected Prefix, kind Kind) (Prefix, string, error) {
	prefix, suffix, err := Parse(raw)
	if err != nil {
		return "", "", err
	}
	if !ValidPrefix(expected) || (kind != Short && kind != TypeID) || prefix != expected {
		return "", "", errors.ErrInvalidArgument.New("id: resource prefix or kind mismatch")
	}
	length := 13
	if kind == TypeID {
		length = 26
	}
	if len(suffix) != length {
		return "", "", errors.ErrInvalidArgument.New("id: invalid suffix length")
	}
	normalized, err := normalize(suffix)
	if err != nil {
		return "", "", err
	}
	if kind == TypeID {
		if _, err := decode128(normalized); err != nil {
			return "", "", err
		}
	}
	return prefix, suffix, nil
}

// Encode encodes arbitrary bytes as lowercase Crockford Base32 with trailing zero bits and no equals padding.
func Encode(data []byte) string { return encoding.EncodeToString(data) }

// Encode128 encodes a 128-bit big-endian integer as 26 characters with two leading zero bits.
func Encode128(data [16]byte) string { return encode128(data) }

// Decode128 decodes 26-character Crockford Base32, accepting uppercase and tolerant O/I/L aliases.
// It decodes any 128-bit value without requiring UUIDv7.
func Decode128(raw string) ([16]byte, error) {
	normalized, err := normalize(raw)
	if err != nil {
		return [16]byte{}, err
	}
	return decode128(normalized)
}

func normalize(raw string) (string, error) {
	data := []byte(raw)
	for i, ch := range data {
		if ch >= 'A' && ch <= 'Z' {
			ch += 'a' - 'A'
		}
		switch ch {
		case 'o':
			ch = '0'
		case 'i', 'l':
			ch = '1'
		}
		if strings.IndexByte(alphabet, ch) < 0 {
			return "", errors.ErrInvalidArgument.New("id: invalid Crockford character")
		}
		data[i] = ch
	}
	return string(data), nil
}

// New generates a short random ID; invalid prefixes in code panic.
func New(prefix Prefix) string {
	raw, err := NewSafe(prefix)
	if err != nil {
		panic(err)
	}
	return raw
}

// NewSafe generates a short random ID, returning an error for invalid dynamic prefixes.
func NewSafe(prefix Prefix) (string, error) {
	if !ValidPrefix(prefix) {
		return "", errors.ErrInvalidArgument.New("id: invalid prefix")
	}
	var data [8]byte
	rand.Read(data[:])
	return string(prefix) + "_" + encoding.EncodeToString(data[:]), nil
}

// NewTypeID generates a TypeID (UUIDv7); invalid prefixes in code panic.
func NewTypeID(prefix Prefix) string {
	raw, err := NewTypeIDSafe(prefix)
	if err != nil {
		panic(err)
	}
	return raw
}

// NewTypeIDSafe generates a TypeID, returning an error for invalid dynamic prefixes.
func NewTypeIDSafe(prefix Prefix) (string, error) {
	if !ValidPrefix(prefix) {
		return "", errors.ErrInvalidArgument.New("id: invalid prefix")
	}
	return string(prefix) + "_" + encode128(uuid.NewV7()), nil
}

// NewRandom generates a prefix + "_" + length lowercase Crockford Base32 random characters; invalid inputs panic.
func NewRandom(prefix Prefix, length int) string {
	raw, err := NewRandomSafe(prefix, length)
	if err != nil {
		panic(err)
	}
	return raw
}

// NewRandomSafe generates a prefix + "_" + length lowercase Crockford Base32 random characters.
func NewRandomSafe(prefix Prefix, length int) (string, error) {
	if !ValidPrefix(prefix) || length < 1 || length > 64 {
		return "", errors.ErrInvalidArgument.New("id: invalid prefix or length")
	}
	buf := make([]byte, length)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	for i, b := range buf {
		buf[i] = alphabet[b&31]
	}
	return string(prefix) + "_" + string(buf), nil
}
