package store

import (
	"cmp"
	"encoding/binary"
	"slices"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const (
	blobVersionRaw        byte = 0x01
	blobVersionZstd       byte = 0x81
	blobCompressThreshold      = 256
)

const (
	blockFlagNativeEqID uint8 = 1 << iota
	blockFlagStepEqID
	blockFlagSenderIDEqParent
	blockFlagSenderNameEqParent
	blockFlagHasUsage
	blockFlagHasMedia
)

const (
	refFlagNativeEqParent uint8 = 1 << iota
	refFlagHasDigest8
	refFlagHasDBTableKeys
)

var (
	blobEncoderPool = sync.Pool{New: func() any {
		enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(1))
		if err != nil {
			panic(err)
		}
		return enc
	}}
	blobDecoderPool = sync.Pool{New: func() any {
		dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
		if err != nil {
			panic(err)
		}
		return dec
	}}
)

type fileKey struct {
	id  string
	gen int64
}

// EncodeBlockRefs encodes message-level SourceRefs and ordered BlockRefs into the lossless M10/M11 binary BLOB.
// It uses a dynamic string dictionary (no hardcoded role/kind/status enums) and compresses payloads > 256 B with zstd.
func EncodeBlockRefs(msgID, msgSenderID, msgSenderName string, msgRefs []SourceRef, blocks []BlockRef) ([]byte, error) {
	if len(msgRefs) == 0 && len(blocks) == 0 {
		return nil, nil
	}
	sorted := blocks
	if len(blocks) > 1 && !isBlocksSorted(blocks) {
		sorted = slices.Clone(blocks)
		slices.SortFunc(sorted, compareBlockRef)
	}

	var files []fileKey
	fileIdx := make(map[fileKey]uint64, 4)
	addFile := func(id string, gen int64) uint64 {
		k := fileKey{id: id, gen: gen}
		if idx, ok := fileIdx[k]; ok {
			return idx
		}
		idx := uint64(len(files))
		fileIdx[k] = idx
		files = append(files, k)
		return idx
	}

	// dictIdx 0 is reserved for "".
	var dict []string
	dictIdx := make(map[string]uint64, 16)
	addStr := func(s string) uint64 {
		if s == "" {
			return 0
		}
		if idx, ok := dictIdx[s]; ok {
			return idx
		}
		idx := uint64(len(dict) + 1)
		dictIdx[s] = idx
		dict = append(dict, s)
		return idx
	}

	collectRef := func(r *SourceRef) {
		addFile(r.FileID, r.Generation)
		addStr(r.Role)
		addStr(r.Kind)
		if r.Table != "" || len(r.Keys) > 0 {
			addStr(r.Table)
		}
	}
	for i := range msgRefs {
		collectRef(&msgRefs[i])
	}
	for i := range sorted {
		b := &sorted[i]
		if b.Step != b.ID {
			addStr(b.Step)
		}
		addStr(b.Type)
		addStr(b.Status)
		for j := range b.SourceRefs {
			collectRef(&b.SourceRefs[j])
		}
	}

	buf := make([]byte, 0, 64+len(sorted)*40)
	buf = binary.AppendUvarint(buf, uint64(len(files)))
	for _, f := range files {
		buf = appendLP(buf, f.id)
		buf = binary.AppendVarint(buf, f.gen)
	}
	buf = binary.AppendUvarint(buf, uint64(len(dict)))
	for _, s := range dict {
		buf = appendLP(buf, s)
	}

	encodeRef := func(parentID string, r *SourceRef) {
		var flags uint8
		if r.NativeID == parentID {
			flags |= refFlagNativeEqParent
		}
		if len(r.Digest) >= 8 {
			flags |= refFlagHasDigest8
		}
		if r.Table != "" || len(r.Keys) > 0 {
			flags |= refFlagHasDBTableKeys
		}
		buf = append(buf, flags)
		buf = binary.AppendUvarint(buf, addFile(r.FileID, r.Generation))
		buf = binary.AppendVarint(buf, r.Offset)
		buf = binary.AppendVarint(buf, r.Length)
		buf = binary.AppendUvarint(buf, uint64(max(0, r.Ordinal)))
		buf = binary.AppendUvarint(buf, addStr(r.Role))
		buf = binary.AppendUvarint(buf, addStr(r.Kind))
		buf = binary.AppendUvarint(buf, uint64(max(0, r.Selector)))
		if flags&refFlagNativeEqParent == 0 {
			buf = appendLP(buf, r.NativeID)
		}
		if flags&refFlagHasDigest8 != 0 {
			buf = append(buf, r.Digest[:8]...)
		}
		if flags&refFlagHasDBTableKeys != 0 {
			buf = binary.AppendUvarint(buf, addStr(r.Table))
			buf = binary.AppendUvarint(buf, uint64(len(r.Keys)))
			for _, k := range r.Keys {
				buf = appendLP(buf, k)
			}
		}
	}

	buf = binary.AppendUvarint(buf, uint64(len(msgRefs)))
	for i := range msgRefs {
		encodeRef(msgID, &msgRefs[i])
	}
	buf = binary.AppendUvarint(buf, uint64(len(sorted)))
	for i := range sorted {
		b := &sorted[i]
		var flags uint8
		if b.NativeID == b.ID {
			flags |= blockFlagNativeEqID
		}
		if b.Step == b.ID {
			flags |= blockFlagStepEqID
		}
		if b.SenderID == msgSenderID {
			flags |= blockFlagSenderIDEqParent
		}
		if b.SenderName == msgSenderName {
			flags |= blockFlagSenderNameEqParent
		}
		if len(b.Usage) > 0 {
			flags |= blockFlagHasUsage
		}
		if len(b.Media) > 0 {
			flags |= blockFlagHasMedia
		}
		buf = append(buf, flags)
		buf = appendLP(buf, b.ID)
		if flags&blockFlagNativeEqID == 0 {
			buf = appendLP(buf, b.NativeID)
		}
		buf = binary.AppendVarint(buf, b.Position)
		buf = binary.AppendVarint(buf, TimeToUnixNano(b.SourceTime))
		if flags&blockFlagStepEqID == 0 {
			buf = binary.AppendUvarint(buf, addStr(b.Step))
		}
		buf = binary.AppendUvarint(buf, addStr(b.Type))
		buf = binary.AppendUvarint(buf, addStr(b.Status))
		if flags&blockFlagSenderIDEqParent == 0 {
			buf = appendLP(buf, b.SenderID)
		}
		if flags&blockFlagSenderNameEqParent == 0 {
			buf = appendLP(buf, b.SenderName)
		}
		if flags&blockFlagHasUsage != 0 {
			buf = appendLPBytes(buf, b.Usage)
		}
		if flags&blockFlagHasMedia != 0 {
			buf = appendLPBytes(buf, b.Media)
		}
		buf = binary.AppendUvarint(buf, uint64(len(b.SourceRefs)))
		for j := range b.SourceRefs {
			encodeRef(b.ID, &b.SourceRefs[j])
		}
	}

	if len(buf) > blobCompressThreshold {
		enc := blobEncoderPool.Get().(*zstd.Encoder)
		out := make([]byte, 1, len(buf)/2+16)
		out[0] = blobVersionZstd
		out = enc.EncodeAll(buf, out)
		blobEncoderPool.Put(enc)
		if len(out) < len(buf)+1 {
			return out, nil
		}
	}
	out := make([]byte, 1+len(buf))
	out[0] = blobVersionRaw
	copy(out[1:], buf)
	return out, nil
}

