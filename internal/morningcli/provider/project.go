package provider

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// maxSenderAgentBytes limits subagent names used in sender identity keys.
	maxSenderAgentBytes = 128
	// SessionContentBytes limits stored session previews.
	SessionContentBytes = 4096
)

// UserSenderID returns the local account's sender identity key in coding agent sessions.
func UserSenderID(account string) string { return "user:" + account }

func assistantSenderID(agent, name string) string {
	id := "agent:" + agent
	if name != "" {
		id += "/" + name
	}
	return id
}

func senderAgentName(thread *Thread, rootNative string) string {
	if thread.NativeID == rootNative {
		return ""
	}
	return FitText(strings.TrimSpace(thread.Name), maxSenderAgentBytes)
}

func agentDisplayName(agent string) string {
	runes := []rune(strings.TrimSpace(agent))
	if len(runes) == 0 {
		return "Agent"
	}
	return strings.ToUpper(string(runes[0])) + string(runes[1:])
}

// utcTimes guarantees all marshaled time.Time values in sessions.db and wire snapshots are UTC.
var utcTimes = json.WithMarshalers(json.MarshalFunc(func(t time.Time) ([]byte, error) {
	return json.Marshal(t.UTC())
}))

// ProjectionCache caches immutable projected MessageWrite outputs for finalized inputs and turns
// so warm trailing appends avoid re-sanitizing and re-hashing unchanged historical messages.
type ProjectionCache struct {
	inputs map[projCacheKey]cachedInputProj
	turns  map[projCacheKey]cachedTurnProj
}

type projCacheKey struct {
	threadNativeID string
	index          int
}

type cachedInputProj struct {
	nativeID     string
	visibleID    string
	subsessionID string
	isOrphan     bool
	oldArchive   bool
	accountID    string
	sourceTime   time.Time
	textLen      int
	textHash     [32]byte
	msg          store.MessageWrite
}

type cachedTurnProj struct {
	nativeID      string
	visibleID     string
	subsessionID  string
	isOrphan      bool
	oldArchive    bool
	replyTo       string
	inputTime     time.Time
	senderID      string
	senderName    string
	subsJSON      string
	subsTruncated bool
	msg           store.MessageWrite
}

func sourceRefsEqual(a, b []store.SourceRef) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].FileID != b[i].FileID ||
			a[i].Generation != b[i].Generation ||
			a[i].Offset != b[i].Offset ||
			a[i].Ordinal != b[i].Ordinal ||
			a[i].Length != b[i].Length ||
			a[i].NativeID != b[i].NativeID ||
			a[i].Kind != b[i].Kind ||
			a[i].Role != b[i].Role ||
			a[i].Selector != b[i].Selector ||
			a[i].Table != b[i].Table ||
			!bytes.Equal(a[i].Digest, b[i].Digest) ||
			!slices.Equal(a[i].Keys, b[i].Keys) {
			return false
		}
	}
	return true
}

// NewProjectionCache creates an empty warm projection cache.
func NewProjectionCache() *ProjectionCache {
	return &ProjectionCache{
		inputs: make(map[projCacheKey]cachedInputProj),
		turns:  make(map[projCacheKey]cachedTurnProj),
	}
}

// Clone returns a shallow copy of the cache maps so candidate warm parses never mutate committed cache state.
func (c *ProjectionCache) Clone() *ProjectionCache {
	if c == nil {
		return NewProjectionCache()
	}
	return &ProjectionCache{
		inputs: maps.Clone(c.inputs),
		turns:  maps.Clone(c.turns),
	}
}

// ProjectSession projects a provider.Session directly into a typed store.SessionWrite and optional PendingMedia
// without touching SQLite or performing 4x JSON round-trips.
// When needSnapshots is true, TransientSnapshot carries the full wire JSON in memory for live event emission.
func ProjectSession(session *Session, accountID string, needSnapshots bool) (*store.SessionWrite, []scan.PendingMedia, error) {
	return ProjectSessionWithCache(session, accountID, needSnapshots, nil, nil)
}

