package db

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Stage SQL JSON byte values locally, keeping nil distinct from JSON null without adding protocol methods to entities.
// Readback still uses Scan to preserve sqltype value guarantees; source parsing, entity conversion, and key sorting all finish before the transaction.
var syncMarshalers = json.MarshalFunc(func(v sqltype.JSON) ([]byte, error) {
	return json.Marshal(v.Bytes(), json.FormatNilSliceAsNull(true))
})
var syncUnmarshalers = json.UnmarshalFunc(func(raw []byte, v *sqltype.JSON) error {
	var data []byte
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	if data == nil {
		return v.Scan(nil)
	}
	return v.Scan(data)
})

// PreparedSync holds a fully validated local snapshot; callers must Close it, and Apply performs no source network reads.
// Apply consumes a one-shot iterator and can run only once; prepare the snapshot again after failure.
type PreparedSync struct {
	store          *Store
	id             base.ChannelID
	commit         SyncCommit
	scopes         map[string]bool
	next           func() (SyncChange, error)
	keys           string
	close          func()
	prunedContacts int
	prunedGroups   int
}

// SetRemoteOrigin marks this prepared snapshot as a cross-device L1 directory sync from ownerMorningID at syncEpoch.
func (p *PreparedSync) SetRemoteOrigin(ownerMorningID base.MorningID, syncEpoch int64) {
	p.commit.Remote = true
	p.commit.OwnerMorningID = ownerMorningID
	p.commit.SyncEpoch = syncEpoch
}

// SetExpectedPurgeGen guards the commit against concurrent disable or cache purge.
func (p *PreparedSync) SetExpectedPurgeGen(gen int64) {
	p.commit.ExpectedPurgeGen = gen
	p.commit.CheckPurgeGen = true
}

// Apply commits the prepared snapshot, absence deletions, and Seq in one transaction.
func (p *PreparedSync) Apply(ctx context.Context) error {
	prunedContacts, prunedGroups, err := p.store.applySyncStream(ctx, p.id, p.commit, p.scopes, p.next, p.keys)
	if err == nil {
		p.prunedContacts, p.prunedGroups = prunedContacts, prunedGroups
	}
	return err
}

// PrunedCounts returns the number of contacts and groups deleted by absence pruning during Apply.
func (p *PreparedSync) PrunedCounts() (contacts, groups int) {
	return p.prunedContacts, p.prunedGroups
}

// Close releases this snapshot and its key files; it is required even after commit failure.
func (p *PreparedSync) Close() { p.close() }

// PrepareSync stages complete converted records as they arrive, without holding a database connection.
// read must fully validate the source stream before returning its Seq; errors discard all staged data.
func (s *Store) PrepareSync(ctx context.Context, id base.ChannelID, scopes []string, read func(func(SyncChange) error) (int64, error)) (prepared *PreparedSync, err error) {
	commit := SyncCommit{Full: true, Seq: 1, Scopes: slices.Clone(scopes)}
	allowed, err := validateSyncCommit(id, commit)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(os.TempDir(), "morning-sync-prepared-"+rand.Text()+".ndjson"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	var keys string
	close := func() {
		file.Close()
		os.Remove(file.Name())
		if keys != "" {
			os.Remove(keys)
		}
	}
	defer func() {
		if err != nil {
			close()
		}
	}()
	sorter := newNDJSONExternalSorter(ctx, "morning-sync-keys-", syncSortChunkBytes)
	defer sorter.Abort()
	w := bufio.NewWriter(file)
	var size int64
	commit.Seq, err = read(func(change SyncChange) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := validateSyncChange(id, allowed, change); err != nil {
			return err
		}
		if change.Deleted {
			return errors.ErrInvalidArgument
		}
		commit.Count++
		if commit.Count > 1000000 {
			return errors.ErrResourceExhausted
		}
		key := strings.Join([]string{change.Kind, change.GroupID, change.ID}, "\x00")
		if err := sorter.Add(key, struct {
			ID string `json:"id"`
		}{key}); err != nil {
			return err
		}
		raw, err := json.Marshal(change, json.WithMarshalers(syncMarshalers), json.FormatNilSliceAsNull(true))
		if err != nil {
			return err
		}
		size += int64(len(raw) + 1)
		if size > 2<<30 {
			return errors.ErrResourceExhausted
		}
		_, err = w.Write(append(raw, '\n'))
		return err
	})
	if err != nil {
		return nil, err
	}
	if commit.Seq < 1 {
		return nil, errors.ErrInvalidArgument.New("Sync sequence must be positive.")
	}
	if keys, err = sorter.Finish(); err != nil {
		return nil, err
	}
	if err = checkSyncKeys(ctx, keys); err != nil {
		return nil, err
	}
	if err = w.Flush(); err != nil {
		return nil, err
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	decoder := jsontext.NewDecoder(file)
	next := func() (SyncChange, error) {
		var change SyncChange
		err := json.UnmarshalDecode(decoder, &change, json.WithUnmarshalers(syncUnmarshalers))
		return change, err
	}
	return &PreparedSync{store: s, id: id, commit: commit, scopes: allowed, next: next, keys: keys, close: close}, nil
}

// checkSyncKeys scans sorted temporary key files and rejects duplicate source records.
func checkSyncKeys(ctx context.Context, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	r := bufio.NewReader(file)
	last := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		v, err := readNDJSONRunRecord(r)
		if err != nil || !v.ok {
			return err
		}
		if v.key == last {
			return errors.ErrInvalidArgument.New("Duplicate sync key.")
		}
		last = v.key
	}
}

// validateSyncChange checks consistency between sync scope, source keys, and trusted Channel identity.
func validateSyncChange(id base.ChannelID, scopes map[string]bool, change SyncChange) error {
	if !scopes[change.Kind] || !base.ValidKey(change.ID) || change.Kind == "members" && !base.ValidKey(change.GroupID) || change.Kind != "members" && change.GroupID != "" {
		return errors.ErrInvalidArgument.New("Invalid sync key.")
	}
	if change.Deleted {
		return nil
	}
	var key string
	var channelID base.ChannelID
	switch change.Kind {
	case "contacts":
		key, channelID = change.Contact.ID, change.Contact.ChannelID
	case "groups":
		key, channelID = change.Group.ID, change.Group.ChannelID
	case "members":
		key, channelID = change.Member.ContactID, change.Member.ChannelID
		if change.Member.GroupID != change.GroupID {
			return errors.ErrInvalidArgument
		}
	}
	if key != change.ID || channelID != id {
		return errors.ErrInvalidArgument.New("Sync entity does not match its key or Channel.")
	}
	return nil
}
