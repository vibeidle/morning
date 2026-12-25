package cli

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
)

// toolKinds is the fixed statistics order used when payload.turn.stats has no block order.
var toolKinds = []string{"read", "search", "edit", "command", "web", "other"}

var kindPhrases = map[string]string{
	"read":    "Items read: %s",
	"search":  "Searches: %s",
	"edit":    "Items edited: %s",
	"command": "Commands run: %s",
	"web":     "Web accesses: %s",
	"other":   "Other tool uses: %s",
}

var turnVerbs = map[string]string{
	"succeeded":   "Processed",
	"failed":      "Processing failed",
	"canceled":    "Canceled",
	"interrupted": "Interrupted",
}

// turnSummary is a display subset of message.payload.turn, with keys matching the provider projection.
// Numbers decode as float64, corresponding to Web number reads.
type turnSummary struct {
	StartedAt        string     `json:"startedAt"`
	DurationMS       float64    `json:"durationMs"`
	Usage            *turnUsage `json:"usage"`
	Stats            *turnStats `json:"stats"`
	ChangedFileCount float64    `json:"changedFileCount"`
}

// turnUsage is the display subset of message.payload.turn.usage.
// Per the public wire contract, Input includes CacheRead and CacheWrite, and Total equals Input + Output.
type turnUsage struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
	Total      float64 `json:"total"`
}

type turnStats struct {
	Tools       float64            `json:"tools"`
	FailedTools float64            `json:"failedTools"`
	Kinds       map[string]float64 `json:"kinds"`
}

// turnOf reads payload.turn; missing or malformed data falls back to a zero summary, matching Web buildRows.
func turnOf(payload jsontext.Value) turnSummary {
	var wrapper struct {
		Turn jsontext.Value `json:"turn"`
	}
	var turn turnSummary
	if len(payload) == 0 || json.Unmarshal(payload, &wrapper) != nil || wrapper.Turn.Kind() != '{' {
		return turn
	}
	if json.Unmarshal(wrapper.Turn, &turn) != nil {
		return turnSummary{}
	}
	return turn
}

// turnLine is the reply-segment summary line: elapsed time while running, headline and token count after completion.
// It follows the structure and rounding rules in web/src/lib/turn.ts with English wording.
func turnLine(payload jsontext.Value, status string, now time.Time) string {
	turn := turnOf(payload)
	if status == "running" {
		return "Processing " + formatClock(runningElapsed(turn, now))
	}
	headline := turnHeadline(turn, status)
	if headline == "" {
		return ""
	}
	if turn.Usage != nil && turn.Usage.Total > 0 {
		headline += " · " + tokenText(turn.Usage.Total) + " tokens"
	}
	return headline
}

// turnUsageDetail formats an exact per-bucket token breakdown for single-message detail views
// when payload.turn.usage includes input, cache, or output counts.
func turnUsageDetail(payload jsontext.Value, status string) string {
	if status == "running" {
		return ""
	}
	turn := turnOf(payload)
	u := turn.Usage
	if u == nil || (u.Input <= 0 && u.Output <= 0 && u.CacheRead <= 0 && u.CacheWrite <= 0) {
		return ""
	}
	parts := make([]string, 0, 2)
	if u.Input > 0 || u.CacheRead > 0 || u.CacheWrite > 0 {
		inputPart := "input " + jsNumber(u.Input)
		var cache []string
		if u.CacheRead > 0 {
			cache = append(cache, "cache read "+jsNumber(u.CacheRead))
		}
		if u.CacheWrite > 0 {
			cache = append(cache, "cache write "+jsNumber(u.CacheWrite))
		}
		if len(cache) > 0 {
			inputPart += " (" + strings.Join(cache, ", ") + ")"
		}
		parts = append(parts, inputPart)
	}
	if u.Output > 0 {
		parts = append(parts, "output "+jsNumber(u.Output))
	}
	return "Tokens: " + strings.Join(parts, " · ")
}

