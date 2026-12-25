package db

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	json "encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const syncSortChunkBytes = 16 << 20

type ndjsonSortEntry struct {
	key  string
	data []byte
}

// ndjsonExternalSorter sorts fixed-size chunks on disk, avoiding database collation dependencies and an in-memory set of all keys.
type ndjsonExternalSorter struct {
	ctx           context.Context
	prefix        string
	maxChunkBytes int
	chunk         []ndjsonSortEntry
	chunkBytes    int
	runs          []string
}

// newNDJSONExternalSorter creates an external sorter with bounded memory; nonpositive chunk sizes use the default.
func newNDJSONExternalSorter(ctx context.Context, prefix string, maxChunkBytes int) *ndjsonExternalSorter {
	if maxChunkBytes <= 0 {
		maxChunkBytes = syncSortChunkBytes
	}
	return &ndjsonExternalSorter{ctx: ctx, prefix: prefix, maxChunkBytes: maxChunkBytes}
}

// Add encodes and buffers a record, writing a sorted temporary file when the chunk size is reached.
func (s *ndjsonExternalSorter) Add(key string, value any) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.chunk = append(s.chunk, ndjsonSortEntry{key: key, data: data})
	s.chunkBytes += len(key) + len(data) + 1
	if s.chunkBytes >= s.maxChunkBytes {
		return s.flushRun()
	}
	return nil
}

// Finish merges all chunks and returns the final file, which the caller must remove.
func (s *ndjsonExternalSorter) Finish() (string, error) {
	if err := s.flushRun(); err != nil {
		s.Abort()
		return "", err
	}
	if len(s.runs) == 0 {
		f, err := os.OpenFile(filepath.Join(os.TempDir(), s.prefix+rand.Text()+".ndjson"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
		if err != nil {
			return "", err
		}
		path := f.Name()
		if err := f.Close(); err != nil {
			_ = os.Remove(path)
			return "", err
		}
		return path, nil
	}

	for len(s.runs) > 1 {
		next := make([]string, 0, (len(s.runs)+1)/2)
		for i := 0; i < len(s.runs); i += 2 {
			if i+1 == len(s.runs) {
				next = append(next, s.runs[i])
				continue
			}
			merged, err := mergeNDJSONRuns(s.ctx, s.prefix, s.runs[i], s.runs[i+1])
			if err != nil {
				for _, path := range next {
					_ = os.Remove(path)
				}
				s.Abort()
				return "", err
			}
			_ = os.Remove(s.runs[i])
			_ = os.Remove(s.runs[i+1])
			next = append(next, merged)
		}
		s.runs = next
	}

	path := s.runs[0]
	s.runs = nil
	return path, nil
}

// Abort releases temporary files not yet handed over and in-memory chunks.
func (s *ndjsonExternalSorter) Abort() {
	for _, path := range s.runs {
		_ = os.Remove(path)
	}
	s.runs = nil
	s.chunk = nil
	s.chunkBytes = 0
}

// flushRun sorts the current memory chunk and writes it to disk, releasing it on success.
func (s *ndjsonExternalSorter) flushRun() error {
	if len(s.chunk) == 0 {
		return nil
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	slices.SortFunc(s.chunk, func(a, b ndjsonSortEntry) int { return strings.Compare(a.key, b.key) })
	f, err := os.OpenFile(filepath.Join(os.TempDir(), s.prefix+rand.Text()+".ndjson"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	path := f.Name()
	w := bufio.NewWriter(f)
	for _, entry := range s.chunk {
		if err := s.ctx.Err(); err != nil {
			f.Close()
			_ = os.Remove(path)
			return err
		}
		if _, err := w.Write(entry.data); err != nil {
			f.Close()
			_ = os.Remove(path)
			return err
		}
		if err := w.WriteByte('\n'); err != nil {
			f.Close()
			_ = os.Remove(path)
			return err
		}
	}
	if err := w.Flush(); err != nil {
		f.Close()
		_ = os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	s.runs = append(s.runs, path)
	s.chunk = nil
	s.chunkBytes = 0
	return nil
}

type ndjsonRunRecord struct {
	key  string
	data []byte
	ok   bool
}

// readNDJSONRunRecord reads one sorted record; normal end of file returns ok=false.
func readNDJSONRunRecord(r *bufio.Reader) (ndjsonRunRecord, error) {
	line, err := r.ReadBytes('\n')
	if err != nil && err != io.EOF {
		return ndjsonRunRecord{}, err
	}
	line = bytes.TrimSuffix(line, []byte{'\n'})
	line = bytes.TrimSuffix(line, []byte{'\r'})
	if len(line) == 0 {
		if err == io.EOF {
			return ndjsonRunRecord{}, nil
		}
		return ndjsonRunRecord{}, fmt.Errorf("empty NDJSON record")
	}
	var header struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(line, &header); err != nil {
		return ndjsonRunRecord{}, err
	}
	return ndjsonRunRecord{key: header.ID, data: line, ok: true}, nil
}

// mergeNDJSONRuns merges two sorted files by key and removes incomplete output on failure.
func mergeNDJSONRuns(ctx context.Context, prefix, leftPath, rightPath string) (string, error) {
	left, err := os.Open(leftPath)
	if err != nil {
		return "", err
	}
	defer left.Close()
	right, err := os.Open(rightPath)
	if err != nil {
		return "", err
	}
	defer right.Close()
	out, err := os.OpenFile(filepath.Join(os.TempDir(), prefix+rand.Text()+".ndjson"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return "", err
	}
	outPath := out.Name()
	success := false
	defer func() {
		_ = out.Close()
		if !success {
			_ = os.Remove(outPath)
		}
	}()

	lr, rr := bufio.NewReader(left), bufio.NewReader(right)
	l, err := readNDJSONRunRecord(lr)
	if err != nil {
		return "", err
	}
	r, err := readNDJSONRunRecord(rr)
	if err != nil {
		return "", err
	}
	w := bufio.NewWriter(out)
	for l.ok || r.ok {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if !r.ok || (l.ok && l.key <= r.key) {
			if _, err := w.Write(l.data); err != nil {
				return "", err
			}
			if err := w.WriteByte('\n'); err != nil {
				return "", err
			}
			l, err = readNDJSONRunRecord(lr)
		} else {
			if _, err := w.Write(r.data); err != nil {
				return "", err
			}
			if err := w.WriteByte('\n'); err != nil {
				return "", err
			}
			r, err = readNDJSONRunRecord(rr)
		}
		if err != nil {
			return "", err
		}
	}
	if err := w.Flush(); err != nil {
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	success = true
	return outPath, nil
}
