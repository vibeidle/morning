package file

import (
	"bytes"
	"container/list"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	base "github.com/vibeidle/morning/internal/base/model"
)

const (
	defaultRangeChunkSize     int64 = 512 << 10
	defaultRangeCacheMaxBytes int64 = 32 << 20
	defaultRangeCacheTTL            = 5 * time.Minute
	defaultRangeMetaCap             = 1024
	rangeChunkFetchTimeout          = 60 * time.Second
	maxDirectPassthroughBody  int64 = 64 << 10
)

var errRangeContinuationMismatch = stderrors.New("range continuation response metadata mismatch")

type byteRangeKind int

const (
	rangeBounded byteRangeKind = iota + 1
	rangeOpen
	rangeSuffix
)

type byteRangeSpec struct {
	kind   byteRangeKind
	start  int64
	end    int64
	suffix int64
}

type rangeMetaKey struct {
	scope  string
	fileID base.FileID
}

type rangeChunkKey struct {
	scope  string
	fileID base.FileID
	index  int64
}

type rangeFileMeta struct {
	key                rangeMetaKey
	totalSize          int64
	contentType        string
	contentDisposition string
	etag               string
	lastModified       string
	cacheControl       string
	acceptRanges       string
	morningSource      string
	gen                uint64
	expiresAt          time.Time
}

type rangeChunkEntry struct {
	key          rangeChunkKey
	data         []byte
	etag         string
	lastModified string
	gen          uint64
	expiresAt    time.Time
}

type rangeChunkFetchResult struct {
	entry  *rangeChunkEntry
	meta   *rangeFileMeta
	direct *rangeDirectResponse
	bypass bool
	stale  bool
}

type rangeDirectResponse struct {
	status int
	header http.Header
	body   []byte
}

type rangeCache struct {
	mu         sync.Mutex
	chunkSize  int64
	maxBytes   int64
	ttl        time.Duration
	metaCap    int
	usedBytes  int64
	nextGen    uint64
	fileGen    map[rangeMetaKey]uint64
	active     map[rangeMetaKey]int
	metaList   *list.List
	metaMap    map[rangeMetaKey]*list.Element
	chunkList  *list.List
	chunkMap   map[rangeChunkKey]*list.Element
	fileChunks map[rangeMetaKey]map[int64]*list.Element
	flights    singleflight.Group
	now        func() time.Time
}

func newRangeCache(maxBytes int64) *rangeCache {
	if maxBytes <= 0 {
		maxBytes = defaultRangeCacheMaxBytes
	}
	return &rangeCache{
		chunkSize:  defaultRangeChunkSize,
		maxBytes:   maxBytes,
		ttl:        defaultRangeCacheTTL,
		metaCap:    defaultRangeMetaCap,
		fileGen:    make(map[rangeMetaKey]uint64),
		active:     make(map[rangeMetaKey]int),
		metaList:   list.New(),
		metaMap:    make(map[rangeMetaKey]*list.Element),
		chunkList:  list.New(),
		chunkMap:   make(map[rangeChunkKey]*list.Element),
		fileChunks: make(map[rangeMetaKey]map[int64]*list.Element),
		now:        time.Now,
	}
}