// DecodeBlockRefs decodes a messages.block_refs BLOB back into lossless MessageRefs.
// Unknown version bytes return ErrUnknownBlobVersion.
func DecodeBlockRefs(blob []byte, msgID, msgSenderID, msgSenderName string) (MessageRefs, error) {
	if len(blob) == 0 {
		return MessageRefs{}, nil
	}
	var payload []byte
	switch blob[0] {
	case blobVersionRaw:
		payload = blob[1:]
	case blobVersionZstd:
		dec := blobDecoderPool.Get().(*zstd.Decoder)
		var err error
		payload, err = dec.DecodeAll(blob[1:], nil)
		blobDecoderPool.Put(dec)
		if err != nil {
			return MessageRefs{}, errProjection.Wrap(err, "Cannot decompress block_refs blob")
		}
	default:
		return MessageRefs{}, ErrUnknownBlobVersion.Newf("Unknown block_refs blob version 0x%02x", blob[0])
	}

	r := blobReader{data: payload}
	files := make([]fileKey, r.count())
	for i := range files {
		files[i] = fileKey{id: r.lpString(), gen: r.varint()}
	}
	dict := make([]string, r.count()+1)
	for i := 1; i < len(dict); i++ {
		dict[i] = r.lpString()
	}
	getStr := func(idx uint64) string {
		if idx >= uint64(len(dict)) {
			r.fail("block_refs dictionary index out of range")
			return ""
		}
		return dict[idx]
	}

	decodeRef := func(parentID string) SourceRef {
		flags := r.readByte()
		fIdx := r.uvarint()
		var fk fileKey
		if fIdx < uint64(len(files)) {
			fk = files[fIdx]
		} else {
			r.fail("block_refs file index out of range")
		}
		ref := SourceRef{
			FileID:     fk.id,
			Generation: fk.gen,
			Offset:     r.varint(),
			Length:     r.varint(),
			Ordinal:    int(r.uvarint()),
			Role:       getStr(r.uvarint()),
			Kind:       getStr(r.uvarint()),
			Selector:   int(r.uvarint()),
		}
		if flags&refFlagNativeEqParent != 0 {
			ref.NativeID = parentID
		} else {
			ref.NativeID = r.lpString()
		}
		if flags&refFlagHasDigest8 != 0 {
			ref.Digest = r.readFixed(8)
		}
		if flags&refFlagHasDBTableKeys != 0 {
			ref.Table = getStr(r.uvarint())
			if kCount := r.count(); kCount > 0 {
				ref.Keys = make([]string, kCount)
				for i := range ref.Keys {
					ref.Keys[i] = r.lpString()
				}
			}
		}
		return ref
	}

	var out MessageRefs
	if n := r.count(); n > 0 {
		out.MessageRefs = make([]SourceRef, n)
		for i := range out.MessageRefs {
			out.MessageRefs[i] = decodeRef(msgID)
		}
	}
	if n := r.count(); n > 0 {
		out.Blocks = make([]BlockRef, n)
		for i := range out.Blocks {
			flags := r.readByte()
			id := r.lpString()
			b := BlockRef{ID: id}
			if flags&blockFlagNativeEqID != 0 {
				b.NativeID = id
			} else {
				b.NativeID = r.lpString()
			}
			b.Position = r.varint()
			b.SourceTime = UnixNanoToTime(r.varint())
			if flags&blockFlagStepEqID != 0 {
				b.Step = id
			} else {
				b.Step = getStr(r.uvarint())
			}
			b.Type = getStr(r.uvarint())
			b.Status = getStr(r.uvarint())
			if flags&blockFlagSenderIDEqParent != 0 {
				b.SenderID = msgSenderID
			} else {
				b.SenderID = r.lpString()
			}
			if flags&blockFlagSenderNameEqParent != 0 {
				b.SenderName = msgSenderName
			} else {
				b.SenderName = r.lpString()
			}
			if flags&blockFlagHasUsage != 0 {
				b.Usage = r.lpBytes()
			}
			if flags&blockFlagHasMedia != 0 {
				b.Media = r.lpBytes()
			}
			if rc := r.count(); rc > 0 {
				b.SourceRefs = make([]SourceRef, rc)
				for j := range b.SourceRefs {
					b.SourceRefs[j] = decodeRef(b.ID)
				}
			}
			out.Blocks[i] = b
		}
	}
	if r.err != nil {
		return MessageRefs{}, r.err
	}
	return out, nil
}

