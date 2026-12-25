package model

import (
	"sync"
	"sync/atomic"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
)

// SessionTargetState classifies the live-connection arbitration state for a session's target identity.
type SessionTargetState int

const (
	// SessionTargetUnconfirmed indicates no authoritative live observation has been recorded in the current connection epoch.
	SessionTargetUnconfirmed SessionTargetState = iota
	// SessionTargetResolved indicates a confirmed live target (group-first: GroupID takes precedence over ContactID).
	SessionTargetResolved
	// SessionTargetAuthoritativeUnknown indicates an authoritative live snapshot confirmed both GroupID and ContactID are empty.
	SessionTargetAuthoritativeUnknown
)

// SessionTargetSnapshot is an immutable arbitrated view of a session's target identity in the current connection epoch.
type SessionTargetSnapshot struct {
	State         SessionTargetState
	GroupID       string
	ContactID     string
	ChannelEpoch  uint64
	ObsSeq        uint64
	BackupEnabled bool
}

type sessionTargetKey struct {
	channelID base.ChannelID
	sessionID string
}

type sessionTargetRecord struct {
	state        SessionTargetState
	groupID      string
	contactID    string
	channelEpoch uint64
	obsSeq       uint64
}

// SessionTargets arbitrates live-connection session -> (groupID, contactID) mappings in memory for zero-DB rule matching.
// It never warms up from historical backup.db on restart; only live observations confirmed in the current connection epoch
// can authorize label-based rules on channels with independent session mappings.
type SessionTargets struct {
	obsSeq atomic.Uint64

	mu            sync.RWMutex
	channelEpochs map[base.ChannelID]uint64
	backupEnabled map[base.ChannelID]bool
	records       map[sessionTargetKey]sessionTargetRecord
}

// NewSessionTargets creates an empty live-connection session target arbitrator.
func NewSessionTargets() *SessionTargets {
	return &SessionTargets{
		channelEpochs: make(map[base.ChannelID]uint64),
		backupEnabled: make(map[base.ChannelID]bool),
		records:       make(map[sessionTargetKey]sessionTargetRecord),
	}
}

// BeginObservation captures the channel's current connection epoch and a strictly monotonic observation sequence
// BEFORE issuing an online RPC, starting a backup sync round, or ingesting a live event.
func (st *SessionTargets) BeginObservation(channelID base.ChannelID) (epoch uint64, seq uint64) {
	if st == nil {
		return 0, 0
	}
	seq = st.obsSeq.Add(1)
	st.mu.RLock()
	epoch = st.channelEpochs[channelID]
	st.mu.RUnlock()
	return epoch, seq
}

// SetBackupEnabled records whether a channel has message backup enabled (and therefore uses live-confirmed session mappings).
func (st *SessionTargets) SetBackupEnabled(channelID base.ChannelID, enabled bool) {
	if st == nil || channelID == "" {
		return
	}
	st.mu.Lock()
	st.backupEnabled[channelID] = enabled
	st.mu.Unlock()
}

// InvalidateChannel increments the channel's connection epoch and evicts all cached session targets for that channel.
// Call on channel disconnect, backup pause, backup delete, or channel delete.
func (st *SessionTargets) InvalidateChannel(channelID base.ChannelID) {
	if st == nil || channelID == "" {
		return
	}
	st.mu.Lock()
	st.channelEpochs[channelID]++
	for k := range st.records {
		if k.channelID == channelID {
			delete(st.records, k)
		}
	}
	st.mu.Unlock()
}

