// Package querytest supplies isolated protocol-level sources for query and transport tests.
package querytest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// Reader reads protocol fixtures from real files, never from an index body column.
type Reader struct {
	Store *store.Store
	Agent string
}

func (r *Reader) readRef(ctx context.Context, refs []store.SourceRef) ([]byte, error) {
	if len(refs) == 0 {
		return nil, fmt.Errorf("fixture: want at least one source reference, got 0")
	}
	file, found, err := r.Store.Source(ctx, refs[0].FileID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("fixture: source %q was not indexed", refs[0].FileID)
	}
	return os.ReadFile(file.Path)
}

func (r *Reader) Messages(ctx context.Context, rows []store.MessageRow, decoded []store.MessageRefs) ([]channelmodel.Message, error) {
	items := make([]channelmodel.Message, len(rows))
	for index := range rows {
		refs := decoded[index].MessageRefs
		if len(refs) == 0 && len(decoded[index].Blocks) > 0 {
			refs = decoded[index].Blocks[0].SourceRefs
		}
		raw, err := r.readRef(ctx, refs)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &items[index]); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (r *Reader) Submessages(ctx context.Context, blocks []store.BlockRef) ([]channelmodel.Submessage, error) {
	items := make([]channelmodel.Submessage, len(blocks))
	for index, block := range blocks {
		raw, err := r.readRef(ctx, block.SourceRefs)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &items[index]); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func writeSource(ctx context.Context, st *store.Store, agent, kind, owner, id string, payload []byte) (store.SourceFile, []store.SourceRef, error) {
	key := sha256.Sum256([]byte(agent + "\x00" + kind + "\x00" + owner + "\x00" + id))
	fileID := hex.EncodeToString(key[:])
	file, found, err := st.Source(ctx, fileID)
	if err != nil {
		return file, nil, err
	}
	if !found {
		file = store.SourceFile{LogicalID: fileID}
	}
	file.Generation++
	file.Format = "json"
	file.NativeID = id
	file.Path = filepath.Join(st.Home(), "test-sources", fileID+".json")
	if err := os.MkdirAll(filepath.Dir(file.Path), 0o700); err != nil {
		return file, nil, err
	}
	if len(payload) == 0 {
		payload = []byte(`{}`)
	}
	if err := os.WriteFile(file.Path, payload, 0o600); err != nil {
		return file, nil, err
	}
	info, err := os.Stat(file.Path)
	if err != nil {
		return file, nil, err
	}
	file.Identity, file.Size, file.ModifiedNS = scan.FileIdentity(info), info.Size(), store.TimeToUnixNano(info.ModTime())
	return file, []store.SourceRef{{FileID: fileID, Generation: file.Generation, NativeID: id, Role: kind}}, nil
}

// FixtureSession describes one synthetic session and its full messages/subsessions for query/channel tests.
type FixtureSession struct {
	Agent       string
	ID          string
	NativeID    string
	CWD         string
	Payload     []byte
	Messages    []channelmodel.Message
	Subsessions []store.SubsessionWrite
}

// CommitFixtures writes synthetic fixture files to disk and commits index-only rows to sessions.db.
func CommitFixtures(ctx context.Context, st *store.Store, fixtures ...FixtureSession) ([]store.MessageDiff, error) {
	writes := make([]*store.SessionWrite, 0, len(fixtures))
	for _, f := range fixtures {
		agent := f.Agent
		if agent == "" {
			agent = "claude"
		}
		sessFile, sessRefs, err := writeSource(ctx, st, agent, "session", f.ID, f.ID, f.Payload)
		if err != nil {
			return nil, err
		}
		w := &store.SessionWrite{
			OwnerID:    f.ID,
			NativeID:   f.NativeID,
			CWD:        f.CWD,
			Payload:    f.Payload,
			SourceRefs: sessRefs,
			Sources:    []store.SourceFile{sessFile},
		}
		for _, m := range f.Messages {
			if m.SessionID == "" {
				m.SessionID = f.ID
			}
			if m.Media == nil {
				m.Media = []channelmodel.Media{}
			}
			if m.Mentions == nil {
				m.Mentions = []channelmodel.Mention{}
			}
			if m.Subsessions == nil {
				m.Subsessions = []channelmodel.SubsessionSummary{}
			}
			raw, err := json.Marshal(m)
			if err != nil {
				return nil, err
			}
			mf, mRefs, err := writeSource(ctx, st, agent, "message", f.ID, m.ID, raw)
			if err != nil {
				return nil, err
			}
			w.Sources = append(w.Sources, mf)
			sum := sha256.Sum256(raw)
			var ver [8]byte
			copy(ver[:], sum[:8])
			if m.Time.After(w.LastMessageTime) {
				w.LastMessageTime = m.Time
			}
			textBytes := int64(0)
			if m.Type == "" || m.Type == channelmodel.MessageTypeText {
				textBytes = int64(len(m.Content))
			}
			w.Messages = append(w.Messages, store.MessageWrite{
				ID:                m.ID,
				SubsessionID:      m.SubsessionID,
				SourceTime:        m.Time,
				SenderID:          m.SenderID,
				SenderName:        m.SenderName,
				IsSelf:            m.IsSelf,
				Type:              m.Type,
				TextBytes:         textBytes,
				Status:            m.Status,
				ReplyTo:           m.ReplyTo,
				SubmessageCount:   m.SubmessageCount,
				ContentVersion:    ver,
				TurnInfo:          []byte(m.Payload),
				SourceRefs:        mRefs,
				TransientSnapshot: raw,
			})
		}
		for _, sub := range f.Subsessions {
			sf, sRefs, err := writeSource(ctx, st, agent, "subsession", f.ID, sub.ID, sub.Payload)
			if err != nil {
				return nil, err
			}
			w.Sources = append(w.Sources, sf)
			sub.SourceRefs = sRefs
			w.Subsessions = append(w.Subsessions, sub)
		}
		writes = append(writes, w)
	}
	return st.CommitBatch(ctx, writes, true)
}

// CommitSession projects a provider.Session, resolves its PendingMedia, writes fixture files for Body-From-Source,
// and commits it to st.
func CommitSession(ctx context.Context, st *store.Store, session *provider.Session) (*store.SessionWrite, error) {
	write, pending, err := provider.ProjectSession(session, st.ChannelScope(), true)
	if err != nil {
		return nil, err
	}
	if len(pending) > 0 {
		if err := provider.NewMediaResolver(st).ResolvePendingMedia(ctx, session.Agent, write, pending, true); err != nil {
			return nil, err
		}
	}
	sf, sRefs, err := writeSource(ctx, st, session.Agent, "session", write.OwnerID, write.OwnerID, write.Payload)
	if err != nil {
		return nil, err
	}
	write.SourceRefs = sRefs
	write.Sources = append(write.Sources, sf)
	for i := range write.Messages {
		m := &write.Messages[i]
		mf, mRefs, err := writeSource(ctx, st, session.Agent, "message", write.OwnerID, m.ID, m.TransientSnapshot)
		if err != nil {
			return nil, err
		}
		write.Sources = append(write.Sources, mf)
		m.SourceRefs = mRefs
	}
	if _, err := st.CommitBatch(ctx, []*store.SessionWrite{write}, false); err != nil {
		return nil, err
	}
	return write, nil
}
