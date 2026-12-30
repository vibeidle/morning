package analyze

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/vibeidle/morning/internal/morning/model"
)

// SkillAnalyzeSummaryID aliases model.SkillAnalyzeSummaryID for package callers.
const SkillAnalyzeSummaryID = model.SkillAnalyzeSummaryID

// MaxAnalyzeSummarySkillBytes pins the upper bound of the built-in analyze-summary Skill body
// so every Agent step stays lean in prompt context (C10).
const MaxAnalyzeSummarySkillBytes = 12600

const analyzeSummarySkillName = "Analyze Summary (Library Semantic Methodology)"

const analyzeSummarySkillDescription = "General suffixless Library semantic analysis methodology: multi-segment sampling, free/session/day/week/month grain, deterministic set stats, match upsert, gap retry, option merge, and structured reports."

// historicalAnalyzeSummaryNameSHA256 records SHA-256 digests of unmodified built-in default names
// (v1 Chinese and v2/v3 "Analyze Summary (Library 5-Step Workflow)") so EnsureDefaultSkills upgrades
// default names to v4 while preserving any custom user-chosen name.
var historicalAnalyzeSummaryNameSHA256 = map[string]struct{}{
	"5ba3e11abf119c4f462c32295181f6b04f6a5457a172673c3bee66cbd8f4fce1": {},
	"be6aec548ebca4fae00361a1334fc18c46da225316cb4792bc794012bf5748fa": {},
}

// historicalAnalyzeSummaryDescriptionSHA256 records SHA-256 digests of unmodified built-in default
// descriptions from v1 through v3 so EnsureDefaultSkills upgrades them to v4 while preserving custom descriptions.
var historicalAnalyzeSummaryDescriptionSHA256 = map[string]struct{}{
	"dc34cf33bf4ea9c1b1d57bf222c4aeb1a4ba7a73f36611b74d06dee0d8a4f5e7": {},
	"dd88b385e28f696a09478c4f213126d30d1ec19043fca0d237a0b7b683b37631": {},
	"c68b3f2718acc5ffb18e4b8aa766c733331a0f9bb4d8eff30bc919ad0f545930": {},
	"6e2d54134cdd62d56f8994fda0ac385589790c99fe154ec96f335a96708f2a22": {},
}

// historicalAnalyzeSummaryContentSHA256 records exact SHA-256 digests of every previously shipped
// unmodified built-in analyze-summary Skill body (v1 through v4.2 / b68e50bcb) so EnsureDefaultSkills
// upgrades default installations smoothly while never overwriting user-edited skills.
var historicalAnalyzeSummaryContentSHA256 = map[string]struct{}{
	"e2d480dec4a753741a62ba95fbe656521b4ba98372f839939fc8a71cf14d7dcd": {},
	"95bdb16998ed955b139bbe1469086cd171255996d2ea06fe4a29ff383e1cc951": {},
	"322df4545cfe4f006e2e6d10b2ba47d817b788b932f362862429558ffac124c5": {},
	"2b99cf78655ebb7f25b00d48f06adfc6a99fc6ba4e85b686aba6340454dd4e00": {},
	"f839969d930ff7aaa5389b499d4f05d1d99a97d339e4a52fe2e2cf253aed8769": {},
	"1e8d472c13e923ae6cb56d9946bdd112160cf12bc61bc587336dc7ff33f3252e": {},
	"83c7b4bb68fcd69cc3b5b96d5e720e90ad476648b16df4c1550004843d4a68a8": {},
	"c5c55012bc73b33a42a686fda9c3ea867d8b8264ba665511e35f80133e335f7e": {},
	"cc391ba40b389346ec4c724b5f544e9ea670d85011259bd8749887c9bee1c870": {},
	"da44896b55f119c5ab39c584365221140f5d18ba46aa8d037efb89aa042fee7a": {},
	"48b71249c23a9d77c96787c80023c4f7a4c52bc52c5bc52e13fa0e31587315a3": {},
	"871c25b02d22bcc63686c4f14e1e524081b31491bdab94ff1d167b1903586f03": {},
	"5c022511d216a6a22399c3dbaf264eeaad42fb3639a2bd61a273b401621dbd97": {},
	"f13ff1995333bbdda3b87fab1a5cd8cb3e0b3bb8f9153975e954631d99d2416e": {},
	"b02aa70942bf949c928165504568f9d85eaedc2c0930efef4da588f57b8590c9": {},
	"8d69f4a3e2ce7b0a62a45b439a22cadc0f2fca0b69e91db49d46ac98dabd56f6": {},
	"f4995cf3ba50d1f45172d551f48a24ac2c97291bd41777b3bb5193d0f99d880c": {},
	"40d5419a7ee1178fd53b5bd332627003797b6520c362a13c8272207c1a83815b": {},
	"59b25d2aae72ce3de3f935cff274eddf8b67a9ced33bcc8c5105946e7c90f661": {},
	"79f1a350dd45fcf915f8ace71d6de7d74d3ca2d1f0af36d70894fd1d3ee86835": {},
}