func (c *rangeCache) setMaxBytes(maxBytes int64) {
	if maxBytes <= 0 {
		maxBytes = defaultRangeCacheMaxBytes
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.maxBytes = maxBytes
	c.evictOverflowLocked()
}

func (c *rangeCache) bumpOrDeleteGenLocked(metaKey rangeMetaKey) {
	if c.active[metaKey] > 0 {
		c.nextGen++
		c.fileGen[metaKey] = c.nextGen
		return
	}
	delete(c.fileGen, metaKey)
}

func (c *rangeCache) evictScope(scope string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := make(map[rangeMetaKey]struct{})
	for metaKey := range c.fileChunks {
		if metaKey.scope == scope {
			seen[metaKey] = struct{}{}
		}
	}
	for metaKey := range c.metaMap {
		if metaKey.scope == scope {
			seen[metaKey] = struct{}{}
		}
	}
	for metaKey := range c.active {
		if metaKey.scope == scope {
			seen[metaKey] = struct{}{}
		}
	}
	for metaKey := range c.fileGen {
		if metaKey.scope == scope {
			seen[metaKey] = struct{}{}
		}
	}
	for metaKey := range seen {
		c.evictScopeFileLocked(metaKey)
		c.bumpOrDeleteGenLocked(metaKey)
	}
}

func (c *rangeCache) evictFile(fileID base.FileID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := make(map[rangeMetaKey]struct{})
	for metaKey := range c.fileChunks {
		if metaKey.fileID == fileID {
			seen[metaKey] = struct{}{}
		}
	}
	for metaKey := range c.metaMap {
		if metaKey.fileID == fileID {
			seen[metaKey] = struct{}{}
		}
	}
	for metaKey := range c.active {
		if metaKey.fileID == fileID {
			seen[metaKey] = struct{}{}
		}
	}
	for metaKey := range c.fileGen {
		if metaKey.fileID == fileID {
			seen[metaKey] = struct{}{}
		}
	}
	for metaKey := range seen {
		c.evictScopeFileLocked(metaKey)
		c.bumpOrDeleteGenLocked(metaKey)
	}
}

func (c *rangeCache) evictScopeFile(metaKey rangeMetaKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evictScopeFileLocked(metaKey)
	c.bumpOrDeleteGenLocked(metaKey)
}

func (c *rangeCache) evictScopeFileLocked(metaKey rangeMetaKey) {
	chunks := c.fileChunks[metaKey]
	for _, elem := range chunks {
		c.removeChunkElemLocked(elem)
	}
	delete(c.fileChunks, metaKey)
	if elem, ok := c.metaMap[metaKey]; ok {
		c.metaList.Remove(elem)
		delete(c.metaMap, metaKey)
	}
}

func (c *rangeCache) removeChunkElemLocked(elem *list.Element) {
	entry := elem.Value.(*rangeChunkEntry)
	c.chunkList.Remove(elem)
	delete(c.chunkMap, entry.key)
	c.usedBytes -= int64(len(entry.data))
	metaKey := rangeMetaKey{scope: entry.key.scope, fileID: entry.key.fileID}
	if chunks := c.fileChunks[metaKey]; chunks != nil {
		delete(chunks, entry.key.index)
		if len(chunks) == 0 {
			delete(c.fileChunks, metaKey)
		}
	}
}

func (c *rangeCache) evictOverflowLocked() {
	for c.usedBytes > c.maxBytes && c.chunkList.Len() > 0 {
		c.removeChunkElemLocked(c.chunkList.Back())
	}
}

func (c *rangeCache) isGenerationValid(metaKey rangeMetaKey, expectedGen uint64) bool {
	if expectedGen == 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	curGen, ok := c.fileGen[metaKey]
	if !ok || curGen != expectedGen {
		return false
	}
	elem, ok := c.metaMap[metaKey]
	if !ok {
		return false
	}
	meta := elem.Value.(*rangeFileMeta)
	if !c.now().Before(meta.expiresAt) {
		c.evictScopeFileLocked(metaKey)
		c.bumpOrDeleteGenLocked(metaKey)
		return false
	}
	return meta.gen == expectedGen
}

func (c *rangeCache) getMeta(metaKey rangeMetaKey) *rangeFileMeta {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.metaMap[metaKey]
	if !ok {
		return nil
	}
	meta := elem.Value.(*rangeFileMeta)
	if !c.now().Before(meta.expiresAt) {
		c.evictScopeFileLocked(metaKey)
		c.bumpOrDeleteGenLocked(metaKey)
		return nil
	}
	c.metaList.MoveToFront(elem)
	copied := *meta
	return &copied
}

func (c *rangeCache) lookupChunkLocked(key rangeChunkKey, now time.Time) (*rangeChunkEntry, *rangeFileMeta) {
	metaKey := rangeMetaKey{scope: key.scope, fileID: key.fileID}
	elem, ok := c.metaMap[metaKey]
	if !ok {
		return nil, nil
	}
	meta := elem.Value.(*rangeFileMeta)
	if !now.Before(meta.expiresAt) {
		c.evictScopeFileLocked(metaKey)
		c.bumpOrDeleteGenLocked(metaKey)
		return nil, nil
	}
	c.metaList.MoveToFront(elem)
	metaCopy := *meta
	curGen := c.fileGen[metaKey]
	chunkElem, ok := c.chunkMap[key]
	if !ok {
		return nil, &metaCopy
	}
	entry := chunkElem.Value.(*rangeChunkEntry)
	if !now.Before(entry.expiresAt) ||
		entry.gen != curGen ||
		entry.gen != metaCopy.gen ||
		entry.etag != metaCopy.etag ||
		entry.lastModified != metaCopy.lastModified {
		c.removeChunkElemLocked(chunkElem)
		return nil, &metaCopy
	}
	c.chunkList.MoveToFront(chunkElem)
	return entry, &metaCopy
}

func (c *rangeCache) beginChunkFlight(key rangeChunkKey) (*rangeChunkEntry, *rangeFileMeta, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, meta := c.lookupChunkLocked(key, c.now())
	if entry != nil && meta != nil {
		return entry, meta, 0
	}
	metaKey := rangeMetaKey{scope: key.scope, fileID: key.fileID}
	gen := c.fileGen[metaKey]
	if gen == 0 {
		c.nextGen++
		gen = c.nextGen
		c.fileGen[metaKey] = gen
	}
	c.active[metaKey]++
	return nil, nil, gen
}

func (c *rangeCache) endChunkFlight(metaKey rangeMetaKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active[metaKey] <= 1 {
		delete(c.active, metaKey)
		if _, inMeta := c.metaMap[metaKey]; !inMeta {
			delete(c.fileGen, metaKey)
		}
		return
	}
	c.active[metaKey]--
}

func (c *rangeCache) checkFlightChunk(key rangeChunkKey, startGen uint64) (*rangeChunkEntry, *rangeFileMeta, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	metaKey := rangeMetaKey{scope: key.scope, fileID: key.fileID}
	if c.fileGen[metaKey] != startGen {
		return nil, nil, true
	}
	entry, meta := c.lookupChunkLocked(key, c.now())
	if c.fileGen[metaKey] != startGen {
		return nil, nil, true
	}
	return entry, meta, false
}

func (c *rangeCache) storeChunk(meta rangeFileMeta, index int64, data []byte, startGen uint64) (*rangeChunkEntry, *rangeFileMeta, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	metaKey := meta.key
	if c.fileGen[metaKey] != startGen {
		return nil, nil, true
	}
	now := c.now()
	meta.expiresAt = now.Add(c.ttl)
	curGen := startGen
	if elem, ok := c.metaMap[metaKey]; ok {
		existing := elem.Value.(*rangeFileMeta)
		if validatorChanged(existing, &meta) {
			c.nextGen++
			curGen = c.nextGen
			c.fileGen[metaKey] = curGen
			c.evictScopeFileLocked(metaKey)
		} else {
			c.metaList.Remove(elem)
			delete(c.metaMap, metaKey)
		}
	}
	meta.gen = curGen
	storedMeta := meta
	metaElem := c.metaList.PushFront(&storedMeta)
	c.metaMap[metaKey] = metaElem
	for c.metaList.Len() > c.metaCap {
		back := c.metaList.Back()
		oldMeta := back.Value.(*rangeFileMeta)
		c.evictScopeFileLocked(oldMeta.key)
		c.bumpOrDeleteGenLocked(oldMeta.key)
	}

	entry := &rangeChunkEntry{
		key:          rangeChunkKey{scope: metaKey.scope, fileID: metaKey.fileID, index: index},
		data:         data,
		etag:         meta.etag,
		lastModified: meta.lastModified,
		gen:          curGen,
		expiresAt:    meta.expiresAt,
	}
	if int64(len(data)) <= c.maxBytes {
		if existing, ok := c.chunkMap[entry.key]; ok {
			c.removeChunkElemLocked(existing)
		}
		elem := c.chunkList.PushFront(entry)
		c.chunkMap[entry.key] = elem
		c.usedBytes += int64(len(data))
		if c.fileChunks[metaKey] == nil {
			c.fileChunks[metaKey] = make(map[int64]*list.Element)
		}
		c.fileChunks[metaKey][index] = elem
		c.evictOverflowLocked()
	}
	metaCopy := storedMeta
	return entry, &metaCopy, false
}

func validatorChanged(a, b *rangeFileMeta) bool {
	return a.totalSize != b.totalSize || a.etag != b.etag || a.lastModified != b.lastModified
}

func cacheControlForbidsReuse(header http.Header) bool {
	for _, value := range header.Values("Cache-Control") {
		for token := range strings.SplitSeq(value, ",") {
			name, _, _ := strings.Cut(strings.TrimSpace(token), "=")
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "no-store", "no-cache":
				return true
			}
		}
	}
	return false
}

