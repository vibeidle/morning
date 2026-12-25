package scan

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// ErrSourceChanged means the opened file was truncated, replaced, or rewritten during a scan.
var ErrSourceChanged = errors.New("jsonl: source changed during reading")

const (
	// MaxRecordBytes limits each JSONL record to 64 MiB (D4/M14: admits 16 MiB derived images / ~21 MiB base64).
	MaxRecordBytes   = 64 << 20
	jsonlWindowBytes = 4096
	readBufSize      = 64 << 10
	maxZstdWindow    = 64 << 20
	maxZstdMemory    = 256 << 20
)

// JSONLState records a JSONL or zstd-JSONL file's incremental position and simple head/tail check hash (C5).
type JSONLState struct {
	Offset       int64
	Size         int64
	Identity     string
	HeadTailHash []byte
}

// JSONLLine is one complete LF-terminated line delivered by StreamReader.
// When Skipped is true, the line was >64 MiB or invalid JSON; Ordinal still incremented so reducers break the active turn.
type JSONLLine struct {
	Offset     int64
	Length     int64
	Ordinal    int
	Value      []byte
	Skipped    bool
	SkipReason string
}

// JSONLResult summarizes one single-pass stream read.
type JSONLResult struct {
	ModifiedAt     time.Time
	Next           JSONLState
	Rewritten      bool
	LineCount      int
	Ordinal        int
	SkippedRecords int
	ParseError     string
}

// StreamReader holds per-worker reusable buffered reader and low-memory zstd decoder (C2: no shelf[T]).
type StreamReader struct {
	buf     *bufio.Reader
	zstdDec *zstd.Decoder
}

// NewStreamReader allocates a reusable per-worker stream reader.
func NewStreamReader() *StreamReader {
	return &StreamReader{buf: bufio.NewReaderSize(nil, readBufSize)}
}

// Close releases the optional zstd decoder resources.
func (r *StreamReader) Close() {
	if r != nil && r.zstdDec != nil {
		r.zstdDec.Close()
		r.zstdDec = nil
	}
}

// ReadStream performs a single-pass streaming read of a JSONL or .zst file:
// one os.Open, simple ≤4 KiB head/tail check (C5), trailing half-line protection,
// and tolerant >64 MiB / malformed-JSON skipping with continuous ordinal incrementing (M14/D4).
func (r *StreamReader) ReadStream(
	ctx context.Context,
	path string,
	prior JSONLState,
	startOrdinal int,
	consume func(JSONLLine) error,
) (JSONLResult, error) {
	if err := ctx.Err(); err != nil {
		return JSONLResult{}, err
	}
	if r == nil {
		r = NewStreamReader()
		defer r.Close()
	}
	f, err := OpenRegularFile(path)
	if err != nil {
		return JSONLResult{}, err
	}
	defer f.Close()

	opened, err := f.Stat()
	if err != nil {
		return JSONLResult{}, err
	}
	if !opened.Mode().IsRegular() {
		return JSONLResult{}, fmt.Errorf("jsonl: path is not a regular file")
	}
	if strings.HasSuffix(strings.ToLower(path), ".zst") {
		return r.readZstdStream(ctx, path, f, opened, prior, startOrdinal, consume)
	}
	return r.readPlainStream(ctx, path, f, opened, prior, startOrdinal, consume)
}

func (r *StreamReader) readPlainStream(
	ctx context.Context, path string, f *os.File, opened os.FileInfo,
	prior JSONLState, startOrdinal int, consume func(JSONLLine) error,
) (result JSONLResult, err error) {
	identity := FileIdentity(opened)
	start, ordinal := prior.Offset, startOrdinal
	rewritten := (prior.Identity != "" || start != 0) &&
		(prior.Identity != identity || start < 0 || opened.Size() < start || opened.Size() < prior.Size)

	var windows headTailWindows
	if !rewritten && start > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], start-1); err != nil {
			return JSONLResult{}, err
		}
		windows, err = readHeadTailWindows(f, start)
		if err != nil {
			return JSONLResult{}, err
		}
		if last[0] != '\n' || !bytes.Equal(windows.hash(), prior.HeadTailHash) {
			rewritten = true
		}
	}
	if rewritten || start < 0 || start > opened.Size() {
		start, ordinal, rewritten, windows = 0, 0, true, headTailWindows{}
	}

	result = JSONLResult{
		ModifiedAt: opened.ModTime(),
		Next:       JSONLState{Offset: start, Size: opened.Size(), Identity: identity},
		Rewritten:  rewritten,
		Ordinal:    ordinal,
	}
	if opened.Size() > start {
		r.buf.Reset(io.NewSectionReader(f, start, opened.Size()-start))
		if err := r.consumeLines(ctx, start, &windows, &result, consume); err != nil {
			return result, err
		}
	}
	result.Next.HeadTailHash = windows.hash()

	current, statErr := os.Stat(path)
	if statErr != nil {
		return JSONLResult{}, statErr
	}
	if FileIdentity(current) != identity || current.Size() < opened.Size() ||
		(current.Size() == opened.Size() && !current.ModTime().Equal(opened.ModTime())) {
		return JSONLResult{}, ErrSourceChanged
	}
	if current.Size() > opened.Size() && result.Next.Offset > 0 {
		checkWin, readErr := readHeadTailWindows(f, result.Next.Offset)
		if readErr != nil {
			return JSONLResult{}, readErr
		}
		if !bytes.Equal(checkWin.hash(), result.Next.HeadTailHash) {
			return JSONLResult{}, ErrSourceChanged
		}
	}
	return result, nil
}