func matchesSHA256Set(value string, set map[string]struct{}) bool {
	sum := sha256.Sum256([]byte(value))
	_, ok := set[hex.EncodeToString(sum[:])]
	return ok
}

const analyzeSummarySkillContent = `# Session Semantic Analysis & Library Methodology

Analyze chat sessions over a time window and persist intelligence in Morning Library using **suffixless** document and table names (never append .md or .data).

## Direct Tool Signatures & Turn Batching (Skip Tool Discovery)
Invoke core tools **directly via call** and batch independent calls in one turn (executed serially by the Runner):

- ` + "`doc.search`" + `: ` + "`{\"q\":\"morning://channels/...\",\"kinds\":[\"document\"]}`" + `
- ` + "`doc.list`" + `: ` + "`{\"path\":\"/collections/...\"}" + "`" + ` (no trailing ` + "`/`" + `; only on confirmed dirs or parent channel dir when canonical URI is absent)
- ` + "`doc.read`" + `: ` + "`{\"path\":\"/collections/.../ANALYZE\"}`" + `
- ` + "`doc.write`" + `: ` + "`{\"path\":\"/collections/.../reports/YYYY-MM-DD_Title\",\"content\":\"...\"}`" + ` (omit ` + "`ifMatch`" + ` to create; pass ` + "`doc.read`" + ` ` + "`etag`" + ` as ` + "`ifMatch`" + ` to overwrite)
- ` + "`table.create`" + `: ` + "`{\"table\":\"/collections/.../Table Name\",\"fields\":[{\"name\":\"Title\",\"kind\":\"text\",\"description\":\"...\",\"primary\":true},{\"name\":\"Category\",\"kind\":\"select\",\"description\":\"...\",\"config\":{\"options\":[{\"name\":\"...\"},{\"name\":\"" + "\u5176\u4ed6" + "\"}]}},{\"name\":\"\u53c2\u4e0e\u8005\",\"kind\":\"identity\",\"config\":{\"multiple\":true}},{\"name\":\"\u53c2\u4e0e\u4eba\u6570\",\"kind\":\"number\"},{\"name\":\"\u8ba8\u8bba\u65e5\u671f\",\"kind\":\"date\",\"config\":{\"withTime\":false}},{\"name\":\"\u8bc1\u636e\",\"kind\":\"message\",\"config\":{\"multiple\":true}},{\"name\":\"\u7ebf\u7a0b\u6839\",\"kind\":\"message\"},{\"name\":\"\u7ebf\u7a0b\u6d88\u606f\u6570\",\"kind\":\"number\"},{\"name\":\"\u7ebf\u7a0b\u53c2\u4e0e\u4eba\u6570\",\"kind\":\"number\"},{\"name\":\"message\",\"kind\":\"message\",\"description\":\"Primary anchor\"}],\"initialView\":{\"hidden\":[\"message\",\"\u7ebf\u7a0b\u6839\"]}}`" + ` (` + "`hidden`" + ` only in ` + "`initialView`" + `)
- ` + "`table.schema`" + `: ` + "`{\"table\":\"...\",\"fields\":[\"Category\"],\"full\":true}`" + ` (omit ` + "`full`" + ` unless reading 1 field; returns ` + "`table.definitionETag`" + ` & option IDs)
- ` + "`table.column`" + `: ` + "`{\"op\":\"alter\",\"table\":\"...\",\"field\":\"Category\",\"ifDefinitionETag\":\"...\",\"set\":{\"optionOps\":[{\"op\":\"merge\",\"id\":\"opt_src\",\"into\":\"opt_dst\"}]}}`" + `
- ` + "`table.query`" + `: ` + "`{\"table\":\"...\",\"limit\":500,\"compact\":true,\"sort\":[{\"field\":\"\u8ba8\u8bba\u65e5\u671f\"}]}`" + ` (while ` + "`has_more_after`" + ` is ` + "`true`" + `, pass ` + "`after_cursor`" + ` verbatim as ` + "`\"cursor\"`" + `)
- ` + "`table.aggregate`" + `: ` + "`{\"table\":\"...\",\"aggregate\":[{\"name\":\"count\",\"op\":\"count\"}],\"groupBy\":[\"...\"]}`" + `
- ` + "`table.upsert`" + `: ` + "`{\"table\":\"...\",\"rows\":[...],\"match\":[\"...\"],\"createOptions\":true}`" + `
- ` + "`message.read`" + `: ` + "`{\"channelID\":\"...\",\"sessionID\":\"...\",\"recent\":20}`" + ` (never mix ` + "`recent`" + ` with ` + "`start`" + `/` + "`end`" + `); or ` + "`{\"channelID\":\"...\",\"sessionID\":\"...\",\"start\":\"<RFC3339>\",\"end\":\"<RFC3339>\",\"limit\":20}`" + ` — defaults to ` + "`format:\"transcript\"`" + ` (pass ` + "`\"format\":\"json\"`" + ` only when structured ` + "`items[]`" + ` is needed)
- ` + "`analyze.map`" + `: ` + "`{\"channelID\":\"...\",\"sessionID\":\"...\",\"start\":\"<RFC3339>\",\"end\":\"<RFC3339>\",\"timezone\":\"Asia/Shanghai\",\"table\":\"...\",\"ledger\":\"/collections/.../\u5206\u6790\u53f0\u8d26\",\"set\":{\"\u8ba8\u8bba\u65e5\u671f\":\"$anchor.date\",\"\u53c2\u4e0e\u4eba\u6570\":\"$row.participantCount\",\"\u7ebf\u7a0b\u6839\":\"$thread.root\",\"\u7ebf\u7a0b\u6d88\u606f\u6570\":\"$thread.messageCount\",\"\u7ebf\u7a0b\u53c2\u4e0e\u4eba\u6570\":\"$thread.senderCount\"},\"prompt\":\"...\"}`" + `
- ` + "`analyze.reduce`" + `: ` + "`{\"table\":\"...\",\"prompt\":\"...\",\"filter\":{\"op\":\"and\",\"args\":[{\"op\":\"gte\",\"field\":\"\u8ba8\u8bba\u65e5\u671f\",\"value\":\"2026-01-01\"},{\"op\":\"lte\",\"field\":\"\u8ba8\u8bba\u65e5\u671f\",\"value\":\"2026-01-07\"}]},\"groupByField\":\"\u7ebf\u7a0b\u6839\",\"weightField\":\"\u7ebf\u7a0b\u6d88\u606f\u6570\",\"maxEvents\":20,\"topClusterAudit\":30}`" + `
- Optional when canonical URI is absent: ` + "`directory.search`" + `, ` + "`identity.get`" + `.

## Naming, Language & Cross-Linking
- **Match the specified Output language (app locale) or user request language strictly** (ignore English Skill/wrapper boilerplate; fall back to chat language only if unspecified) for table, column, prompt, and report names; keep only ` + "`ANALYZE`" + `, hidden ` + "`message`" + `, and ledger keys (` + "`start`" + `, ` + "`end`" + `, ` + "`topic`" + `, ` + "`reportPath`" + `, ` + "`messageCount`" + `, ` + "`runID`" + `, ` + "`notes`" + `).
- **Perspective tables (no date-named tables)**: reuse one dateless table per perspective (add missing columns via ` + "`table.column`" + `); create separate tables for distinct perspectives (e.g. topics vs. sentiment) and note them in ` + "`ANALYZE`" + `.
- **Cross-link sibling Library documents and tables**: ` + "`[Document or Table Name](/collections/.../Name)`" + ` or ` + "`[Name](</collections/.../Name>)`" + ` when paths contain spaces/parentheses.
- **Direct entity links**: cite people/groups/sessions with ` + "`[DisplayName](identityURI)`" + ` or ` + "`<identityURI>`" + ` directly; **NEVER** write ` + "`Name [\u8054\u7cfb](uri)`" + ` or ` + "`[](uri)`" + `.

## Step 1: Exploration & Multi-Segment Sampling
- Batch read-only calls with **zero blind 404s** (executed serially by the Runner):
  - With canonical URI (` + "`morning://channels/...`" + `), call **ONLY** ` + "`doc.search({\"q\":\"<canonicalURI>\",\"kinds\":[\"document\"]})`" + ` to find ` + "`ANALYZE`" + ` — **never** blindly call ` + "`doc.list`" + ` on an unverified entity dir. Only use ` + "`directory.search`" + `/` + "`identity.get`" + ` or ` + "`doc.list`" + ` on ` + "`/collections/{channelName}`" + ` when canonical URI is absent. Call ` + "`doc.read`" + ` on ` + "`ANALYZE`" + ` only once confirmed present. Reuse existing dir; else default ` + "`/collections/{channelName}/{entityName}`" + ` (no trailing slash).
  - **Sample messages first**: ` + "`message.read`" + ` with ` + "`recent: 20`" + ` (short) or 2–3 batched ` + "`start`" + `/` + "`end`" + `/` + "`limit: 20`" + ` calls across start/mid/end (multi-day). Never judge by group name alone.

## Step 2: Grain, Schema & Deterministic ` + "`set`" + `
- **Omit ` + "`grain`" + ` (free extraction)**: 0..N consolidated threads/chunk (**~8–20 threads/chunk**; merge follow-ups/replies instead of micro-records); dedupes by ` + "`message`" + ` anchor or ` + "`match`" + `.
- **` + "`grain: \"session\"`" + `**: 1 consolidated profile row/session (merges prior state). **` + "`grain: \"day\" | \"week\" | \"month\"`" + `**: 1 row per non-empty bucket (auto-expands to full bucket).
- **200-unit budget**: at most **200** units/call.

**Schema & ` + "`set`" + ` rules**:
- Give business columns concrete ` + "`description`" + `s. Standard topic tables include **` + "\u53c2\u4e0e\u8005" + `** (` + "`identity[]`" + `), **` + "\u53c2\u4e0e\u4eba\u6570" + `** (` + "`$row.participantCount`" + `), **` + "\u8ba8\u8bba\u65e5\u671f" + `** (` + "`$anchor.date`" + `), **` + "\u8bc1\u636e" + `** (` + "`message[]`" + `), **` + "\u7ebf\u7a0b\u6839" + `** (` + "`$thread.root`" + `, single-value ` + "`kind:\"message\"`" + `), **` + "\u7ebf\u7a0b\u6d88\u606f\u6570" + `** (` + "`$thread.messageCount`" + `), **` + "\u7ebf\u7a0b\u53c2\u4e0e\u4eba\u6570" + `** (` + "`$thread.senderCount`" + `).
- Preset **4–8 options including "Other" / "` + "\u5176\u4ed6" + `"** on ` + "`select`" + `/` + "`multiSelect`" + `; never contradict them in ` + "`prompt`" + ` (Stage B auto-consolidates).
- Keep primary ` + "`message`" + ` single-value hidden (` + "`\"kind\":\"message\"`" + `, ` + "`initialView: {\"hidden\":[\"message\"]}`" + `); use ` + "`message[]`" + ` (` + "`config:{\"multiple\":true}`" + `) for auxiliary evidence (` + "`\u8bc1\u636e`" + `), never ` + "`kind:\"text\"`" + `. CRM uses single-value ` + "`\"kind\":\"identity\"`" + ` for customer group.
- **Deterministic ` + "`set`" + ` placeholders** (host-filled): ` + "`$anchor.date`" + `, ` + "`$row.participantCount`" + `, ` + "`$thread.root`" + `, ` + "`$thread.messageCount`" + `, ` + "`$thread.senderCount`" + `, ` + "`$unit.messageCount`" + `, ` + "`$unit.activeSenderCount`" + `, ` + "`$unit.topSender`" + `, ` + "`$bucket.date`" + `, ` + "`$bucket.start`" + `, ` + "`$session.uri`" + `, ` + "`$session.identityURI`" + `.

**Scenarios (adapt freely)**:
- *Topic chat*: Title, Category, Highlights + standard columns above.
- *Daily/monthly stats* (` + "`grain: \"day\"|\"month\"`" + `, ` + "`match: [\"Session\",\"Date\"]`" + `): Session (` + "`$session.uri`" + `), Date (` + "`$bucket.date`" + `), Messages (` + "`$unit.messageCount`" + `), Active (` + "`$unit.activeSenderCount`" + `), Top Speaker (` + "`$unit.topSender`" + `), Mood, Summary.
- *Customer CRM* (` + "`grain: \"session\"`" + `, ` + "`match: [\"Customer Group\"]`" + `): Customer Group (` + "`$session.identityURI`" + `), Session (` + "`$session.uri`" + `), Stage, Needs, Risks, Next Step, Contacts (` + "`identity[]`" + `).

Bootstrap ` + "`{dir}/ANALYZE`" + ` (line 1: ` + "`[Entity Name](morning://channels/{channelID}/(contacts|groups)/{sourceID})`" + `), ledger table (create via ` + "`table.create`" + ` first; host only auto-adds missing machine columns), and domain tables in Step 2; skip querying empty new tables.

## Step 3: Incremental ` + "`analyze.map`" + `, Gap Retry & Taxonomy
- Invoke ` + "`analyze.map`" + ` and ` + "`analyze.reduce`" + ` directly via ` + "`call`" + `; never wrap them inside ` + "`execute`" + `. Do **not** split windows unless the 200-unit budget is exceeded.
- **Host-managed ` + "`ledger`" + `** (single-session free mode with ` + "`table`" + `): pass ` + "`ledger`" + ` alongside ` + "`prompt`" + `, ` + "`timezone`" + `, and ` + "`set`" + `/` + "`match`" + `. Host diffs half-open covered ranges and writes back coverage automatically:
  - On ` + "`skipped: true`" + `, skip Map and go straight to Step 4 using ` + "`ledgerKey`" + ` for final backfill.
  - With non-empty ` + "`reusedRanges`" + `, ` + "`stats`" + `/` + "`runTotals`" + `/` + "`topSenders`" + `/` + "`totalRows`" + ` reflect **only newly mapped ranges** (small windows may have smaller ` + "`$thread.messageCount`" + `). Disclose ` + "`table_has_untracked_rows`" + ` if warned.
- **Resume & retry with ` + "`ledger`" + `**: if ` + "`coverage`" + ` (` + "`complete`" + `, ` + "`actualStart`" + `, ` + "`reason`" + `) has ` + "`complete: false`" + ` (` + "`budget_exhausted`" + `, ` + "`rate_limited`" + `, ` + "`work_budget`" + `) or ` + "`netGaps`" + ` has transient/timeout gaps, re-run the **exact same ` + "`analyze.map`" + ` call with ` + "`ledger`" + `** once (stop and disclose if ` + "`from_backup`" + `/offline). Never repeatedly retry ` + "`<= 16`" + `-message policy leaves already isolated by host bisection — disclose in Data Coverage Notes.
- **Taxonomy**: inspect ` + "`fieldStats`" + `; ` + "`table.column`" + ` (` + "`op:\"alter\"`" + `, ` + "`optionOps:[{\"op\":\"merge\",\"id\":\"<src>\",\"into\":\"<dst>\"}]`" + `) merges duplicate options if needed.

## Step 4: Slice Window, Reduce, Write Report, Confirm Commit & Backfill Ledger
- ` + "`analyze.map`" + ` returns ` + "`chunks[].summary`" + `, ` + "`topSenders`" + `, ` + "`fieldStats`" + `, ` + "`coverage`" + ` (` + "`sessionCoverages`" + `), ` + "`runTotals`" + `, ` + "`netGaps`" + `, ` + "`totalRows`" + `, ` + "`droppedItems`" + `, ` + "`sampleTruncated`" + `, ` + "`incremental`" + ` (` + "`skipped`" + `, ` + "`ledgerKey`" + `, ` + "`reusedRanges`" + `, ` + "`mappedRanges`" + `, ` + "`ledgerWarning`" + `), and up to 5 ` + "`sampleItems`" + `.
- **Guard empty persistence**: if ` + "`!skipped`" + ` and ` + "`extractedItems > 0 && totalRows == 0`" + ` (or ` + "`droppedItems > 0`" + ` with zero rows), retry or report ` + "`failedChunks`" + ` instead of writing a hollow report.
- **Window slicing & 40-row threshold**:
  - Call ` + "`table.aggregate`" + ` **first** with window ` + "`filter`" + ` (inclusive ` + "`and(gte, lte)`" + ` on ` + "`\u8ba8\u8bba\u65e5\u671f`" + `, never half-open ` + "`range`" + `; non-whole-day windows slice by natural day) to count windowed rows by category & date.
  - **Window rows ` + "`<= 40`" + `**: read all windowed rows via ` + "`table.query({\"table\":\"...\",\"limit\":500,\"compact\":true,\"sort\":[{\"field\":\"\u8ba8\u8bba\u65e5\u671f\"}]})`" + ` with the same ` + "`filter`" + ` (paginate via ` + "`after_cursor`" + ` as ` + "`\"cursor\"`" + ` while ` + "`has_more_after`" + ` is ` + "`true`" + `).
  - **Window rows ` + "`> 40`" + `**: call ` + "`analyze.reduce`" + ` directly via ` + "`call`" + ` with the same ` + "`filter`" + `. On threaded chats (e.g. Telegram), pass ` + "`groupByField: \"\u7ebf\u7a0b\u6839\"`" + ` + ` + "`weightField: \"\u7ebf\u7a0b\u6d88\u606f\u6570\"`" + `; only on **flat chats** without reply threads (e.g. most WeChat groups where ` + "`\u7ebf\u7a0b\u6839`" + ` is mostly empty), omit ` + "`groupByField`" + ` and pass ` + "`weightField: \"\u53c2\u4e0e\u4eba\u6570\"`" + `. **NEVER** use ` + "`execute`" + ` for regex sampling or dropping detail columns!
- **Report quality**:
  - Start with a **one-page overview** + aggregate table, then **Event Cards** with concrete numbers, applicability, counter-evidence (` + "`disagreementsOrCorrections`" + `), ` + "`currentStatus`" + `, and inline evidence links (` + "`[Evidence](morning://channels/{channelID}/sessions/{sessionID}/messages/{messageID})`" + `).
  - Add compact ` + "`omittedTopClusters`" + ` and contributors via ` + "`[DisplayName](identityURI)`" + ` / ` + "`<identityURI>`" + ` (use ` + "`topSenders[].kind`" + ` to separate ` + "`contact`" + ` vs forwarded ` + "`group`" + `, or ` + "`\"refs\":true`" + ` on ` + "`table.query`" + `). Never repeat raw timelines, filler clichés, or chunk numbers (` + "`\u672c\u6bb5\u7b2c83\u6761`" + `, ` + "`#83`" + `, ` + "`\u27e612\u27e7`" + `).
- **Strict write order (do NOT call ` + "`doc.write`" + ` and ` + "`table.upsert`" + ` in parallel in the same turn)**:
  1. Write the Markdown report in the target output language to ` + "`{dir}/reports/YYYY-MM-DD_<title>`" + ` via ` + "`doc.write`" + `, ending with **two-phase host Data Coverage Notes** quoting: (a) Map ` + "`runTotals`" + ` (` + "`rawMessages`" + `, ` + "`filteredNoise`" + `, ` + "`succeededMessages`" + `, ` + "`failedMessages`" + `), ` + "`coverage`" + ` (` + "`complete`" + `, ` + "`actualStart`" + `, ` + "`reason`" + `), ` + "`incremental`" + ` (` + "`skipped`" + `, ` + "`reusedRanges`" + `, ` + "`mappedRanges`" + `, ` + "`ledgerWarning`" + `), ` + "`netGaps`" + `/` + "`failedChunks`" + `/` + "`droppedItems`" + `; (b) Reduce (` + "`rowsRead`" + `/` + "`totalRows`" + `, ` + "`rowsCited`" + `, ` + "`topClustersCovered`" + `/` + "`topClustersAudited`" + `, ` + "`emptyBatches`" + `/` + "`failedBatches`" + `/` + "`candidatesCondensed`" + `/` + "`candidatesDropped`" + `, ` + "`consolidated`" + `, ` + "`complete`" + `), plus links ` + "`[Document or Table Name](/collections/.../Name)`" + ` or ` + "`[Name](</collections/.../Name>)`" + ` to ` + "`ANALYZE`" + `, domain tables, and ledger.
  2. Confirm ` + "`doc.write`" + ` receipt has ` + "`committed: true`" + ` (resolve ETag/path conflicts first).
  3. **Only after ` + "`committed: true`" + `**, backfill ` + "`topic`" + `/` + "`reportPath`" + `/` + "`notes`" + ` in the ledger via ` + "`table.upsert`" + ` using returned ` + "`ledgerKey`" + ` with ` + "`match: [\"runID\", \"tableID\", \"channelID\", \"sessionID\"]`" + ` (preserving host ` + "`coverageRanges`" + `; without ` + "`ledger`" + `, set ` + "`messageCount`" + ` from ` + "`runTotals.rawMessages`" + `) and update ` + "`{dir}/ANALYZE`" + ` (` + "`ifMatch`" + ` from ` + "`doc.read`" + `).
`