func parseSingleByteRange(raw string) (byteRangeSpec, bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "bytes=") {
		return byteRangeSpec{}, false
	}
	spec := strings.TrimSpace(strings.TrimPrefix(raw, "bytes="))
	if spec == "" || strings.Contains(spec, ",") {
		return byteRangeSpec{}, false
	}
	before, after, ok := strings.Cut(spec, "-")
	if !ok {
		return byteRangeSpec{}, false
	}
	left := strings.TrimSpace(before)
	right := strings.TrimSpace(after)
	if left == "" && right == "" {
		return byteRangeSpec{}, false
	}
	if left == "" {
		suffix, err := strconv.ParseInt(right, 10, 64)
		if err != nil || suffix <= 0 {
			return byteRangeSpec{}, false
		}
		return byteRangeSpec{kind: rangeSuffix, suffix: suffix}, true
	}
	start, err := strconv.ParseInt(left, 10, 64)
	if err != nil || start < 0 {
		return byteRangeSpec{}, false
	}
	if right == "" {
		return byteRangeSpec{kind: rangeOpen, start: start}, true
	}
	end, err := strconv.ParseInt(right, 10, 64)
	if err != nil || end < start {
		return byteRangeSpec{}, false
	}
	return byteRangeSpec{kind: rangeBounded, start: start, end: end}, true
}