// ProjectSessionWithCache projects a provider.Session while reusing cached immutable MessageWrite entries
// for finalized inputs and turns (index < finalizedTurns[thread.NativeID]) on warm trailing appends.
func ProjectSessionWithCache(
	session *Session,
	accountID string,
	needSnapshots bool,
	cache *ProjectionCache,
	finalizedTurns map[string]int,
) (*store.SessionWrite, []scan.PendingMedia, error) {
	if session == nil || session.Root() == nil {
		return nil, nil, nil
	}
	rootID, err := sourceID(session.Agent+":", NativeKey(session.NativeID), session.SourceRefs)
	if err != nil {
		return nil, nil, err
	}
	threads := orderThreads(session)
	threadIDs := make(map[string]string, len(threads))
	depth := make(map[string]int, len(threads))
	parentIDs := make(map[string]string, len(threads))
	for _, thread := range threads {
		if thread.NativeID == session.NativeID {
			threadIDs[thread.NativeID] = rootID
			continue
		}
		visible, err := sourceID("", NativeKey(thread.NativeID), thread.SourceRefs)
		if err != nil {
			return nil, nil, err
		}
		threadIDs[thread.NativeID] = visible
	}
	for _, thread := range threads {
		if thread.NativeID == session.NativeID {
			continue
		}
		if parent, ok := threadIDs[thread.ParentNativeID]; ok && thread.ParentNativeID != thread.NativeID {
			parentIDs[thread.NativeID] = parent
			depth[thread.NativeID] = depth[thread.ParentNativeID] + 1
		}
	}

	inputIDs := make(map[string]string)
	inputTimes := make(map[string]time.Time)
	for _, thread := range threads {
		for _, input := range thread.Inputs {
			if !input.Time.IsZero() {
				inputTimes[input.NativeID] = input.Time
			}
			visible, err := sourceID("", input.NativeID, identityReferences(input.IdentityRef, input.SourceRefs))
			if err != nil {
				return nil, nil, err
			}
			inputIDs[input.NativeID] = visible
		}
	}

	sessionPayload, err := buildSessionPayload(session)
	if err != nil {
		return nil, nil, err
	}
	write := &store.SessionWrite{
		OwnerID:         rootID,
		NativeID:        session.NativeID,
		CWD:             DisplayText(session.CWD),
		IndexingState:   "indexed",
		LastMessageTime: session.UpdatedAt,
		Content:         session.Content,
		Payload:         sessionPayload,
		SourceRefs:      session.SourceRefs,
		OldArchive:      session.OldArchive,
	}

	replyCounts := make(map[string]int, len(threads))
	lastReply := make(map[string]time.Time, len(threads))
	summaries := make(map[string][]subsessionSummary)
	orphanThread := make(map[string]bool, len(threads))

	for _, thread := range threads {
		replyCounts[thread.NativeID] = len(thread.Inputs) + len(thread.Turns)
		lastReply[thread.NativeID] = lastReplyTime(thread)
		if thread.NativeID == session.NativeID {
			continue
		}
		if thread.AnchorNativeID == "" || thread.OrphanReason != "" {
			orphanThread[thread.NativeID] = true
			continue
		}
		summaries[thread.AnchorNativeID] = append(summaries[thread.AnchorNativeID], subsessionSummary{
			ID:            threadIDs[thread.NativeID],
			Name:          fitName(thread.Name),
			ReplyCount:    replyCounts[thread.NativeID],
			LastReplyTime: lastReply[thread.NativeID],
			CreatedAt:     thread.CreatedAt,
		})
	}

	messageIDs := make(map[string]string)
	var pendingMedia []scan.PendingMedia

	emptyArr := []byte("[]")
	userSenderID := UserSenderID(accountID)

	for _, thread := range threads {
		threadID := threadIDs[thread.NativeID]
		subsessionID := ""
		isOrphan := false
		if thread.NativeID != session.NativeID {
			subsessionID = threadID
			isOrphan = orphanThread[thread.NativeID]
		}
		for idx, input := range thread.Inputs {
			visible := inputIDs[input.NativeID]
			messageIDs[input.NativeID] = visible
			oldArch := session.OldArchive || input.OldArchive

			var inputTextHash [32]byte
			hasInputTextHash := false
			if cache != nil && len(input.Media) == 0 {
				ck := projCacheKey{threadNativeID: thread.NativeID, index: idx}
				if cached, ok := cache.inputs[ck]; ok &&
					cached.nativeID == input.NativeID &&
					cached.visibleID == visible &&
					cached.subsessionID == subsessionID &&
					cached.isOrphan == isOrphan &&
					cached.oldArchive == oldArch &&
					cached.accountID == accountID &&
					cached.sourceTime.Equal(input.Time) &&
					cached.textLen == len(input.Text) &&
					sourceRefsEqual(cached.msg.SourceRefs, input.SourceRefs) {
					inputTextHash = sha256.Sum256([]byte(input.Text))
					hasInputTextHash = true
					if cached.textHash == inputTextHash {
						write.Messages = append(write.Messages, cached.msg)
						continue
					}
				}
			}

			content, truncated := sanitizeContent(input.Text)
			var turnInfo []byte
			if truncated {
				turnInfo = []byte(`{"truncated":true}`)
			}
			msgType := channelmodel.MessageTypeText
			if content == "" && len(input.Media) > 0 {
				msgType = channelmodel.MessageTypeImage
			}
			var textBytes int64
			if msgType == channelmodel.MessageTypeText {
				textBytes = int64(len(content))
			}

			msgIdx := len(write.Messages)
			hasPending := false
			for i, med := range input.Media {
				native := med.NativeID
				if native == "" {
					native = input.NativeID + "." + strconv.Itoa(i)
				}
				pendingMedia = append(pendingMedia, scan.PendingMedia{
					MessageIndex: msgIdx,
					BlockIndex:   -1,
					NativeID:     native,
					Name:         med.Name,
					MIMEType:     med.MIMEType,
					Data:         med.Data,
				})
				hasPending = true
			}

			mw := store.MessageWrite{
				ID:           visible,
				SubsessionID: subsessionID,
				SourceTime:   input.Time,
				SenderID:     userSenderID,
				SenderName:   accountID,
				IsSelf:       true,
				Type:         msgType,
				TextBytes:    textBytes,
				TurnInfo:     turnInfo,
				Media:        emptyArr,
				Subsessions:  emptyArr,
				SourceRefs:   input.SourceRefs,
				OldArchive:   oldArch,
				Orphan:       isOrphan,
			}
			baseVer := computeMessageBaseVersion(&mw, input.Text, nil)
			if hasPending {
				mw.ContentVersion = baseVer
			} else {
				mw.ContentVersion = mixMediaVersion(baseVer, mw.Type, mw.Media, nil)
			}
			if cache != nil && !hasPending {
				if !hasInputTextHash {
					inputTextHash = sha256.Sum256([]byte(input.Text))
				}
				cache.inputs[projCacheKey{threadNativeID: thread.NativeID, index: idx}] = cachedInputProj{
					nativeID:     input.NativeID,
					visibleID:    visible,
					subsessionID: subsessionID,
					isOrphan:     isOrphan,
					oldArchive:   oldArch,
					accountID:    accountID,
					sourceTime:   input.Time,
					textLen:      len(input.Text),
					textHash:     inputTextHash,
					msg:          mw,
				}
			}
			if needSnapshots {
				snap, err := buildTransientSnapshot(rootID, &mw, content, nil)
				if err != nil {
					return nil, nil, err
				}
				mw.TransientSnapshot = snap
			}
			write.Messages = append(write.Messages, mw)
		}

		senderID := assistantSenderID(session.Agent, senderAgentName(thread, session.NativeID))
		finalLimit := 0
		if finalizedTurns != nil {
			finalLimit = finalizedTurns[thread.NativeID]
		}
		for idx := range thread.Turns {
			turn := &thread.Turns[idx]
			visible, err := sourceID("", turn.NativeID, turnReferences(turn))
			if err != nil {
				return nil, nil, err
			}
			messageIDs[turn.NativeID] = visible
			replyTo := inputIDs[turn.ReplyToNative]
			oldArch := session.OldArchive || turn.OldArchive

			rawChildren := summaries[turn.NativeID]
			var children subsessionSummaries
			var subsJSON []byte
			subsTruncated := false
			if len(rawChildren) == 0 {
				children = subsessionSummaries{}
				subsJSON = emptyArr
			} else {
				children = subsessionSummaries(rawChildren)
				sortSummaries(children)
				subsTruncated = len(children) > channel.MaxSubsessions
				if subsTruncated {
					children = children[:channel.MaxSubsessions]
				}
				subsJSON, err = json.Marshal(children, utcTimes)
				if err != nil {
					return nil, nil, err
				}
			}

			senderName := cmp.Or(turn.Model, agentDisplayName(session.Agent))
			inputTime := inputTimes[turn.ReplyToNative]

			if cache != nil && idx < finalLimit {
				ck := projCacheKey{threadNativeID: thread.NativeID, index: idx}
				if cached, ok := cache.turns[ck]; ok &&
					cached.nativeID == turn.NativeID &&
					cached.visibleID == visible &&
					cached.subsessionID == subsessionID &&
					cached.isOrphan == isOrphan &&
					cached.oldArchive == oldArch &&
					cached.replyTo == replyTo &&
					cached.inputTime.Equal(inputTime) &&
					cached.senderID == senderID &&
					cached.senderName == senderName &&
					cached.subsTruncated == subsTruncated &&
					cached.subsJSON == string(subsJSON) {
					write.Messages = append(write.Messages, cached.msg)
					continue
				}
			}

			inputMissing := turn.InputMissing || (turn.ReplyToNative == "" && replyTo == "")

			msgIdx := len(write.Messages)
			blockRefs, content, stats, hasPendingBlockMedia, err := projectTurnBlocks(
				session.Agent, turn, msgIdx, senderID, senderName, &pendingMedia,
			)
			if err != nil {
				return nil, nil, err
			}
			content, truncated := sanitizeContent(content)

			turnInfo, err := projectTurnPayload(&turnSummaryInput{
				Turn:                 turn,
				Stats:                stats,
				InputMissing:         inputMissing,
				SubsessionsTruncated: subsTruncated,
				Truncated:            truncated,
			})
			if err != nil {
				return nil, nil, err
			}

			messageTime := turn.Time
			if !turn.StartedAt.IsZero() && !messageTime.After(turn.StartedAt) {
				messageTime = turn.StartedAt.Add(time.Millisecond)
			}
			if !inputTime.IsZero() && !messageTime.After(inputTime) {
				messageTime = inputTime.Add(time.Millisecond)
			}

			mw := store.MessageWrite{
				ID:              visible,
				SubsessionID:    subsessionID,
				SourceTime:      messageTime,
				SenderID:        senderID,
				SenderName:      senderName,
				IsSelf:          false,
				Type:            channelmodel.MessageTypeText,
				TextBytes:       int64(len(content)),
				Status:          statusOrRunning(turn.Status),
				ReplyTo:         replyTo,
				SubmessageCount: len(blockRefs),
				TurnInfo:        turnInfo,
				Media:           emptyArr,
				Subsessions:     subsJSON,
				Blocks:          blockRefs,
				OldArchive:      oldArch,
				Orphan:          isOrphan,
			}
			baseVer := computeMessageBaseVersion(&mw, content, turn.Blocks)
			if hasPendingBlockMedia {
				mw.ContentVersion = baseVer
			} else {
				mw.ContentVersion = mixMediaVersion(baseVer, mw.Type, mw.Media, nil)
			}
			if cache != nil && idx < finalLimit && !hasPendingBlockMedia {
				cache.turns[projCacheKey{threadNativeID: thread.NativeID, index: idx}] = cachedTurnProj{
					nativeID:      turn.NativeID,
					visibleID:     visible,
					subsessionID:  subsessionID,
					isOrphan:      isOrphan,
					oldArchive:    oldArch,
					replyTo:       replyTo,
					inputTime:     inputTime,
					senderID:      senderID,
					senderName:    senderName,
					subsJSON:      string(subsJSON),
					subsTruncated: subsTruncated,
					msg:           mw,
				}
			}
			if needSnapshots {
				snap, err := buildTransientSnapshot(rootID, &mw, content, children)
				if err != nil {
					return nil, nil, err
				}
				mw.TransientSnapshot = snap
			}
			write.Messages = append(write.Messages, mw)
		}
	}

	for _, thread := range threads {
		if thread.NativeID == session.NativeID {
			continue
		}
		anchor := ""
		reason := thread.OrphanReason
		if thread.AnchorNativeID != "" {
			if visible, ok := messageIDs[thread.AnchorNativeID]; ok {
				anchor = visible
				reason = ""
			} else if reason == "" {
				reason = OrphanParentUnscanned
			}
		} else if reason == "" {
			reason = OrphanLinkMissing
		}
		detail, err := json.Marshal(subsessionPayload{
			Depth:        depth[thread.NativeID],
			Evidence:     thread.Evidence,
			OrphanReason: reason,
		})
		if err != nil {
			return nil, nil, err
		}
		if reason != "" {
			tid := threadIDs[thread.NativeID]
			for i := range write.Messages {
				if write.Messages[i].SubsessionID == tid {
					write.Messages[i].Orphan = true
				}
			}
		}
		write.Subsessions = append(write.Subsessions, store.SubsessionWrite{
			ID:              threadIDs[thread.NativeID],
			NativeID:        thread.NativeID,
			ParentID:        parentIDs[thread.NativeID],
			AnchorMessageID: anchor,
			Name:            fitName(thread.Name),
			ReplyCount:      replyCounts[thread.NativeID],
			LastReplyTime:   lastReply[thread.NativeID],
			Depth:           depth[thread.NativeID],
			Evidence:        thread.Evidence,
			OrphanReason:    reason,
			Payload:         detail,
			SourceRefs:      thread.SourceRefs,
		})
	}

	return write, pendingMedia, nil
}