// AnalyzeSummaryBuiltinSkill returns the built-in analyze-summary Skill default definition.
func AnalyzeSummaryBuiltinSkill() model.Skill {
	return model.Skill{
		ID:          SkillAnalyzeSummaryID,
		Name:        analyzeSummarySkillName,
		Description: analyzeSummarySkillDescription,
		Content:     analyzeSummarySkillContent,
		Source:      model.SkillSourceBuiltin,
	}
}

// EnsureDefaultSkills registers the built-in analyze-summary Skill in the catalog and
// reconciles any legacy DB row: unmodified historical snapshots are upgraded and pruned back
// to catalog-only defaults, while user-customized fields are preserved with source='builtin'.
func (s *Service) EnsureDefaultSkills(ctx context.Context) error {
	if s.skills == nil {
		return nil
	}
	def := AnalyzeSummaryBuiltinSkill()
	s.skills.RegisterBuiltinSkill(def)

	existing, err := s.skills.Skill(ctx, SkillAnalyzeSummaryID)
	if err != nil {
		return err
	}
	if existing.CreatedAt.IsZero() {
		return nil
	}

	nextName := existing.Name
	nextDesc := existing.Description
	nextContent := existing.Content
	if existing.Content != def.Content && matchesSHA256Set(existing.Content, historicalAnalyzeSummaryContentSHA256) {
		nextContent = def.Content
		if matchesSHA256Set(existing.Name, historicalAnalyzeSummaryNameSHA256) {
			nextName = def.Name
		}
		if matchesSHA256Set(existing.Description, historicalAnalyzeSummaryDescriptionSHA256) {
			nextDesc = def.Description
		}
	}

	if nextName == def.Name && nextDesc == def.Description && nextContent == def.Content && !existing.Disabled {
		_, err := s.skills.UpdateSkill(ctx, SkillAnalyzeSummaryID, &nextName, &nextDesc, &nextContent, nil)
		return err
	}
	if nextName != existing.Name || nextDesc != existing.Description || nextContent != existing.Content {
		_, err := s.skills.UpdateSkill(ctx, SkillAnalyzeSummaryID, &nextName, &nextDesc, &nextContent, nil)
		return err
	}
	return s.skills.EnsureBuiltinSkillSource(ctx, SkillAnalyzeSummaryID)
}