func parseContentRange(raw string) (start, end, total int64, ok bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "bytes ") {
		return 0, 0, 0, false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(raw, "bytes "))
	rangePart, totalPart, found := strings.Cut(rest, "/")
	if !found || totalPart == "*" {
		return 0, 0, 0, false
	}
	total, err := strconv.ParseInt(strings.TrimSpace(totalPart), 10, 64)
	if err != nil || total <= 0 {
		return 0, 0, 0, false
	}
	startPart, endPart, found := strings.Cut(strings.TrimSpace(rangePart), "-")
	if !found {
		return 0, 0, 0, false
	}
	start, err = strconv.ParseInt(strings.TrimSpace(startPart), 10, 64)
	if err != nil || start < 0 {
		return 0, 0, 0, false
	}
	end, err = strconv.ParseInt(strings.TrimSpace(endPart), 10, 64)
	if err != nil || end < start || end >= total {
		return 0, 0, 0, false
	}
	return start, end, total, true
}

func ifRangeMatches(ifRange, etag, lastModified string) bool {
	ifRange = strings.TrimSpace(ifRange)
	if ifRange == "" {
		return true
	}
	if strings.HasPrefix(ifRange, "W/") || strings.HasPrefix(ifRange, "w/") {
		return false
	}
	if strings.HasPrefix(ifRange, `"`) {
		return etag != "" && !strings.HasPrefix(etag, "W/") && !strings.HasPrefix(etag, "w/") && ifRange == etag
	}
	return lastModified != "" && ifRange == lastModified
}

