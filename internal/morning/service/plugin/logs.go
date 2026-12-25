package plugin

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const (
	maxPluginLogEntriesPerPackage = 200
	defaultPluginLogLimit         = 100
	maxPluginLogPackages          = 128
	maxPluginLogMessageBytes      = 4096
)

var fileLineColPattern = regexp.MustCompile(`([A-Za-z0-9_./-]+\.[A-Za-z0-9]+:\d+:\d+)`)

type pluginLogRing struct {
	entries  []model.PluginLogEntry
	nextSeq  int64
	lastUsed time.Time
}

// RecordLog appends one bounded diagnostic log entry to the in-memory ring buffer for pkg.
func (s *Service) RecordLog(pkg string, entry model.PluginLogEntry) {
	if s == nil || !id.ValidPackageName(pkg) {
		return
	}
	msg := strings.TrimSpace(entry.Message)
	if msg == "" {
		return
	}
	if len(msg) > maxPluginLogMessageBytes {
		msg = msg[:maxPluginLogMessageBytes]
	}
	entry.Message = msg
	entry.Source = cmp.Or(strings.TrimSpace(entry.Source), "runtime")
	entry.Level = normalizePluginLogLevel(entry.Level)
	entry.Frame = strings.TrimSpace(entry.Frame)
	entry.Location = strings.TrimSpace(entry.Location)
	if entry.Location == "" {
		entry.Location = extractFileLineCol(msg)
	}
	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	if entry.Timestamp.IsZero() {
		entry.Timestamp = nowFn()
	}

	s.logMu.Lock()
	defer s.logMu.Unlock()
	if s.pluginLogs == nil {
		s.pluginLogs = make(map[string]*pluginLogRing)
	}
	ring := s.pluginLogs[pkg]
	if ring == nil {
		if len(s.pluginLogs) >= maxPluginLogPackages {
			evictOldestPluginLogRing(s.pluginLogs)
		}
		ring = &pluginLogRing{}
		s.pluginLogs[pkg] = ring
	}
	ring.nextSeq++
	entry.Seq = ring.nextSeq
	ring.lastUsed = entry.Timestamp
	ring.entries = append(ring.entries, entry)
	if len(ring.entries) > maxPluginLogEntriesPerPackage {
		excess := len(ring.entries) - maxPluginLogEntriesPerPackage
		ring.entries = slices.Clone(ring.entries[excess:])
	}
}

// RecordViewLog appends one iframe console or view error diagnostic for pkg.
func (s *Service) RecordViewLog(pkg, frame, level, location, message string) {
	s.RecordLog(pkg, model.PluginLogEntry{
		Source:   "view",
		Level:    cmp.Or(level, "error"),
		Frame:    cmp.Or(frame, "frame"),
		Location: location,
		Message:  message,
	})
}

// ListLogs returns recent in-memory runtime and view console logs for the named plugin package.
func (s *Service) ListLogs(ctx context.Context, name string, sinceSeq int64, limit int) ([]model.PluginLogEntry, error) {
	if _, _, err := s.adminContext(ctx); err != nil {
		return nil, err
	}
	if !id.ValidPackageName(name) {
		return nil, errors.ErrInvalidArgument.New("Invalid plugin package name: " + name)
	}
	if limit <= 0 {
		limit = defaultPluginLogLimit
	}
	if limit > maxPluginLogEntriesPerPackage {
		limit = maxPluginLogEntriesPerPackage
	}

	s.logMu.Lock()
	defer s.logMu.Unlock()
	ring := s.pluginLogs[name]
	if ring == nil || len(ring.entries) == 0 {
		return []model.PluginLogEntry{}, nil
	}
	filtered := make([]model.PluginLogEntry, 0, len(ring.entries))
	for _, entry := range ring.entries {
		if entry.Seq > sinceSeq {
			filtered = append(filtered, entry)
		}
	}
	if len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
	}
	return slices.Clone(filtered), nil
}

func normalizePluginLogLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "error":
		return "error"
	case "warn", "warning":
		return "warn"
	default:
		return "info"
	}
}

func extractFileLineCol(text string) string {
	return fileLineColPattern.FindString(text)
}

func evictOldestPluginLogRing(rings map[string]*pluginLogRing) {
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, ring := range rings {
		if first || ring.lastUsed.Before(oldestTime) {
			oldestKey = k
			oldestTime = ring.lastUsed
			first = false
		}
	}
	if oldestKey != "" {
		delete(rings, oldestKey)
	}
}
