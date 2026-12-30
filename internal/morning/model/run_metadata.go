package model

import (
	"cmp"
	"path"
	"strings"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
)

// MaxRunSearchTextBytes bounds persisted Run search_text so scans never grow with full report bodies.
const MaxRunSearchTextBytes = 4096

// RunProducedAttention summarizes one unresolved Outbox draft/attention task or pending_action created by a Run.
type RunProducedAttention struct {
	Kind   string
	ID     string
	Title  string
	Status string
	Bucket string
}

// RunsWorkbenchPage holds the three-segment Run list hydrated with Bot names and produced attention counts.
type RunsWorkbenchPage struct {
	Queued                   []workflowmodel.Run
	Runs                     []workflowmodel.Run
	UnrecordedTerminals      []workflowmodel.Run
	QueuedTotal              int64
	RunsTotal                int64
	UnrecordedTerminalsTotal int64
	NextCursor               string
	BotNames                 map[string]string
	ProducedAttentionCounts  map[base.RunID]int64
}

// SessionDisplayName resolves the canonical user-visible display name for a Group or Contact (Remark > DisplayName > Name).
func SessionDisplayName(remark, displayName, name string) string {
	return cmp.Or(strings.TrimSpace(remark), strings.TrimSpace(displayName), strings.TrimSpace(name))
}

// RunHydration holds per-Run Bot display name and unresolved attention items produced by that Run.
type RunHydration struct {
	BotName           string
	ProducedAttention []RunProducedAttention
}

// ArtifactDisplayName derives a clean display name from a workspace artifact path and kind.
func ArtifactDisplayName(p, kind string) string {
	baseName := path.Base(strings.TrimSuffix(strings.TrimSpace(p), "/"))
	if baseName == "" || baseName == "." || baseName == "/" {
		return p
	}
	if kind == "document" {
		baseName = strings.TrimSuffix(baseName, ".md")
	} else if kind == "table" {
		baseName = strings.TrimSuffix(baseName, ".data")
	}
	return baseName
}

// IsAnalyzeIndexDocument reports whether a document path refers to an ANALYZE index page,
// matching "ANALYZE" with an optional case-insensitive ".md" suffix.
func IsAnalyzeIndexDocument(p string) bool {
	trimmed := strings.TrimSpace(p)
	baseName := path.Base(strings.TrimSuffix(trimmed, "/"))
	if baseName == "" || baseName == "." || baseName == "/" {
		baseName = trimmed
	}
	if len(baseName) > 3 && strings.EqualFold(baseName[len(baseName)-3:], ".md") {
		baseName = baseName[:len(baseName)-3]
	}
	return strings.EqualFold(baseName, "ANALYZE")
}

// PrimaryReportIndex selects the primary document report index from Run outputs.
// It returns the latest document whose display name is not "ANALYZE", or -1 when no formal report document exists.
func PrimaryReportIndex(outputs []RunOutput) int {
	primaryIdx := -1
	for idx, item := range outputs {
		if item.Kind != "document" {
			continue
		}
		cleanPath := strings.TrimSpace(item.Path)
		nodeID := string(item.NodeID)
		if cleanPath == "" && nodeID == "" {
			continue
		}
		displayPath := cleanPath
		if displayPath == "" {
			displayPath = nodeID
		}
		if !IsAnalyzeIndexDocument(displayPath) {
			primaryIdx = idx
		}
	}
	return primaryIdx
}

// HasPrimaryReport reports whether the given Run outputs contain a primary report document.
func HasPrimaryReport(outputs []RunOutput) bool {
	return PrimaryReportIndex(outputs) >= 0
}

// ClassifyRunKind derives the persisted RunKind classification from frozen Run metadata and configuration.
func ClassifyRunKind(existingKind, botID, automationID string, cfg RunConfig) string {
	if existingKind == RunKindTrial || (cfg.Governance != nil && cfg.Governance.DryRun) {
		return RunKindTrial
	}
	if kind := strings.TrimSpace(cfg.RunKind); kind != "" {
		return kind
	}
	if kind := strings.TrimSpace(existingKind); kind != "" {
		return kind
	}
	if botID != "" || cfg.BotID != "" {
		return RunKindBot
	}
	if automationID != "" {
		return RunKindAutomation
	}
	return RunKindManual
}

// AssembleRunSearchText concatenates deduplicated non-empty metadata snippets into a <= 4 KiB UTF-8 search string.
// Callers must pass only lightweight metadata (title, summary, Bot name, source session name, artifact name) and never full report bodies.
func AssembleRunSearchText(parts ...string) string {
	seen := make(map[string]struct{}, len(parts))
	cleaned := make([]string, 0, len(parts))
	for _, raw := range parts {
		s := strings.Join(strings.Fields(strings.ToValidUTF8(raw, "")), " ")
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		cleaned = append(cleaned, s)
	}
	joined := strings.Join(cleaned, " ")
	if len(joined) <= MaxRunSearchTextBytes {
		return joined
	}
	cut := MaxRunSearchTextBytes
	for cut > 0 && !utf8.RuneStart(joined[cut]) {
		cut--
	}
	return strings.TrimSpace(joined[:cut])
}