func projectTurnBlocks(
	_ string,
	turn *Turn,
	msgIdx int,
	senderID, senderName string,
	pendingMedia *[]scan.PendingMedia,
) ([]store.BlockRef, string, *blockStats, bool, error) {
	refs := make([]store.BlockRef, 0, len(turn.Blocks))
	var content strings.Builder
	stats := &blockStats{Kinds: map[string]int{}}
	steps := make(map[string]struct{}, 4)
	compacted, hasText := false, false
	hasPending := false

	for idx, block := range turn.Blocks {
		native := block.NativeID
		if native == "" {
			native = ContentKey(turn.NativeID, idx)
		}
		visible, err := sourceBlockID(native, identityReferences(block.IdentityRef, block.SourceRefs))
		if err != nil {
			return nil, "", nil, false, err
		}
		stats.add(block)
		if block.Step != "" {
			steps[block.Step] = struct{}{}
		}
		if block.Type == "compaction" {
			compacted = true
		}
		if block.Type == "text" && block.Text != "" {
			if content.Len() <= channel.MaxMessageContentBytes {
				if hasText {
					content.WriteString("\n\n")
				}
				normalized := DisplayText(block.Text)
				content.WriteString(FitText(normalized, channel.MaxMessageContentBytes+4-content.Len()))
			}
			hasText = true
		}

		status := "succeeded"
		if block.Tool != nil {
			status = toolStatus(block.Tool)
		}
		var usageRaw []byte
		if idx == 0 {
			u := turn.Usage
			if block.Usage != nil {
				u = block.Usage
			}
			if u != nil {
				usageRaw, err = json.Marshal(usageJSON(u), json.Deterministic(true))
				if err != nil {
					return nil, "", nil, false, err
				}
			}
		}

		for mi, med := range block.Media {
			medNative := med.NativeID
			if medNative == "" {
				medNative = native + "." + strconv.Itoa(mi)
			}
			*pendingMedia = append(*pendingMedia, scan.PendingMedia{
				MessageIndex: msgIdx,
				BlockIndex:   idx,
				NativeID:     medNative,
				Name:         med.Name,
				MIMEType:     med.MIMEType,
				Data:         med.Data,
			})
			hasPending = true
		}

		refs = append(refs, store.BlockRef{
			ID:         visible,
			NativeID:   native,
			Position:   int64(idx),
			SourceTime: block.Time,
			Step:       block.Step,
			Type:       submessageType(block.Type),
			Status:     status,
			SenderID:   senderID,
			SenderName: senderName,
			Usage:      usageRaw,
			SourceRefs: block.SourceRefs,
		})
	}
	stats.Steps = len(steps)
	if content.Len() == 0 && compacted {
		content.WriteString("Context compacted")
	}
	return refs, content.String(), stats, hasPending, nil
}