// turnHeadline follows the Web turnHeadline structure; the tool total appears only when there are no categories.
func turnHeadline(turn turnSummary, status string) string {
	if status == "running" {
		return "Processing"
	}
	verb, ok := turnVerbs[status]
	if !ok {
		return ""
	}
	parts := []string{verb + " " + formatSpan(turn.DurationMS)}
	if stats := turn.Stats; stats != nil && stats.Tools > 0 {
		failed := ""
		if stats.FailedTools > 0 {
			failed = " (" + jsNumber(stats.FailedTools) + " failed)"
		}
		sentence := kindsSentence(stats.Kinds)
		if sentence == "" {
			sentence = "Tool calls: " + jsNumber(stats.Tools)
		}
		parts = append(parts, sentence+failed)
	}
	if turn.ChangedFileCount > 0 {
		parts = append(parts, "Files changed: "+jsNumber(turn.ChangedFileCount))
	}
	return strings.Join(parts, " · ")
}

// kindsSentence renders tool counts in fixed category order, such as reading 4 items and executing 3 commands.
func kindsSentence(kinds map[string]float64) string {
	parts := make([]string, 0, len(toolKinds))
	for _, kind := range toolKinds {
		if count := kinds[kind]; count > 0 {
			parts = append(parts, strings.Replace(kindPhrases[kind], "%s", jsNumber(count), 1))
		}
	}
	return strings.Join(parts, ", ")
}

// toolKindOf maps unknown categories to other.
func toolKindOf(kind string) string {
	if slices.Contains(toolKinds, kind) {
		return kind
	}
	return "other"
}

// formatSpan renders compact durations: "12s", "1m05s", and "1h02m".
func formatSpan(ms float64) string {
	seconds := int64(math.Max(0, jsRound(ms/1000)))
	if seconds < 60 {
		return strconv.FormatInt(seconds, 10) + "s"
	}
	if seconds < 3600 {
		return strconv.FormatInt(seconds/60, 10) + "m" + pad2(seconds%60) + "s"
	}
	return strconv.FormatInt(seconds/3600, 10) + "h" + pad2((seconds%3600)/60) + "m"
}

// formatClock renders running elapsed time as m:ss.
func formatClock(ms float64) string {
	seconds := int64(math.Max(0, math.Floor(ms/1000)))
	return strconv.FormatInt(seconds/60, 10) + ":" + pad2(seconds%60)
}

// runningElapsed extends the recorded running duration using the local clock.
func runningElapsed(turn turnSummary, now time.Time) float64 {
	started, err := time.Parse(time.RFC3339, turn.StartedAt)
	if turn.StartedAt == "" || err != nil || started.Year() <= 1 {
		return math.Max(turn.DurationMS, 0)
	}
	return math.Max(turn.DurationMS, float64(now.Sub(started).Milliseconds()))
}

// tokenText renders compact token counts, such as "1.2k".
func tokenText(n float64) string {
	if n < 1000 {
		return jsNumber(n)
	}
	if n < 1_000_000 {
		digits := 0
		if n < 10_000 {
			digits = 1
		}
		return toFixed(n/1000, digits) + "k"
	}
	return toFixed(n/1_000_000, 1) + "M"
}

// jsRound matches Math.round: 0.5 rounds toward positive infinity.
func jsRound(x float64) float64 {
	return math.Floor(x + 0.5)
}

// toFixed matches Number.prototype.toFixed: round the exact double value to the nearest n/10^digits,
// choosing the larger value on a tie. For example, the exact value of 9.95 is slightly below 9.95, yielding "9.9".
func toFixed(x float64, digits int) string {
	exact := new(big.Rat).SetFloat64(x)
	if exact == nil {
		return strconv.FormatFloat(x, 'f', digits, 64)
	}
	scaled := new(big.Rat).Mul(exact, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil)))
	if scaled.Denom().Cmp(big.NewInt(2)) == 0 {
		up := new(big.Int).Add(new(big.Int).Quo(scaled.Num(), big.NewInt(2)), big.NewInt(1))
		if scaled.Sign() < 0 {
			up.Sub(up, big.NewInt(1))
		}
		return new(big.Rat).SetFrac(up, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil)).FloatString(digits)
	}
	return strconv.FormatFloat(x, 'f', digits, 64)
}

// jsNumber matches numeric interpolation in template strings.
func jsNumber(n float64) string {
	return strconv.FormatFloat(n, 'f', -1, 64)
}

func pad2(n int64) string {
	if n < 10 {
		return "0" + strconv.FormatInt(n, 10)
	}
	return strconv.FormatInt(n, 10)
}
