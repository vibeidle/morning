package entity

import (
	"context"
	"sync"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
)

// Labels is the single shared in-memory unified label component consumed by Automations (task) and Webhooks (pipeline).
// Effective labels = manual ∪ (cleaned(channel) \ suppressed), evaluated with zero DB queries on the hot path.
type Labels struct {
	store *db.Store

	mu           sync.RWMutex
	loaded       bool
	manual       map[string]map[string]struct{}
	channel      map[base.ChannelID]map[string][]string
	suppressed   map[string]map[string]bool
	effective    map[string]map[string]struct{}
	channelDirty map[base.ChannelID]bool
	dirtyURIs    map[base.ChannelID]map[string]bool
}

// NewLabels constructs the shared unified Labels component backed by store.
func NewLabels(store *db.Store) *Labels {
	return &Labels{
		store:        store,
		manual:       make(map[string]map[string]struct{}),
		channel:      make(map[base.ChannelID]map[string][]string),
		suppressed:   make(map[string]map[string]bool),
		effective:    make(map[string]map[string]struct{}),
		channelDirty: make(map[base.ChannelID]bool),
		dirtyURIs:    make(map[base.ChannelID]map[string]bool),
	}
}

// Initialize synchronously loads manual labels, channel contact labels, and suppressions before rule consumers subscribe.
func (l *Labels) Initialize(ctx context.Context) error {
	if l == nil || l.store == nil {
		return nil
	}
	snap, err := l.store.LoadLabelStoreSnapshot(ctx)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.manual = snap.Manual
	l.channel = snap.Channel
	l.suppressed = snap.Suppressed
	l.channelDirty = make(map[base.ChannelID]bool)
	l.dirtyURIs = make(map[base.ChannelID]map[string]bool)
	l.rebuildAllEffectiveLocked()
	l.loaded = true
	return nil
}

// Lookup returns a zero-DB model.SessionLabelLookup reading the unified effective label snapshot.
func (l *Labels) Lookup() model.SessionLabelLookup {
	return func(identityURI string, required []string) bool {
		if len(required) == 0 {
			return true
		}
		if l == nil || identityURI == "" {
			return false
		}
		l.mu.RLock()
		set := l.effective[identityURI]
		if len(set) == 0 {
			l.mu.RUnlock()
			return false
		}
		for _, req := range required {
			if _, ok := set[req]; !ok {
				l.mu.RUnlock()
				return false
			}
		}
		l.mu.RUnlock()
		return true
	}
}

type atomicLabelsLockHeldKey struct{}