// computeMessageBaseVersion hashes all structural message fields, raw message body bytes,
// and ordered block structural fields + raw body/tool bytes (M3), excluding media (mixed in via mixMediaVersion).
func computeMessageBaseVersion(m *store.MessageWrite, content string, blocks []Block) [8]byte {
	h := sha256.New()
	var num [8]byte
	writeStr := func(s string) {
		binary.LittleEndian.PutUint64(num[:], uint64(len(s)))
		h.Write(num[:])
		h.Write([]byte(s))
	}
	writeBytes := func(b []byte) {
		binary.LittleEndian.PutUint64(num[:], uint64(len(b)))
		h.Write(num[:])
		h.Write(b)
	}
	writeInt := func(v int64) {
		binary.LittleEndian.PutUint64(num[:], uint64(v))
		h.Write(num[:])
	}

	writeStr(m.ID)
	writeStr(m.SubsessionID)
	writeInt(store.TimeToUnixNano(m.SourceTime))
	writeStr(m.SenderID)
	writeStr(m.SenderName)
	if m.IsSelf {
		h.Write([]byte{1})
	} else {
		h.Write([]byte{0})
	}
	writeStr(m.Status)
	writeStr(m.ReplyTo)
	writeBytes(m.TurnInfo)
	writeBytes(m.Subsessions)
	writeStr(content)

	writeInt(int64(len(m.Blocks)))
	for i := range m.Blocks {
		br := &m.Blocks[i]
		writeStr(br.ID)
		writeInt(br.Position)
		writeStr(br.Step)
		writeStr(br.Type)
		writeStr(br.Status)
		writeInt(store.TimeToUnixNano(br.SourceTime))
		writeStr(br.SenderID)
		writeStr(br.SenderName)
		writeBytes(br.Usage)
		if i < len(blocks) {
			b := &blocks[i]
			writeStr(b.Text)
			if b.Tool != nil {
				h.Write([]byte{1})
				writeStr(b.Tool.CallID)
				writeStr(b.Tool.Name)
				writeStr(b.Tool.Arguments)
				writeStr(b.Tool.Output)
				writeStr(b.Tool.Error)
				writeStr(b.Tool.Kind)
				writeStr(b.Tool.Title)
				writeStr(b.Tool.SessionID)
				if b.Tool.Failed {
					h.Write([]byte{1})
				} else {
					h.Write([]byte{0})
				}
				writeStr(b.Tool.Status)
				if b.Tool.DurationMS > 0 {
					writeInt(b.Tool.DurationMS)
				}
				if b.Tool.ExitCode != nil {
					h.Write([]byte{1})
					writeInt(*b.Tool.ExitCode)
				} else {
					h.Write([]byte{0})
				}
			} else {
				h.Write([]byte{0})
			}
		}
	}

	var out [8]byte
	copy(out[:], h.Sum(nil)[:8])
	return out
}

