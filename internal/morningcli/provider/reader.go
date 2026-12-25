package provider

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"

	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// BodyReader extracts raw message/block bodies from source files on demand.
type BodyReader interface {
	ReadBodies(context.Context, [][]store.SourceRef) ([]channelmodel.Submessage, error)
}

// Reader combines Body-From-Source reads with indexed metadata from sessions.db.
type Reader struct {
	Bodies BodyReader
}

var queryZstdPool = sync.Pool{New: func() any {
	dec, err := zstd.NewReader(nil,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderLowmem(true),
		zstd.WithDecoderMaxWindow(maxDecodedWindow),
		zstd.WithDecoderMaxMemory(maxDecoderMemory),
	)
	if err != nil {
		panic(err)
	}
	return dec
}}

// SourceSubmessage converts a decoded provider.Block into channelmodel.Submessage body & tool data.
func SourceSubmessage(block Block) (channelmodel.Submessage, error) {
	return buildSubmessage(block, nil, 0, false, nil, "", "")
}

// Messages reads only direct message refs and "text" block refs from source files, assembling complete channelmodel.Message rows.
func (r *Reader) Messages(ctx context.Context, rows []store.MessageRow, decoded []store.MessageRefs) ([]channelmodel.Message, error) {
	if len(rows) == 0 {
		return []channelmodel.Message{}, nil
	}
	var refs [][]store.SourceRef
	direct := make(map[int]int, len(rows))
	texts := make(map[int][]int, len(rows))
	compacted := make(map[int]bool)

	for i := range rows {
		mr := decoded[i]
		if len(mr.MessageRefs) > 0 {
			direct[i] = len(refs)
			refs = append(refs, mr.MessageRefs)
		}
		for _, block := range mr.Blocks {
			if block.Type == "compaction" {
				compacted[i] = true
			}
			if block.Type != "text" {
				continue
			}
			if len(block.SourceRefs) == 0 {
				return nil, errors.ErrUpstream.New("The message block has no source reference")
			}
			texts[i] = append(texts[i], len(refs))
			refs = append(refs, block.SourceRefs)
		}
	}

	var bodies []channelmodel.Submessage
	if len(refs) > 0 {
		var err error
		bodies, err = r.Bodies.ReadBodies(ctx, refs)
		if err != nil {
			return nil, err
		}
		if len(bodies) != len(refs) {
			return nil, errors.ErrInternal.New("The source body count does not match the index")
		}
	}

	result := make([]channelmodel.Message, 0, len(rows))
	for i, row := range rows {
		var content string
		if idx, ok := direct[i]; ok {
			content = bodies[idx].Content
		} else {
			var parts []string
			for _, idx := range texts[i] {
				if bodies[idx].Content != "" {
					parts = append(parts, bodies[idx].Content)
				}
			}
			content = strings.Join(parts, "\n\n")
			if content == "" && compacted[i] {
				content = "Context compacted"
			}
		}

		var media []channelmodel.Media
		if len(row.Media) > 0 && string(row.Media) != "[]" {
			if err := json.Unmarshal(row.Media, &media); err != nil {
				return nil, err
			}
		}
		if media == nil {
			media = []channelmodel.Media{}
		}
		var children []channelmodel.SubsessionSummary
		if len(row.Subsessions) > 0 && string(row.Subsessions) != "[]" {
			if err := json.Unmarshal(row.Subsessions, &children); err != nil {
				return nil, err
			}
		}
		if children == nil {
			children = []channelmodel.SubsessionSummary{}
		}

		msg := channelmodel.Message{
			ID:              row.ID,
			SessionID:       row.OwnerID,
			SenderID:        row.SenderID,
			SenderName:      row.SenderName,
			IsSelf:          row.IsSelf,
			Time:            row.SourceTime,
			Type:            row.Type,
			Content:         content,
			Media:           media,
			Mentions:        []channelmodel.Mention{},
			Payload:         jsontext.Value(append([]byte(nil), row.TurnInfo...)),
			ReplyTo:         row.ReplyTo,
			Status:          row.Status,
			SubsessionID:    row.SubsessionID,
			Subsessions:     children,
			SubmessageCount: row.SubmessageCount,
		}
		if _, err := channel.SanitizeMessage(&msg); err != nil {
			return nil, err
		}
		result = append(result, msg)
	}
	return result, nil
}