// Observe arbitrates an incoming session target observation against the current channel epoch and observation sequence.
// It returns the current arbitrated snapshot after applying (or rejecting) the observation.
func (st *SessionTargets) Observe(channelID base.ChannelID, sessionID, groupID, contactID string, authoritative bool, epoch, seq uint64) SessionTargetSnapshot {
	if st == nil || channelID == "" || sessionID == "" {
		return SessionTargetSnapshot{}
	}

	normGroup, normContact := groupID, contactID
	if normGroup != "" {
		normContact = ""
	}
	nextState := SessionTargetAuthoritativeUnknown
	if normGroup != "" || normContact != "" {
		nextState = SessionTargetResolved
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	curEpoch := st.channelEpochs[channelID]
	backupOn := st.backupEnabled[channelID]
	key := sessionTargetKey{channelID: channelID, sessionID: sessionID}
	existing, hasExisting := st.records[key]

	currentSnap := func() SessionTargetSnapshot {
		if !hasExisting || existing.channelEpoch != curEpoch {
			return SessionTargetSnapshot{
				State:         SessionTargetUnconfirmed,
				ChannelEpoch:  curEpoch,
				BackupEnabled: backupOn,
			}
		}
		return SessionTargetSnapshot{
			State:         existing.state,
			GroupID:       existing.groupID,
			ContactID:     existing.contactID,
			ChannelEpoch:  existing.channelEpoch,
			ObsSeq:        existing.obsSeq,
			BackupEnabled: backupOn,
		}
	}

	if epoch != curEpoch {
		return currentSnap()
	}
	if !authoritative && normGroup == "" && normContact == "" {
		return currentSnap()
	}

	if hasExisting && existing.channelEpoch == curEpoch {
		if seq < existing.obsSeq {
			return currentSnap()
		}
		if seq == existing.obsSeq {
			if existing.state == nextState && existing.groupID == normGroup && existing.contactID == normContact {
				return currentSnap()
			}
			return currentSnap()
		}
	}

	rec := sessionTargetRecord{
		state:        nextState,
		groupID:      normGroup,
		contactID:    normContact,
		channelEpoch: curEpoch,
		obsSeq:       seq,
	}
	st.records[key] = rec
	return SessionTargetSnapshot{
		State:         rec.state,
		GroupID:       rec.groupID,
		ContactID:     rec.contactID,
		ChannelEpoch:  rec.channelEpoch,
		ObsSeq:        rec.obsSeq,
		BackupEnabled: backupOn,
	}
}

// Lookup returns the current arbitrated snapshot for (channelID, sessionID) without touching storage.
func (st *SessionTargets) Lookup(channelID base.ChannelID, sessionID string) SessionTargetSnapshot {
	if st == nil || channelID == "" || sessionID == "" {
		return SessionTargetSnapshot{}
	}
	st.mu.RLock()
	curEpoch := st.channelEpochs[channelID]
	backupOn := st.backupEnabled[channelID]
	rec, ok := st.records[sessionTargetKey{channelID: channelID, sessionID: sessionID}]
	st.mu.RUnlock()
	if !ok || rec.channelEpoch != curEpoch {
		return SessionTargetSnapshot{
			State:         SessionTargetUnconfirmed,
			ChannelEpoch:  curEpoch,
			BackupEnabled: backupOn,
		}
	}
	return SessionTargetSnapshot{
		State:         rec.state,
		GroupID:       rec.groupID,
		ContactID:     rec.contactID,
		ChannelEpoch:  rec.channelEpoch,
		ObsSeq:        rec.obsSeq,
		BackupEnabled: backupOn,
	}
}

// MatchesRule evaluates rule against (channelID, sessionID) using the arbitrated live target and zero-DB label lookup.
// Label-free rules retain exact existing semantics; authoritative unknown and unconfirmed backup-backed sessions reject label matches.
func (st *SessionTargets) MatchesRule(rule SessionRules, channelID base.ChannelID, sessionID string, hasLabels SessionLabelLookup) bool {
	ref := SessionRef{ChannelID: channelID, SessionID: sessionID}
	if !rule.Matches(ref) {
		return false
	}
	if len(rule.Labels) == 0 {
		return true
	}
	if hasLabels == nil || sessionID == "" {
		return false
	}
	if st == nil {
		return rule.MatchesWithLabels(ref, "", "", hasLabels)
	}
	snap := st.Lookup(channelID, sessionID)
	switch snap.State {
	case SessionTargetResolved:
		if snap.GroupID != "" {
			return hasLabels(uri.FormatIdentityURI(string(channelID), IdentityKindGroup, snap.GroupID), rule.Labels)
		}
		if snap.ContactID != "" {
			return hasLabels(uri.FormatIdentityURI(string(channelID), IdentityKindContact, snap.ContactID), rule.Labels)
		}
		return false
	case SessionTargetAuthoritativeUnknown:
		return false
	default:
		if snap.BackupEnabled {
			return false
		}
		return rule.MatchesWithLabels(ref, "", "", hasLabels)
	}
}

// MatchesRuleFromBackup evaluates rule against a session row returned from offline/paused backup storage.
// Label-free rules keep normal matching; label rules only match when confirmed live in the current connection epoch
// and never fall back to sessionID on unconfirmed historical rows.
func (st *SessionTargets) MatchesRuleFromBackup(rule SessionRules, channelID base.ChannelID, sessionID string, hasLabels SessionLabelLookup) bool {
	ref := SessionRef{ChannelID: channelID, SessionID: sessionID}
	if !rule.Matches(ref) {
		return false
	}
	if len(rule.Labels) == 0 {
		return true
	}
	if hasLabels == nil || sessionID == "" || st == nil {
		return false
	}
	snap := st.Lookup(channelID, sessionID)
	if snap.State != SessionTargetResolved {
		return false
	}
	if snap.GroupID != "" {
		return hasLabels(uri.FormatIdentityURI(string(channelID), IdentityKindGroup, snap.GroupID), rule.Labels)
	}
	if snap.ContactID != "" {
		return hasLabels(uri.FormatIdentityURI(string(channelID), IdentityKindContact, snap.ContactID), rule.Labels)
	}
	return false
}