func mixMediaVersion(base [8]byte, msgType string, msgMedia []byte, blockMedias [][]byte) [8]byte {
	h := sha256.New()
	h.Write(base[:])
	h.Write([]byte{0})
	h.Write([]byte(msgType))
	h.Write([]byte{0})
	h.Write(msgMedia)
	for _, bm := range blockMedias {
		h.Write([]byte{0})
		h.Write(bm)
	}
	var out [8]byte
	copy(out[:], h.Sum(nil)[:8])
	return out
}

func sanitizeContent(text string) (string, bool) {
	cleaned := DisplayText(text)
	if len(cleaned) <= channel.MaxMessageContentBytes {
		return cleaned, false
	}
	return FitText(cleaned, channel.MaxMessageContentBytes), true
}

func buildTransientSnapshot(rootID string, m *store.MessageWrite, content string, children subsessionSummaries) ([]byte, error) {
	var subs []channelmodel.SubsessionSummary
	if len(children) > 0 {
		subs = make([]channelmodel.SubsessionSummary, len(children))
		for i, c := range children {
			subs[i] = channelmodel.SubsessionSummary{
				ID:            c.ID,
				Name:          c.Name,
				ReplyCount:    c.ReplyCount,
				LastReplyTime: c.LastReplyTime,
				CreatedAt:     c.CreatedAt,
			}
		}
	} else {
		subs = []channelmodel.SubsessionSummary{}
	}
	msg := channelmodel.Message{
		ID:              m.ID,
		SessionID:       rootID,
		SenderID:        m.SenderID,
		SenderName:      m.SenderName,
		IsSelf:          m.IsSelf,
		Time:            m.SourceTime,
		Type:            m.Type,
		Content:         content,
		Media:           []channelmodel.Media{},
		Mentions:        []channelmodel.Mention{},
		Payload:         jsontext.Value(m.TurnInfo),
		ReplyTo:         m.ReplyTo,
		Status:          m.Status,
		SubsessionID:    m.SubsessionID,
		Subsessions:     subs,
		SubmessageCount: m.SubmessageCount,
	}
	return json.Marshal(msg, utcTimes)
}

func buildSessionPayload(session *Session) ([]byte, error) {
	extra := make(map[string]any, len(session.Extra))
	for k, v := range session.Extra {
		extra[DisplayText(k)] = DisplayText(v)
	}
	payload := map[string]any{
		"agent":           session.Agent,
		"nativeSessionID": DisplayText(session.NativeID),
		"cwd":             DisplayText(session.CWD),
		"title":           DisplayText(session.Title),
	}
	if !session.CreatedAt.IsZero() {
		payload["createdAt"] = session.CreatedAt.UTC().Format(time.RFC3339)
	}
	if !session.UpdatedAt.IsZero() {
		payload["updatedAt"] = session.UpdatedAt.UTC().Format(time.RFC3339)
	}
	if session.ParentSession != "" {
		payload["parentSession"] = session.ParentSession
	}
	if session.IsFork {
		payload["fork"] = true
	}
	maps.Copy(payload, extra)
	raw, err := json.Marshal(payload, json.Deterministic(true))
	if err != nil {
		return nil, errors.ErrInternal.Wrap(err, "A session projection could not be encoded")
	}
	if len(raw) > channel.MaxItemBytes {
		return nil, ErrRecordTooLarge.New("A projected session record exceeds the 3.5 MiB limit")
	}
	return raw, nil
}