// WithAtomicApprovalLock acquires l.mu before an outer morning.db write transaction begins so atomic
// pending-action approval for identity.annotate follows the global lock order (Labels.mu -> morning.db WriteTx).
func (l *Labels) WithAtomicApprovalLock(ctx context.Context, fn func(context.Context) error) error {
	if l == nil || ctx.Value(atomicLabelsLockHeldKey{}) == l {
		return fn(ctx)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return fn(context.WithValue(ctx, atomicLabelsLockHeldKey{}, l))
}

func (l *Labels) applyAnnotateDeltaLocked(delta db.LabelMutationDelta) {
	if !l.loaded {
		return
	}
	affected := make(map[string]bool, len(delta.Added)+len(delta.Removed))
	for u, labels := range delta.Added {
		affected[u] = true
		if l.manual[u] == nil {
			l.manual[u] = make(map[string]struct{}, len(labels))
		}
		for _, lbl := range labels {
			l.manual[u][lbl] = struct{}{}
			if sup := l.suppressed[u]; sup != nil {
				delete(sup, lbl)
			}
		}
	}
	for u, labels := range delta.Removed {
		affected[u] = true
		for _, lbl := range labels {
			if m := l.manual[u]; m != nil {
				delete(m, lbl)
			}
			if l.suppressed[u] == nil {
				l.suppressed[u] = make(map[string]bool, len(labels))
			}
			l.suppressed[u][lbl] = true
		}
	}
	for u := range affected {
		l.recomputeURILocked(u)
	}
}

// AnnotateUnderLock executes a single-transaction annotate write while holding Labels.mu.Lock so manual/AI label
// changes become visible atomically with zero commit-to-match window. DirectoryIndex is notified strictly AFTER unlock.
func (l *Labels) AnnotateUnderLock(ctx context.Context, in model.IdentityAnnotateInput) (model.IdentityAnnotateResult, error) {
	held := ctx.Value(atomicLabelsLockHeldKey{}) == l
	if !held {
		l.mu.Lock()
	}
	committed, err := l.store.AnnotateIdentitiesRaw(ctx, in)
	if err != nil {
		if !held {
			l.mu.Unlock()
		}
		return model.IdentityAnnotateResult{}, err
	}
	if db.InTx(ctx) {
		delta := committed.Delta
		db.RunAfterCommit(ctx, func() {
			l.applyAnnotateDeltaLocked(delta)
		})
		if len(delta.TouchedURIs) > 0 {
			touched := delta.TouchedURIs
			db.RunAfterUnlock(ctx, func() {
				l.store.PatchDirectoryIdentities(db.WithoutTx(context.WithoutCancel(ctx)), touched)
			})
		}
		if !held {
			l.mu.Unlock()
		}
		return committed.Result, nil
	}
	l.applyAnnotateDeltaLocked(committed.Delta)
	if !held {
		l.mu.Unlock()
	}

	if len(committed.Delta.TouchedURIs) > 0 {
		l.store.PatchDirectoryIdentities(context.WithoutCancel(ctx), committed.Delta.TouchedURIs)
	}
	return committed.Result, nil
}

// HandleChannelChange processes a post-commit channel contact label change after the DB sync transaction has closed.
// On re-read failure, it immediately revokes the unconfirmed channel contribution for the affected scope before unlocking
// so removed channel labels can never falsely admit messages or webhooks while confirmed manual labels stay matched.
func (l *Labels) HandleChannelChange(ctx context.Context, ev db.ChannelLabelChange) {
	if l == nil || l.store == nil || ev.ChannelID == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loaded {
		return
	}

	switch ev.Kind {
	case db.ChannelLabelChangeDeleteChannel:
		oldMap := l.channel[ev.ChannelID]
		delete(l.channel, ev.ChannelID)
		delete(l.channelDirty, ev.ChannelID)
		delete(l.dirtyURIs, ev.ChannelID)
		for u := range oldMap {
			l.recomputeURILocked(u)
		}
		return

	case db.ChannelLabelChangeContact:
		loadedMap, singleURI, err := l.store.LoadChannelContactLabels(ctx, ev.ChannelID, ev.ContactID)
		contactURI := uri.FormatIdentityURI(string(ev.ChannelID), model.IdentityKindContact, ev.ContactID)
		if err != nil {
			if byURI := l.channel[ev.ChannelID]; byURI != nil {
				delete(byURI, contactURI)
			}
			if l.dirtyURIs[ev.ChannelID] == nil {
				l.dirtyURIs[ev.ChannelID] = make(map[string]bool)
			}
			l.dirtyURIs[ev.ChannelID][contactURI] = true
			l.recomputeURILocked(contactURI)
			return
		}
		if singleURI == "" {
			if byURI := l.channel[ev.ChannelID]; byURI != nil {
				if _, existed := byURI[contactURI]; existed {
					delete(byURI, contactURI)
					l.recomputeURILocked(contactURI)
				}
			}
			if d := l.dirtyURIs[ev.ChannelID]; d != nil {
				delete(d, contactURI)
				if len(d) == 0 {
					delete(l.dirtyURIs, ev.ChannelID)
				}
			}
			return
		}
		if len(loadedMap[singleURI]) > 0 {
			if l.channel[ev.ChannelID] == nil {
				l.channel[ev.ChannelID] = make(map[string][]string)
			}
			l.channel[ev.ChannelID][singleURI] = loadedMap[singleURI]
		} else if byURI := l.channel[ev.ChannelID]; byURI != nil {
			delete(byURI, singleURI)
		}
		if d := l.dirtyURIs[ev.ChannelID]; d != nil {
			delete(d, singleURI)
			delete(d, contactURI)
			if len(d) == 0 {
				delete(l.dirtyURIs, ev.ChannelID)
			}
		}
		l.recomputeURILocked(singleURI)
		return

	case db.ChannelLabelChangeChannel:
		loadedMap, _, err := l.store.LoadChannelContactLabels(ctx, ev.ChannelID, "")
		if err != nil {
			oldMap := l.channel[ev.ChannelID]
			delete(l.channel, ev.ChannelID)
			l.channelDirty[ev.ChannelID] = true
			for u := range oldMap {
				l.recomputeURILocked(u)
			}
			return
		}
		affected := make(map[string]bool, len(loadedMap)+len(l.channel[ev.ChannelID]))
		for u := range l.channel[ev.ChannelID] {
			affected[u] = true
		}
		for u := range loadedMap {
			affected[u] = true
		}
		if len(loadedMap) == 0 {
			delete(l.channel, ev.ChannelID)
		} else {
			l.channel[ev.ChannelID] = loadedMap
		}
		delete(l.channelDirty, ev.ChannelID)
		delete(l.dirtyURIs, ev.ChannelID)
		for u := range affected {
			l.recomputeURILocked(u)
		}
	}
}

// RecoverDirtyChannel explicitly retries re-reading a dirty channel's contact labels from DB.
func (l *Labels) RecoverDirtyChannel(ctx context.Context, channelID base.ChannelID) error {
	if l == nil || l.store == nil || channelID == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loaded {
		return nil
	}
	loadedMap, _, err := l.store.LoadChannelContactLabels(ctx, channelID, "")
	if err != nil {
		return err
	}
	affected := make(map[string]bool, len(loadedMap)+len(l.channel[channelID]))
	for u := range l.channel[channelID] {
		affected[u] = true
	}
	for u := range loadedMap {
		affected[u] = true
	}
	if len(loadedMap) == 0 {
		delete(l.channel, channelID)
	} else {
		l.channel[channelID] = loadedMap
	}
	delete(l.channelDirty, channelID)
	delete(l.dirtyURIs, channelID)
	for u := range affected {
		l.recomputeURILocked(u)
	}
	return nil
}

func (l *Labels) rebuildAllEffectiveLocked() {
	allURIs := make(map[string]struct{}, len(l.manual))
	for u := range l.manual {
		allURIs[u] = struct{}{}
	}
	for _, byURI := range l.channel {
		for u := range byURI {
			allURIs[u] = struct{}{}
		}
	}
	l.effective = make(map[string]map[string]struct{}, len(allURIs))
	for u := range allURIs {
		l.recomputeURILocked(u)
	}
}

func (l *Labels) recomputeURILocked(identityURI string) {
	var manualList []string
	if m := l.manual[identityURI]; len(m) > 0 {
		manualList = make([]string, 0, len(m))
		for lbl := range m {
			manualList = append(manualList, lbl)
		}
	}
	var chanLabels []string
	if ref, err := uri.ParseIdentityURI(identityURI); err == nil {
		if byURI := l.channel[base.ChannelID(ref.ChannelID)]; byURI != nil {
			chanLabels = byURI[identityURI]
		}
	}
	eff := model.ComputeEffectiveLabels(manualList, chanLabels, l.suppressed[identityURI])
	if len(eff) == 0 {
		delete(l.effective, identityURI)
		return
	}
	set := make(map[string]struct{}, len(eff))
	for _, lbl := range eff {
		set[lbl] = struct{}{}
	}
	l.effective[identityURI] = set
}