// Submessages reads ONLY the requested page's BlockRefs from source files and restores indexed metadata.
func (r *Reader) Submessages(ctx context.Context, blocks []store.BlockRef) ([]channelmodel.Submessage, error) {
	if len(blocks) == 0 {
		return []channelmodel.Submessage{}, nil
	}
	refs := make([][]store.SourceRef, len(blocks))
	for i, b := range blocks {
		if len(b.SourceRefs) == 0 {
			return nil, errors.ErrUpstream.New("The submessage has no source reference")
		}
		refs[i] = b.SourceRefs
	}
	result, err := r.Bodies.ReadBodies(ctx, refs)
	if err != nil {
		return nil, err
	}
	if len(result) != len(blocks) {
		return nil, errors.ErrInternal.New("The source body count does not match the index")
	}
	for i, row := range blocks {
		block := &result[i]
		block.ID, block.Position, block.Step = row.ID, row.Position, row.Step
		block.Type, block.Status, block.Time = row.Type, row.Status, row.SourceTime
		block.SenderID, block.SenderName = row.SenderID, row.SenderName
		if len(row.Media) > 0 && string(row.Media) != "[]" {
			if err := json.Unmarshal(row.Media, &block.Media); err != nil {
				return nil, err
			}
		}
		if block.Media == nil {
			block.Media = []channelmodel.Media{}
		}
		block.Mentions = []channelmodel.Mention{}
		if len(row.Usage) > 0 {
			data := make(map[string]jsontext.Value)
			if len(block.Data) > 0 {
				if err := json.Unmarshal(block.Data, &data); err != nil {
					return nil, err
				}
			}
			data["usage"] = jsontext.Value(append([]byte(nil), row.Usage...))
			block.Data, err = json.Marshal(data, json.Deterministic(true))
			if err != nil {
				return nil, err
			}
		}
		if _, err := channel.SanitizeSubmessage(block); err != nil {
			return nil, err
		}
	}
	return result, nil
}

type sourceFilesKey struct{}

// SourceFiles pins source_files rows loaded in the caller's query transaction.
func SourceFiles(ctx context.Context, files map[string]store.SourceFile) context.Context {
	return context.WithValue(ctx, sourceFilesKey{}, files)
}

// ReadSourceGroups batches raw source record reads across multiple groups.
func ReadSourceGroups(ctx context.Context, st *store.Store, groups [][]store.SourceRef) ([][]jsontext.Value, error) {
	total := 0
	for _, g := range groups {
		total += len(g)
	}
	refs := make([]store.SourceRef, 0, total)
	for _, g := range groups {
		refs = append(refs, g...)
	}
	values, err := ReadSources(ctx, st, refs)
	if err != nil {
		return nil, err
	}
	out := make([][]jsontext.Value, len(groups))
	pos := 0
	for i, g := range groups {
		out[i] = values[pos : pos+len(g)]
		pos += len(g)
	}
	return out, nil
}

// ReadSources reads raw JSON lines/rows in a batch grouped by FileID, using ReadAt for plain JSONL
// and pooled low-mem zstd.Decoder in ascending offset order for .zst files.
func ReadSources(ctx context.Context, st *store.Store, refs []store.SourceRef) ([]jsontext.Value, error) {
	values := make([]jsontext.Value, len(refs))
	groups := make(map[string][]int)
	for i, ref := range refs {
		groups[ref.FileID] = append(groups[ref.FileID], i)
	}
	pinned, hasPinned := ctx.Value(sourceFilesKey{}).(map[string]store.SourceFile)
	for fileID, indices := range groups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var file store.SourceFile
		var found bool
		var err error
		if hasPinned {
			file, found = pinned[fileID]
		} else if st != nil {
			file, found, err = st.Source(ctx, fileID)
			if err != nil {
				return nil, err
			}
		}
		if !found {
			return nil, ErrSourceChanged.New("The source locator no longer exists")
		}
		for _, idx := range indices {
			if refs[idx].Generation != file.Generation {
				return nil, ErrSourceChanged.New("The source reference belongs to an older file generation")
			}
		}
		if err := readFileRefs(ctx, file, refs, indices, values); err != nil {
			return nil, err
		}
		for _, idx := range indices {
			if len(refs[idx].Digest) >= 8 && !bytes.Equal(SourceDigest8(values[idx]), refs[idx].Digest[:8]) {
				return nil, ErrSourceChanged.New("An indexed source record has been rewritten")
			}
		}
	}
	return values, nil
}