// BuildPlaceholderPayload builds the lightweight session payload for Stage 1 'indexing' placeholders.
func BuildPlaceholderPayload(agent, nativeID, cwd, title string, createdAt, updatedAt time.Time) []byte {
	payload := map[string]any{
		"agent":           agent,
		"nativeSessionID": DisplayText(nativeID),
		"cwd":             DisplayText(cwd),
		"title":           DisplayText(title),
	}
	if !createdAt.IsZero() {
		payload["createdAt"] = createdAt.UTC().Format(time.RFC3339)
	}
	if !updatedAt.IsZero() {
		payload["updatedAt"] = updatedAt.UTC().Format(time.RFC3339)
	}
	raw, err := json.Marshal(payload, json.Deterministic(true))
	if err != nil {
		return []byte("{}")
	}
	return raw
}

func buildSubmessage(block Block, media []channelmodel.Media, position int64, first bool, usage *Usage, senderID, senderName string) (channelmodel.Submessage, error) {
	submessage := channelmodel.Submessage{
		ID:         block.NativeID,
		Position:   position,
		Step:       block.Step,
		SenderID:   senderID,
		SenderName: senderName,
		Time:       block.Time,
		Type:       submessageType(block.Type),
		Status:     "succeeded",
		Content:    block.Text,
		Media:      media,
		Mentions:   []channelmodel.Mention{},
	}
	value := usage
	if block.Usage != nil {
		value = block.Usage
	}
	data := make(map[string]jsontext.Value)
	if block.Tool != nil {
		submessage.Content = ""
		data["callID"] = mustJSON(block.Tool.CallID)
		data["name"] = mustJSON(block.Tool.Name)
		if block.Tool.Arguments != "" {
			data["arguments"] = rawJSON(block.Tool.Arguments)
		}
		if block.Tool.Output != "" {
			data["output"] = mustJSON(block.Tool.Output)
		}
		if block.Tool.Error != "" {
			data["error"] = mustJSON(block.Tool.Error)
		}
		if block.Tool.Kind != "" {
			data["kind"] = mustJSON(block.Tool.Kind)
		}
		if block.Tool.Title != "" {
			data["title"] = mustJSON(block.Tool.Title)
		}
		if block.Tool.SessionID != "" {
			data["sessionID"] = mustJSON(block.Tool.SessionID)
		}
		if block.Tool.DurationMS > 0 {
			data["durationMs"] = mustJSON(block.Tool.DurationMS)
		}
		if block.Tool.ExitCode != nil {
			data["exitCode"] = mustJSON(*block.Tool.ExitCode)
		}
		submessage.Status = toolStatus(block.Tool)
	}
	if first && value != nil {
		data["usage"] = mustJSON(usageJSON(value))
	}
	if len(data) > 0 {
		raw, err := json.Marshal(data, json.Deterministic(true))
		if err != nil {
			return channelmodel.Submessage{}, err
		}
		submessage.Data = raw
	}
	return submessage, nil
}

func submessageType(kind string) string {
	switch kind {
	case "text", "reasoning", "tool", "compaction", "notice":
		return kind
	default:
		return "text"
	}
}

func toolStatus(tool *Tool) string {
	if tool == nil {
		return "succeeded"
	}
	switch strings.ToLower(strings.TrimSpace(tool.Status)) {
	case "pending":
		return "pending"
	case "running":
		return "running"
	case "succeeded", "completed", "complete", "success":
		return "succeeded"
	case "failed", "error", "errored":
		return "failed"
	case "canceled", "cancelled", "aborted":
		return "canceled"
	case "interrupted":
		return "interrupted"
	}
	if tool.Failed {
		return "failed"
	}
	return "succeeded"
}

type subsessionSummary struct {
	ID            string    `json:"id"`
	Name          string    `json:"name,omitempty"`
	ReplyCount    int       `json:"replyCount"`
	LastReplyTime time.Time `json:"lastReplyTime,omitzero"`
	CreatedAt     time.Time `json:"createdAt,omitzero"`
}

type subsessionSummaries []subsessionSummary

func (items subsessionSummaries) IsZero() bool { return items == nil }

type subsessionPayload struct {
	Depth        int    `json:"depth,omitempty"`
	Evidence     string `json:"evidence,omitempty"`
	OrphanReason string `json:"orphanReason,omitempty"`
}

type turnSummaryInput struct {
	Turn                 *Turn
	Stats                *blockStats
	InputMissing         bool
	SubsessionsTruncated bool
	Truncated            bool
}

type turnSummary struct {
	StartedAt        string     `json:"startedAt,omitempty"`
	DurationMS       int64      `json:"durationMs,omitempty"`
	Model            string     `json:"model,omitempty"`
	Error            string     `json:"error,omitempty"`
	Usage            *usageWire `json:"usage,omitempty"`
	Stats            *statsWire `json:"stats,omitempty"`
	ChangedFileCount int        `json:"changedFileCount,omitzero"`
}