func (r *StreamReader) readZstdStream(
	ctx context.Context, path string, f *os.File, opened os.FileInfo,
	prior JSONLState, startOrdinal int, consume func(JSONLLine) error,
) (JSONLResult, error) {
	identity := FileIdentity(opened)
	if r.zstdDec == nil {
		dec, err := zstd.NewReader(nil,
			zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true),
			zstd.WithDecoderMaxWindow(maxZstdWindow), zstd.WithDecoderMaxMemory(maxZstdMemory),
		)
		if err != nil {
			return JSONLResult{}, err
		}
		r.zstdDec = dec
	}

	runPass := func(skipTo int64, initOrd int, isRewrite bool) (JSONLResult, bool, error) {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return JSONLResult{}, false, err
		}
		if err := r.zstdDec.Reset(f); err != nil {
			return JSONLResult{}, false, err
		}
		r.buf.Reset(r.zstdDec)

		var windows headTailWindows
		var offset int64
		if skipTo > 0 {
			var lastByte byte
			var scratch [8192]byte
			for rem := skipTo; rem > 0; {
				if err := ctx.Err(); err != nil {
					return JSONLResult{}, false, err
				}
				n, readErr := r.buf.Read(scratch[:min(rem, int64(len(scratch)))])
				if n > 0 {
					windows.add(scratch[:n])
					lastByte = scratch[n-1]
					offset += int64(n)
					rem -= int64(n)
				}
				if readErr != nil {
					return JSONLResult{}, true, nil
				}
			}
			if lastByte != '\n' || !bytes.Equal(windows.hash(), prior.HeadTailHash) {
				return JSONLResult{}, true, nil
			}
		}

		res := JSONLResult{
			ModifiedAt: opened.ModTime(),
			Next:       JSONLState{Offset: offset, Size: opened.Size(), Identity: identity},
			Rewritten:  isRewrite,
			Ordinal:    initOrd,
		}
		if err := r.consumeLines(ctx, offset, &windows, &res, consume); err != nil {
			return res, false, err
		}
		res.Next.HeadTailHash = windows.hash()
		return res, false, nil
	}

	var result JSONLResult
	var err error
	canResume := prior.Offset > 0 && prior.Identity == identity && opened.Size() >= prior.Size && len(prior.HeadTailHash) > 0
	if canResume {
		var needFull bool
		result, needFull, err = runPass(prior.Offset, startOrdinal, false)
		if err != nil {
			return JSONLResult{}, err
		}
		if needFull {
			result, _, err = runPass(0, 0, true)
		}
	} else {
		result, _, err = runPass(0, 0, true)
	}
	if err != nil {
		return JSONLResult{}, err
	}

	current, statErr := os.Stat(path)
	if statErr != nil {
		return JSONLResult{}, statErr
	}
	if FileIdentity(current) != identity || current.Size() != opened.Size() || !current.ModTime().Equal(opened.ModTime()) {
		return JSONLResult{}, ErrSourceChanged
	}
	return result, nil
}

