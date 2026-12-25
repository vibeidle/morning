package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	json "encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"

	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
)

const (
	maxDecodedWindow = 64 << 20
	maxDecoderMemory = 256 << 20
)

// SourceDigest8 returns the 8-byte raw SHA-256 prefix for SourceRef.Digest (M11).
func SourceDigest8(raw []byte) []byte {
	sum := sha256.Sum256(raw)
	out := make([]byte, 8)
	copy(out, sum[:8])
	return out
}

// DisplayText replaces invalid UTF-8 and NUL with U+FFFD.
func DisplayText(value string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(value, "\uFFFD"), "\x00", "\uFFFD")
}

// FitText sanitizes display text, then clips at a UTF-8 boundary within the byte limit.
func FitText(value string, limit int) string {
	value = DisplayText(value)
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return strings.Clone(value[:cut])
}

// ParseTime accepts RFC3339 and RFC3339Nano timestamps, returning the zero value on parse failure.
func ParseTime(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed.UTC()
	}
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed.UTC()
	}
	return time.Time{}
}

// ParseMillis converts millisecond timestamps to UTC; nonpositive values return the zero value.
func ParseMillis(value int64) time.Time {
	if value <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(value).UTC()
}

// ParseUnixSeconds converts second-based timestamps to UTC.
func ParseUnixSeconds(value int64) time.Time {
	if value <= 0 {
		return time.Time{}
	}
	return time.Unix(value, 0).UTC()
}

// EnvRoot checks environment variables in order, calling fallback when none is set.
func EnvRoot(keys []string, fallback func() string) string {
	for _, key := range keys {
		if value := os.Getenv(key); value != "" {
			return value
		}
	}
	if fallback == nil {
		return ""
	}
	return fallback()
}

// JoinHome joins a path beneath the user's HOME, returning empty when HOME is unavailable.
func JoinHome(parts ...string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(append([]string{home}, parts...)...)
}

// Exists reports whether a path exists.
func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// IsNotExist reports whether err means path genuinely does not exist,
// never misclassifying a Windows unavailable WSL UNC error (e.g. ERROR_BAD_NETPATH 53) as absent.
func IsNotExist(path string, err error) bool {
	return err != nil && os.IsNotExist(err) && !wsl.IsUnavailableUNCError(path, err)
}

// VerifyReadableRegular opens path with non-blocking regular-file checks (O_NONBLOCK + fstat)
// to verify it is a readable regular file rather than a FIFO, device, or unreadable path.
func VerifyReadableRegular(path string) (os.FileInfo, error) {
	f, err := scan.OpenRegularFile(path)
	if err != nil {
		return nil, err
	}
	info, statErr := f.Stat()
	_ = f.Close()
	if statErr != nil {
		return nil, statErr
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("provider: path is not a regular file")
	}
	return info, nil
}

// ReadFirstJSONLine reads only the first non-empty complete JSON line from a JSONL or .zst file into dst (for Stage 1 placeholders).
func ReadFirstJSONLine(ctx context.Context, path string, dst any) error {
	f, err := scan.OpenRegularFile(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var reader io.Reader = f
	if strings.HasSuffix(strings.ToLower(path), ".zst") {
		dec, err := zstd.NewReader(f,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderLowmem(true),
			zstd.WithDecoderMaxWindow(maxDecodedWindow),
			zstd.WithDecoderMaxMemory(maxDecoderMemory),
		)
		if err != nil {
			return err
		}
		defer dec.Close()
		reader = dec
	}
	br := bufio.NewReaderSize(io.LimitReader(reader, 1<<20), 8192)
	for range 8 {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := br.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			return json.Unmarshal(trimmed, dst)
		}
		if err != nil {
			return err
		}
	}
	return io.EOF
}