// usageWire implements Morning's M1 public wire contract:
// wire.input = Input + CacheRead + CacheWrite, wire.total = wire.input + Output.
type usageWire struct {
	Input      int64 `json:"input,omitempty"`
	Output     int64 `json:"output,omitempty"`
	CacheRead  int64 `json:"cacheRead,omitempty"`
	CacheWrite int64 `json:"cacheWrite,omitempty"`
	Reasoning  int64 `json:"reasoning,omitzero"`
	Total      int64 `json:"total,omitempty"`
}

type statsWire struct {
	Steps       int            `json:"steps,omitempty"`
	Texts       int            `json:"texts,omitempty"`
	Reasoning   int            `json:"reasoning,omitempty"`
	Tools       int            `json:"tools,omitempty"`
	FailedTools int            `json:"failedTools,omitempty"`
	Kinds       map[string]int `json:"kinds,omitempty"`
}

type blockStats struct {
	Steps       int
	Texts       int
	Reasoning   int
	Tools       int
	FailedTools int
	Kinds       map[string]int
}

func (s *blockStats) add(block Block) {
	switch block.Type {
	case "text":
		s.Texts++
	case "reasoning":
		s.Reasoning++
	case "tool":
		s.Tools++
		if block.Tool != nil {
			if block.Tool.Failed || block.Tool.Status == "failed" {
				s.FailedTools++
			}
			if block.Tool.Kind != "" {
				s.Kinds[block.Tool.Kind]++
			}
		}
	}
}

func projectTurnPayload(input *turnSummaryInput) ([]byte, error) {
	turn := input.Turn
	summary := turnSummary{
		DurationMS:       turn.DurationMS,
		Model:            turn.Model,
		Error:            turn.Error,
		ChangedFileCount: turn.ChangedFileCount,
	}
	if !turn.StartedAt.IsZero() {
		summary.StartedAt = turn.StartedAt.UTC().Format(time.RFC3339)
	}
	if turn.Usage != nil {
		summary.Usage = usageJSON(turn.Usage)
	}
	if input.Stats != nil {
		summary.Stats = &statsWire{
			Texts:       input.Stats.Texts,
			Reasoning:   input.Stats.Reasoning,
			Tools:       input.Stats.Tools,
			FailedTools: input.Stats.FailedTools,
			Steps:       input.Stats.Steps,
			Kinds:       input.Stats.Kinds,
		}
	}
	fields := map[string]jsontext.Value{"turn": mustJSON(summary)}
	if input.InputMissing {
		fields["inputMissing"] = jsontext.Value("true")
	}
	if input.SubsessionsTruncated {
		fields["subsessionsTruncated"] = jsontext.Value("true")
	}
	if input.Truncated {
		fields["truncated"] = jsontext.Value("true")
	}
	return json.Marshal(fields, json.Deterministic(true))
}

func usageJSON(value *Usage) *usageWire {
	input := value.Input + value.CacheRead + value.CacheWrite
	return &usageWire{
		Input:      input,
		Output:     value.Output,
		CacheRead:  value.CacheRead,
		CacheWrite: value.CacheWrite,
		Reasoning:  value.Reasoning,
		Total:      input + value.Output,
	}
}

func orderThreads(session *Session) []*Thread {
	if len(session.Threads) == 0 {
		return nil
	}
	roots := make([]*Thread, 0, len(session.Threads))
	children := make(map[string][]*Thread)
	var root *Thread
	for _, thread := range session.Threads {
		if thread.NativeID == session.NativeID {
			root = thread
			continue
		}
		children[thread.ParentNativeID] = append(children[thread.ParentNativeID], thread)
	}
	if root == nil {
		root = session.Threads[0]
	}
	roots = append(roots, root)
	visited := map[string]bool{root.NativeID: true}
	queue := []*Thread{root}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		level := children[current.NativeID]
		sort.Slice(level, func(i, j int) bool { return level[i].NativeID < level[j].NativeID })
		for _, child := range level {
			if visited[child.NativeID] {
				continue
			}
			visited[child.NativeID] = true
			roots = append(roots, child)
			queue = append(queue, child)
		}
	}
	for _, thread := range session.Threads {
		if !visited[thread.NativeID] {
			visited[thread.NativeID] = true
			thread.ParentNativeID = ""
			roots = append(roots, thread)
		}
	}
	return roots
}

func lastReplyTime(thread *Thread) time.Time {
	var latest time.Time
	for _, input := range thread.Inputs {
		if input.Time.After(latest) {
			latest = input.Time
		}
	}
	for _, turn := range thread.Turns {
		if turn.Time.After(latest) {
			latest = turn.Time
		}
	}
	return latest
}

// PreviewBuilder incrementally joins non-empty preview text separated by "\n\n" up to SessionContentBytes.
type PreviewBuilder struct {
	buf strings.Builder
}

func (b *PreviewBuilder) Add(text string) {
	if text == "" || b.buf.Len() >= SessionContentBytes {
		return
	}
	if b.buf.Len() > 0 {
		b.buf.WriteString("\n\n")
	}
	b.buf.WriteString(FitText(text, SessionContentBytes+utf8.UTFMax-b.buf.Len()))
}

func (b *PreviewBuilder) AddBlock(block Block) {
	if block.Type == "text" {
		b.Add(block.Text)
	}
}