func isBlocksSorted(blocks []BlockRef) bool {
	for i := 1; i < len(blocks); i++ {
		if compareBlockRef(blocks[i-1], blocks[i]) > 0 {
			return false
		}
	}
	return true
}

func compareBlockRef(a, b BlockRef) int {
	if c := cmp.Compare(a.Position, b.Position); c != 0 {
		return c
	}
	return cmp.Compare(a.ID, b.ID)
}

func appendLP(dst []byte, s string) []byte {
	return append(binary.AppendUvarint(dst, uint64(len(s))), s...)
}

func appendLPBytes(dst []byte, b []byte) []byte {
	return append(binary.AppendUvarint(dst, uint64(len(b))), b...)
}

type blobReader struct {
	data []byte
	pos  int
	err  error
}

func (r *blobReader) fail(msg string) {
	if r.err == nil {
		r.err = errProjection.New(msg)
	}
}

func (r *blobReader) readByte() byte {
	if r.err != nil || r.pos >= len(r.data) {
		r.fail("Truncated block_refs blob")
		return 0
	}
	b := r.data[r.pos]
	r.pos++
	return b
}

func (r *blobReader) uvarint() uint64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.data[r.pos:])
	if n <= 0 {
		r.fail("Corrupt uvarint in block_refs blob")
		return 0
	}
	r.pos += n
	return v
}

func (r *blobReader) count() int {
	v := r.uvarint()
	if r.err != nil || v > uint64(len(r.data)-r.pos) {
		r.fail("Invalid count in block_refs blob")
		return 0
	}
	return int(v)
}

func (r *blobReader) varint() int64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Varint(r.data[r.pos:])
	if n <= 0 {
		r.fail("Corrupt varint in block_refs blob")
		return 0
	}
	r.pos += n
	return v
}

func (r *blobReader) lpString() string {
	n := r.count()
	if r.err != nil {
		return ""
	}
	s := string(r.data[r.pos : r.pos+n])
	r.pos += n
	return s
}

func (r *blobReader) lpBytes() []byte {
	n := r.count()
	if r.err != nil {
		return nil
	}
	out := append([]byte(nil), r.data[r.pos:r.pos+n]...)
	r.pos += n
	return out
}

func (r *blobReader) readFixed(n int) []byte {
	if r.err != nil || n > len(r.data)-r.pos {
		r.fail("Truncated fixed bytes in block_refs blob")
		return nil
	}
	out := append([]byte(nil), r.data[r.pos:r.pos+n]...)
	r.pos += n
	return out
}