func (c *rangeCache) tryRead(
	ctx context.Context,
	baseCtx context.Context,
	scope string,
	fileID base.FileID,
	method string,
	header http.Header,
	fetch func(context.Context, http.Header) (*http.Response, error),
) (*http.Response, bool, error) {
	if method != http.MethodGet || header == nil {
		return nil, false, nil
	}
	if header.Get("If-None-Match") != "" || header.Get("If-Modified-Since") != "" {
		return nil, false, nil
	}
	spec, ok := parseSingleByteRange(header.Get("Range"))
	if !ok {
		return nil, false, nil
	}
	ifRange := strings.TrimSpace(header.Get("If-Range"))
	metaKey := rangeMetaKey{scope: scope, fileID: fileID}
	maxWindow := 2 * c.chunkSize

	for range 3 {
		meta := c.getMeta(metaKey)
		if ifRange != "" {
			if meta == nil || !ifRangeMatches(ifRange, meta.etag, meta.lastModified) {
				return nil, false, nil
			}
		}

		var start, end int64
		switch spec.kind {
		case rangeBounded:
			if spec.end-spec.start+1 > maxWindow {
				return nil, false, nil
			}
			start, end = spec.start, spec.end
			if meta != nil {
				if start >= meta.totalSize {
					return buildRange416(meta.totalSize), true, nil
				}
				if end >= meta.totalSize {
					end = meta.totalSize - 1
				}
			}
		case rangeOpen:
			if meta == nil {
				if spec.start != 0 {
					return nil, false, nil
				}
				firstChunk, firstMeta, direct, bypass, stale, err := c.loadChunk(ctx, baseCtx, metaKey, 0, fetch)
				if err != nil {
					return nil, true, err
				}
				if stale {
					continue
				}
				if direct != nil {
					return direct.toHTTPResponse(), true, nil
				}
				if bypass || firstMeta == nil || firstMeta.totalSize <= 0 {
					return nil, false, nil
				}
				if firstMeta.totalSize <= c.chunkSize {
					if int64(len(firstChunk.data)) != firstMeta.totalSize {
						return nil, false, nil
					}
					return buildRange206(firstMeta, 0, firstMeta.totalSize-1, firstChunk.data), true, nil
				}
				if int64(len(firstChunk.data)) != c.chunkSize {
					return nil, false, nil
				}
				reader := &rangeTailReader{
					ctx:        ctx,
					cache:      c,
					metaKey:    metaKey,
					metaGen:    firstMeta.gen,
					meta:       firstMeta,
					nextOffset: c.chunkSize,
					prefix:     firstChunk.data,
					remaining:  firstMeta.totalSize - c.chunkSize,
					fetch:      fetch,
				}
				return buildRange206Stream(firstMeta, 0, firstMeta.totalSize-1, reader), true, nil
			}
			if spec.start >= meta.totalSize {
				return buildRange416(meta.totalSize), true, nil
			}
			if meta.totalSize-spec.start > maxWindow {
				return nil, false, nil
			}
			start, end = spec.start, meta.totalSize-1
		case rangeSuffix:
			if meta == nil || spec.suffix > maxWindow {
				return nil, false, nil
			}
			start = max(0, meta.totalSize-spec.suffix)
			end = meta.totalSize - 1
		default:
			return nil, false, nil
		}

		prevMeta := meta
		firstIdx := start / c.chunkSize
		firstChunk, firstMeta, direct, bypass, stale, err := c.loadChunk(ctx, baseCtx, metaKey, firstIdx, fetch)
		if err != nil {
			return nil, true, err
		}
		if stale {
			continue
		}
		if direct != nil {
			if direct.status == http.StatusRequestedRangeNotSatisfiable && prevMeta != nil {
				c.evictScopeFile(metaKey)
				return nil, false, nil
			}
			return direct.toHTTPResponse(), true, nil
		}
		if bypass || firstMeta == nil {
			return nil, false, nil
		}
		if prevMeta != nil && (prevMeta.gen != firstMeta.gen || validatorChanged(prevMeta, firstMeta)) {
			continue
		}
		meta = firstMeta
		if ifRange != "" && !ifRangeMatches(ifRange, meta.etag, meta.lastModified) {
			return nil, false, nil
		}
		if start >= meta.totalSize {
			return buildRange416(meta.totalSize), true, nil
		}
		resolvedEnd := min(end, meta.totalSize-1)
		lastIdx := resolvedEnd / c.chunkSize
		if lastIdx == firstIdx {
			chunkOffset := start - firstIdx*c.chunkSize
			chunkEnd := resolvedEnd - firstIdx*c.chunkSize + 1
			if chunkOffset < 0 || chunkEnd > int64(len(firstChunk.data)) {
				return nil, false, nil
			}
			return buildRange206(meta, start, resolvedEnd, firstChunk.data[chunkOffset:chunkEnd]), true, nil
		}

		out := make([]byte, 0, resolvedEnd-start+1)
		chunkOffset := start - firstIdx*c.chunkSize
		if chunkOffset < 0 || chunkOffset > int64(len(firstChunk.data)) {
			return nil, false, nil
		}
		out = append(out, firstChunk.data[chunkOffset:]...)
		retry := false
		for idx := firstIdx + 1; idx <= lastIdx; idx++ {
			nextChunk, nextMeta, nextDirect, nextBypass, nextStale, err := c.loadChunk(ctx, baseCtx, metaKey, idx, fetch)
			if err != nil {
				return nil, true, err
			}
			if nextStale {
				retry = true
				break
			}
			if nextDirect != nil {
				if nextDirect.status == http.StatusRequestedRangeNotSatisfiable {
					c.evictScopeFile(metaKey)
					return nil, false, nil
				}
				return nextDirect.toHTTPResponse(), true, nil
			}
			if nextBypass || nextMeta == nil {
				return nil, false, nil
			}
			if meta.gen != nextMeta.gen || validatorChanged(meta, nextMeta) {
				retry = true
				break
			}
			chunkStartByte := idx * c.chunkSize
			takeEnd := min(resolvedEnd-chunkStartByte+1, int64(len(nextChunk.data)))
			if takeEnd <= 0 {
				return nil, false, nil
			}
			out = append(out, nextChunk.data[:takeEnd]...)
		}
		if retry {
			continue
		}
		if int64(len(out)) != resolvedEnd-start+1 {
			return nil, false, nil
		}
		return buildRange206(meta, start, resolvedEnd, out), true, nil
	}
	return nil, false, nil
}