func (b *PreviewBuilder) Empty() bool { return b.buf.Len() == 0 }

func (b *PreviewBuilder) String() string {
	return strings.Clone(FitText(b.buf.String(), SessionContentBytes))
}

// FirstLine returns the first user prompt line clipped to 80 UTF-8-safe bytes after stripping harness blocks.
func FirstLine(text string) string {
	original := text
	text = strings.ReplaceAll(text, "\r\n", "\n")
	const task = "\n=== TASK ===\n"
	const request = "<USER_REQUEST>"
	_, afterTask, hasTask := strings.CutLast("\n"+text, task)
	_, afterRequest, hasRequest := strings.CutLast(text, request)
	switch {
	case hasTask && (!hasRequest || len(afterTask) < len(afterRequest)):
		text = afterTask
	case hasRequest:
		text, _, _ = strings.Cut(afterRequest, "</USER_REQUEST>")
	}
	text, complete := stripLeadingHarnessBlocks(text)
	if !complete {
		return LiteralFirstLine(original)
	}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		heading := strings.TrimLeft(line, "#")
		if len(heading) < len(line) && strings.HasPrefix(heading, " ") {
			line = strings.TrimSpace(heading)
		}
		if line != "" {
			return strings.Clone(FitText(line, 80))
		}
	}
	return LiteralFirstLine(strings.TrimSpace(original))
}

// LiteralFirstLine clips a command's first line without interpreting it as a prompt.
func LiteralFirstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return strings.Clone(FitText(strings.TrimSpace(line), 80))
}

func stripLeadingHarnessBlocks(text string) (string, bool) {
	for {
		text = strings.TrimLeft(text, " \t\r\n")
		if !strings.HasPrefix(text, "<") {
			return text, true
		}
		end := strings.IndexByte(text, '>')
		if end < 0 {
			return text, true
		}
		tag := text[1:end]
		if space := strings.IndexAny(tag, " \t\r\n"); space >= 0 {
			tag = tag[:space]
		}
		switch tag {
		case "environment_context", "permissions", "collaboration_mode", "system-reminder":
		default:
			return text, true
		}
		if _, rest, closed := strings.Cut(text[end+1:], "</"+tag+">"); closed {
			text = rest
			continue
		}
		return "", false
	}
}

// SessionContent returns a preview of the root thread's latest message by time.
func SessionContent(session *Session) string {
	if session == nil || session.Root() == nil {
		return ""
	}
	root := session.Root()
	var latest time.Time
	var content string
	for _, input := range root.Inputs {
		if input.Text != "" && !input.Time.Before(latest) {
			latest, content = input.Time, FitText(input.Text, SessionContentBytes)
		}
	}
	for _, turn := range root.Turns {
		var preview PreviewBuilder
		for _, block := range turn.Blocks {
			preview.AddBlock(block)
		}
		if !preview.Empty() && !turn.Time.Before(latest) {
			latest, content = turn.Time, preview.String()
		}
	}
	return content
}

func sortSummaries(items subsessionSummaries) {
	sort.SliceStable(items, func(i, j int) bool {
		left, right := items[i], items[j]
		switch {
		case left.CreatedAt.IsZero() && right.CreatedAt.IsZero():
			return left.ID < right.ID
		case left.CreatedAt.IsZero():
			return false
		case right.CreatedAt.IsZero():
			return true
		case left.CreatedAt.Equal(right.CreatedAt):
			return left.ID < right.ID
		default:
			return left.CreatedAt.Before(right.CreatedAt)
		}
	})
}

func fitName(value string) string {
	return FitText(strings.TrimSpace(value), channel.MaxSubsessionNameBytes)
}

func statusOrRunning(status string) string {
	switch status {
	case StatusSucceeded, StatusFailed, StatusCanceled, StatusInterrupted:
		return status
	default:
		return StatusRunning
	}
}

func mustJSON(value any) jsontext.Value {
	raw, err := json.Marshal(value, json.Deterministic(true))
	if err != nil {
		return jsontext.Value(`null`)
	}
	return raw
}

func rawJSON(value string) jsontext.Value {
	if jsontext.Value(value).IsValid() {
		return jsontext.Value(value)
	}
	return mustJSON(value)
}

// KindForTool categorizes common tool names into fixed statistics categories.
func KindForTool(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "read"), strings.Contains(lower, "open"), strings.Contains(lower, "view"):
		return "read"
	case strings.Contains(lower, "grep"), strings.Contains(lower, "search"), strings.Contains(lower, "find"), strings.Contains(lower, "glob"):
		return "search"
	case strings.Contains(lower, "edit"), strings.Contains(lower, "write"), strings.Contains(lower, "patch"), strings.Contains(lower, "notebook"):
		return "edit"
	case strings.Contains(lower, "bash"), strings.Contains(lower, "shell"), strings.Contains(lower, "exec"), strings.Contains(lower, "command"), strings.Contains(lower, "terminal"):
		return "command"
	case strings.Contains(lower, "fetch"), strings.Contains(lower, "web"), strings.Contains(lower, "http"), strings.Contains(lower, "browse"):
		return "web"
	default:
		return "other"
	}
}

func turnReferences(turn *Turn) []store.SourceRef {
	if len(turn.SourceRefs) > 0 {
		return turn.SourceRefs
	}
	if len(turn.Blocks) > 0 {
		return turn.Blocks[0].SourceRefs
	}
	return nil
}