func (r *StreamReader) consumeLines(
	ctx context.Context, offset int64, windows *headTailWindows,
	res *JSONLResult, consume func(JSONLLine) error,
) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, oversized, fullLen, headTail, readErr := readTolerantLine(r.buf, MaxRecordBytes)
		if fullLen == 0 && readErr != nil {
			if readErr == io.EOF {
				return nil
			}
			return readErr
		}
		terminated := (oversized && readErr == nil) || (!oversized && len(raw) > 0 && raw[len(raw)-1] == '\n')
		if !terminated {
			return nil
		}
		if oversized {
			windows.merge(headTail)
			res.Ordinal++
			res.SkippedRecords++
			res.ParseError = "One or more JSONL records exceeded the 64 MiB limit"
			if consume != nil {
				if err := consume(JSONLLine{Offset: offset, Length: fullLen, Ordinal: res.Ordinal, Skipped: true, SkipReason: "record_too_large"}); err != nil {
					return err
				}
			}
		} else {
			windows.add(raw)
			if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 {
				res.Ordinal++
				if !jsontext.Value(trimmed).IsValid() {
					res.SkippedRecords++
					res.ParseError = "One or more JSONL records are not valid JSON"
					if consume != nil {
						if err := consume(JSONLLine{Offset: offset, Length: fullLen, Ordinal: res.Ordinal, Skipped: true, SkipReason: "invalid_json"}); err != nil {
							return err
						}
					}
				} else {
					res.LineCount++
					if consume != nil {
						if err := consume(JSONLLine{Offset: offset, Length: fullLen, Ordinal: res.Ordinal, Value: trimmed}); err != nil {
							return err
						}
					}
				}
			}
		}
		offset += fullLen
		res.Next.Offset = offset
		if readErr != nil {
			if readErr == io.EOF {
				return nil
			}
			return readErr
		}
	}
}

func readTolerantLine(reader *bufio.Reader, limit int) (line []byte, oversized bool, totalLen int64, win headTailWindows, err error) {
	for {
		fragment, readErr := reader.ReadSlice('\n')
		if !oversized {
			if len(line)+len(fragment) > limit {
				oversized = true
				win.add(line)
				win.add(fragment)
				totalLen = int64(len(line) + len(fragment))
				line = nil
			} else {
				line = append(line, fragment...)
				totalLen = int64(len(line))
			}
		} else {
			win.add(fragment)
			totalLen += int64(len(fragment))
		}
		switch readErr {
		case nil:
			return line, oversized, totalLen, win, nil
		case bufio.ErrBufferFull:
			continue
		default:
			return line, oversized, totalLen, win, readErr
		}
	}
}

// OpenRegularFile verifies that path resolves to a regular file before opening so FIFOs and devices never block.
func OpenRegularFile(path string) (*os.File, error) {
	if _, err := regularFileInfo(path); err != nil {
		return nil, err
	}
	return OpenSharedRead(path)
}

// regularFileInfo rejects directories, FIFOs, and other special files; resolved symbolic links must also target regular files.
func regularFileInfo(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if info, err = os.Stat(path); err != nil {
			return nil, err
		}
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("jsonl: path is not a regular file")
	}
	return info, nil
}

type headTailWindows struct {
	first, last []byte
}

func (w *headTailWindows) add(raw []byte) {
	if len(raw) == 0 {
		return
	}
	if len(w.first) < jsonlWindowBytes {
		w.first = append(w.first, raw[:min(len(raw), jsonlWindowBytes-len(w.first))]...)
	}
	if len(raw) >= jsonlWindowBytes {
		w.last = append(w.last[:0], raw[len(raw)-jsonlWindowBytes:]...)
		return
	}
	if excess := len(w.last) + len(raw) - jsonlWindowBytes; excess > 0 {
		w.last = w.last[:copy(w.last, w.last[excess:])]
	}
	w.last = append(w.last, raw...)
}

func (w *headTailWindows) merge(other headTailWindows) {
	w.add(other.first)
	if len(other.last) >= jsonlWindowBytes {
		w.last = append(w.last[:0], other.last...)
	} else {
		w.add(other.last)
	}
}

func (w headTailWindows) hash() []byte {
	if len(w.first) == 0 {
		return nil
	}
	h := sha256.New()
	h.Write(w.first)
	h.Write([]byte{0})
	h.Write(w.last)
	return h.Sum(nil)[:16]
}

func readHeadTailWindows(file io.ReaderAt, offset int64) (headTailWindows, error) {
	var w headTailWindows
	if offset <= 0 {
		return w, nil
	}
	first := make([]byte, min(offset, jsonlWindowBytes))
	if _, err := file.ReadAt(first, 0); err != nil {
		return w, err
	}
	w.first = first
	if offset <= jsonlWindowBytes {
		w.last = append([]byte(nil), first...)
		return w, nil
	}
	last := make([]byte, jsonlWindowBytes)
	if _, err := file.ReadAt(last, offset-jsonlWindowBytes); err != nil {
		return w, err
	}
	w.last = last
	return w, nil
}