func (c *rangeCache) loadChunk(
	ctx context.Context,
	baseCtx context.Context,
	metaKey rangeMetaKey,
	index int64,
	fetch func(context.Context, http.Header) (*http.Response, error),
) (*rangeChunkEntry, *rangeFileMeta, *rangeDirectResponse, bool, bool, error) {
	chunkKey := rangeChunkKey{scope: metaKey.scope, fileID: metaKey.fileID, index: index}
	entry, meta, startGen := c.beginChunkFlight(chunkKey)
	if entry != nil && meta != nil {
		return entry, meta, nil, false, false, nil
	}
	sfKey := fmt.Sprintf("%s\x00%s\x00%d\x00%d", metaKey.scope, metaKey.fileID, startGen, index)
	ch := c.flights.DoChan(sfKey, func() (any, error) {
		cachedEntry, cachedMeta, stale := c.checkFlightChunk(chunkKey, startGen)
		if stale {
			return &rangeChunkFetchResult{stale: true}, nil
		}
		if cachedEntry != nil && cachedMeta != nil {
			return &rangeChunkFetchResult{entry: cachedEntry, meta: cachedMeta}, nil
		}
		workParent := baseCtx
		if workParent == nil {
			workParent = context.WithoutCancel(ctx)
		}
		fetchCtx, cancel := context.WithTimeout(workParent, rangeChunkFetchTimeout)
		defer cancel()
		chunkStart := index * c.chunkSize
		chunkEnd := chunkStart + c.chunkSize - 1
		reqHeader := http.Header{"Range": {fmt.Sprintf("bytes=%d-%d", chunkStart, chunkEnd)}}
		resp, err := fetch(fetchCtx, reqHeader)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			body, err := io.ReadAll(io.LimitReader(resp.Body, maxDirectPassthroughBody+1))
			if err != nil {
				return nil, err
			}
			if int64(len(body)) > maxDirectPassthroughBody {
				return &rangeChunkFetchResult{bypass: true}, nil
			}
			return &rangeChunkFetchResult{
				direct: &rangeDirectResponse{
					status: resp.StatusCode,
					header: resp.Header.Clone(),
					body:   body,
				},
			}, nil
		}
		if cacheControlForbidsReuse(resp.Header) {
			c.evictScopeFile(metaKey)
			return &rangeChunkFetchResult{bypass: true}, nil
		}
		if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Content-Encoding") != "" {
			return &rangeChunkFetchResult{bypass: true}, nil
		}
		gotStart, gotEnd, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		expectedEnd := min(chunkStart+c.chunkSize-1, total-1)
		if !ok || gotStart != chunkStart || gotEnd != expectedEnd {
			return &rangeChunkFetchResult{bypass: true}, nil
		}
		wantLen := gotEnd - gotStart + 1
		data, err := io.ReadAll(io.LimitReader(resp.Body, c.chunkSize+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) != wantLen {
			return &rangeChunkFetchResult{bypass: true}, nil
		}
		acceptRanges := resp.Header.Get("Accept-Ranges")
		if acceptRanges == "" {
			acceptRanges = "bytes"
		}
		fileMeta := rangeFileMeta{
			key:                metaKey,
			totalSize:          total,
			contentType:        resp.Header.Get("Content-Type"),
			contentDisposition: resp.Header.Get("Content-Disposition"),
			etag:               resp.Header.Get("ETag"),
			lastModified:       resp.Header.Get("Last-Modified"),
			cacheControl:       resp.Header.Get("Cache-Control"),
			acceptRanges:       acceptRanges,
			morningSource:      resp.Header.Get("X-Morning-Source"),
		}
		storedEntry, storedMeta, stale := c.storeChunk(fileMeta, index, data, startGen)
		if stale {
			return &rangeChunkFetchResult{stale: true}, nil
		}
		return &rangeChunkFetchResult{entry: storedEntry, meta: storedMeta}, nil
	})
	select {
	case <-ctx.Done():
		go func() {
			<-ch
			c.endChunkFlight(metaKey)
		}()
		return nil, nil, nil, false, false, ctx.Err()
	case res := <-ch:
		c.endChunkFlight(metaKey)
		if res.Err != nil {
			return nil, nil, nil, false, false, res.Err
		}
		out := res.Val.(*rangeChunkFetchResult)
		return out.entry, out.meta, out.direct, out.bypass, out.stale, nil
	}
}