func readFileRefs(ctx context.Context, file store.SourceFile, refs []store.SourceRef, indices []int, values []jsontext.Value) error {
	f, err := scan.OpenRegularFile(file.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if file.Identity != "" && scan.FileIdentity(info) != file.Identity {
		return ErrSourceChanged.New("The source file has been replaced")
	}

	slices.SortFunc(indices, func(a, b int) int { return cmp.Compare(refs[a].Offset, refs[b].Offset) })

	if file.Format == "jsonl" {
		var lastRef store.SourceRef
		var lastVal jsontext.Value
		for _, idx := range indices {
			if err := ctx.Err(); err != nil {
				return err
			}
			ref := refs[idx]
			if !validSourceSpan(ref) {
				return fmt.Errorf("source: invalid record span")
			}
			if lastVal != nil && ref.Offset == lastRef.Offset && ref.Length == lastRef.Length {
				values[idx] = lastVal
				continue
			}
			raw := make([]byte, ref.Length)
			if _, err := f.ReadAt(raw, ref.Offset); err != nil {
				return ErrSourceChanged.Wrap(err, "Cannot read indexed JSONL span")
			}
			if raw[len(raw)-1] != '\n' {
				return ErrSourceChanged.New("An indexed line no longer ends at a complete record")
			}
			val := jsontext.Value(bytes.TrimSpace(raw))
			if !val.IsValid() {
				return ErrSourceChanged.New("An indexed JSONL record is no longer valid JSON")
			}
			values[idx] = val
			lastRef, lastVal = ref, val
		}
		return nil
	}

	if file.Format == "zstd" {
		dec := queryZstdPool.Get().(*zstd.Decoder)
		defer queryZstdPool.Put(dec)
		if err := dec.Reset(f); err != nil {
			return err
		}
		var offset int64
		var lastRef store.SourceRef
		var lastVal jsontext.Value
		for _, idx := range indices {
			if err := ctx.Err(); err != nil {
				return err
			}
			ref := refs[idx]
			if !validSourceSpan(ref) {
				return fmt.Errorf("source: invalid record span")
			}
			if lastVal != nil && ref.Offset == lastRef.Offset && ref.Length == lastRef.Length {
				values[idx] = lastVal
				continue
			}
			if ref.Offset < offset {
				return fmt.Errorf("source: overlapping record spans")
			}
			if ref.Offset > offset {
				if _, err := io.CopyN(io.Discard, dec, ref.Offset-offset); err != nil {
					return ErrSourceChanged.Wrap(err, "Cannot seek in compressed source")
				}
			}
			raw := make([]byte, ref.Length)
			if _, err := io.ReadFull(dec, raw); err != nil {
				return ErrSourceChanged.Wrap(err, "Cannot read compressed source span")
			}
			if raw[len(raw)-1] != '\n' {
				return ErrSourceChanged.New("An indexed line no longer ends at a complete record")
			}
			val := jsontext.Value(bytes.TrimSpace(raw))
			if !val.IsValid() {
				return ErrSourceChanged.New("An indexed compressed record is no longer valid JSON")
			}
			values[idx] = val
			offset = ref.Offset + ref.Length
			lastRef, lastVal = ref, val
		}
		return nil
	}
	return fmt.Errorf("source: unsupported format %q", file.Format)
}

// SourceContainsRoot confirms whether a file source still contains the referenced root session.
func SourceContainsRoot(_ context.Context, file store.SourceFile, ref store.SourceRef) (bool, error) {
	return file.NativeID == "" || file.NativeID == ref.NativeID, nil
}

func validSourceSpan(ref store.SourceRef) bool {
	return ref.Offset >= 0 && ref.Length >= 1 && ref.Length <= scan.MaxRecordBytes && ref.Offset <= math.MaxInt64-ref.Length
}