func (d *rangeDirectResponse) toHTTPResponse() *http.Response {
	h := d.header.Clone()
	if h == nil {
		h = http.Header{}
	}
	var body io.ReadCloser = http.NoBody
	if len(d.body) > 0 {
		body = io.NopCloser(bytes.NewReader(d.body))
	}
	return &http.Response{
		StatusCode:    d.status,
		Status:        fmt.Sprintf("%d %s", d.status, http.StatusText(d.status)),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		ContentLength: int64(len(d.body)),
		Body:          body,
	}
}

func buildRange416(totalSize int64) *http.Response {
	h := http.Header{
		"Content-Range": {fmt.Sprintf("bytes */%d", totalSize)},
		"Accept-Ranges": {"bytes"},
	}
	return &http.Response{
		StatusCode:    http.StatusRequestedRangeNotSatisfiable,
		Status:        "416 Requested Range Not Satisfiable",
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		ContentLength: 0,
		Body:          http.NoBody,
	}
}

func buildRange206(meta *rangeFileMeta, start, end int64, data []byte) *http.Response {
	return buildRange206Stream(meta, start, end, io.NopCloser(bytes.NewReader(data)))
}

func buildRange206Stream(meta *rangeFileMeta, start, end int64, body io.ReadCloser) *http.Response {
	length := end - start + 1
	h := http.Header{
		"Content-Range":  {fmt.Sprintf("bytes %d-%d/%d", start, end, meta.totalSize)},
		"Content-Length": {strconv.FormatInt(length, 10)},
		"Accept-Ranges":  {"bytes"},
	}
	if meta.contentType != "" {
		h.Set("Content-Type", meta.contentType)
	}
	if meta.contentDisposition != "" {
		h.Set("Content-Disposition", meta.contentDisposition)
	}
	if meta.etag != "" {
		h.Set("ETag", meta.etag)
	}
	if meta.lastModified != "" {
		h.Set("Last-Modified", meta.lastModified)
	}
	if meta.cacheControl != "" {
		h.Set("Cache-Control", meta.cacheControl)
	}
	if meta.acceptRanges != "" {
		h.Set("Accept-Ranges", meta.acceptRanges)
	}
	if meta.morningSource != "" {
		h.Set("X-Morning-Source", meta.morningSource)
	}
	return &http.Response{
		StatusCode:    http.StatusPartialContent,
		Status:        "206 Partial Content",
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		ContentLength: length,
		Body:          body,
	}
}

type rangeTailReader struct {
	ctx        context.Context
	cache      *rangeCache
	metaKey    rangeMetaKey
	metaGen    uint64
	meta       *rangeFileMeta
	nextOffset int64
	prefix     []byte
	prefixPos  int
	remaining  int64
	fetch      func(context.Context, http.Header) (*http.Response, error)
	tail       io.ReadCloser
	closed     bool
	err        error
}

func (r *rangeTailReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, io.ErrClosedPipe
	}
	if r.err != nil {
		return 0, r.err
	}
	if r.prefixPos < len(r.prefix) {
		n := copy(p, r.prefix[r.prefixPos:])
		r.prefixPos += n
		return n, nil
	}
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	if r.tail == nil {
		if err := r.ctx.Err(); err != nil {
			r.err = err
			return 0, err
		}
		if r.cache != nil && !r.cache.isGenerationValid(r.metaKey, r.metaGen) {
			r.err = errRangeContinuationMismatch
			return 0, r.err
		}
		resp, err := r.fetch(r.ctx, http.Header{"Range": {fmt.Sprintf("bytes=%d-", r.nextOffset)}})
		if err != nil {
			r.err = err
			return 0, err
		}
		gotStart, gotEnd, gotTotal, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if resp.StatusCode != http.StatusPartialContent ||
			resp.Header.Get("Content-Encoding") != "" ||
			!ok ||
			gotStart != r.nextOffset ||
			gotEnd != r.meta.totalSize-1 ||
			gotTotal != r.meta.totalSize ||
			(resp.ContentLength >= 0 && resp.ContentLength != r.remaining) ||
			resp.Header.Get("ETag") != r.meta.etag ||
			resp.Header.Get("Last-Modified") != r.meta.lastModified {
			_ = resp.Body.Close()
			if r.cache != nil && r.cache.isGenerationValid(r.metaKey, r.metaGen) {
				r.cache.evictScopeFile(r.metaKey)
			}
			r.err = errRangeContinuationMismatch
			return 0, r.err
		}
		if r.cache != nil && !r.cache.isGenerationValid(r.metaKey, r.metaGen) {
			_ = resp.Body.Close()
			r.err = errRangeContinuationMismatch
			return 0, r.err
		}
		r.tail = resp.Body
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.tail.Read(p)
	r.remaining -= int64(n)
	if err == io.EOF {
		if r.remaining > 0 {
			r.err = io.ErrUnexpectedEOF
			return n, r.err
		}
		return n, io.EOF
	}
	if err != nil {
		r.err = err
		return n, err
	}
	return n, nil
}

func (r *rangeTailReader) Close() error {
	r.closed = true
	if r.tail != nil {
		err := r.tail.Close()
		r.tail = nil
		return err
	}
	return nil
}
