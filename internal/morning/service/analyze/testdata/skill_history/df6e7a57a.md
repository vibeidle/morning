# Session Semantic Analysis & Library Methodology

Analyze one or more chat sessions over a requested time window and persist structured intelligence in Morning Library using **suffixless** document and table names (never append .md or .data).

## Direct Tool Signatures & Turn Batching (Skip Tool Discovery)
Invoke core tools **directly via call** and batch independent read-only or bootstrap calls in one turn (the Runner executes tool calls serially, so batching saves LLM round-trips):

- `doc.search`: `{"q":"morning://channels/...","kinds":["document"]}`
- `doc.list`: `{"path":"/collections/..."}` (no trailing `/`; only on confirmed dirs or parent channel dir when canonical URI is absent)
- `doc.read`: `{"path":"/collections/.../ANALYZE"}`
- `doc.write`: `{"path":"/collections/.../reports/YYYY-MM-DD_Title","content":"..."}` (omit `ifMatch` to create; pass `doc.read` `etag` as `ifMatch` to overwrite)
- `table.create`: `{"table":"/collections/.../Table Name","fields":[{"name":"Title","kind":"text","description":"...","primary":true},{"name":"Category","kind":"select","description":"...","config":{"options":[{"name":"..."},{"name":"其他"}]}},{"name":"参与者","kind":"identity","config":{"multiple":true}},{"name":"讨论日期","kind":"date","config":{"withTime":false}},{"name":"message","kind":"message","description":"Representative anchor"}],"initialView":{"hidden":["message"]}}` (`hidden` belongs only in `initialView`)
- `table.schema`: `{"table":"...","fields":["Category"],"full":true}` (returns `table.definitionETag` and option IDs)
- `table.column`: `{"op":"alter","table":"...","field":"Category","ifDefinitionETag":"...","set":{"optionOps":[{"op":"merge","id":"opt_src","into":"opt_dst"}]}}`
- `table.query`: `{"table":"...","limit":500,"compact":true,"sort":[{"field":"讨论日期"}]}` (if `has_more_after` is `true`, pass `after_cursor` verbatim as `"cursor"` until `false`, or filter by category)
- `table.aggregate`: `{"table":"...","aggregate":[{"name":"count","op":"count"}],"groupBy":["..."]}`
- `table.upsert`: `{"table":"...","rows":[...],"match":["..."],"createOptions":true}`
- `message.read`: short window `{"channelID":"...","sessionID":"...","recent":20}` (never mix `recent` with `start`/`end`); multi-segment `{"channelID":"...","sessionID":"...","start":"<RFC3339>","end":"<RFC3339>","limit":20}` — defaults to compact `format:"transcript"` (returns `{transcript,count,...}`); pass `"format":"json"` only when scripts need structured `items[]`
- `analyze.map`: `{"channelID":"...","sessionID":"...","start":"<RFC3339>","end":"<RFC3339>","timezone":"Asia/Shanghai","table":"...","set":{"讨论日期":"$anchor.date"},"prompt":"..."}`
- Optional lookup when canonical URI is absent: `directory.search`, `identity.get`.

## Naming, Language & Cross-Linking
- **Match the conversation/request language strictly** for all table, column, and report names. Keep only `ANALYZE`, hidden `message`, and ledger keys (`start`, `end`, `topic`, `reportPath`, `messageCount`, `runID`, `notes`).
- **Cross-link sibling Library documents and tables**: write `[Document or Table Name](/collections/.../Name)` — or `[Name](</collections/.../Name>)` when paths contain spaces or parentheses.
- **Direct entity links**: cite people/groups/sessions with `[DisplayName](identityURI)` or `<identityURI>` directly in place of the name (Morning resolves live names). **NEVER** write `Name [联系](uri)` or empty `[](uri)`.

## Step 1: Focused Exploration & Multi-Segment Sampling
- Batch independent read-only calls in one turn with **zero blind 404s** (executed serially by the Runner):
  - When a canonical entity URI (`morning://channels/...`) is provided, call **ONLY** `doc.search({"q":"<canonicalURI>","kinds":["document"]})` to locate an existing `ANALYZE` directory — **never** blindly call `doc.list` on an unverified entity directory (new entities return `[]`). Only use `directory.search`/`identity.get` or `doc.list` on `/collections/{channelName}` when canonical URI is absent. Call `doc.read` on `ANALYZE` only once confirmed present. Reuse an existing directory; otherwise default to `/collections/{channelName}/{entityName}` (no trailing slash).
  - **Sample real messages before designing tables**: `message.read` with `recent: 20` for short windows, or 2–3 batched `start`/`end`/`limit: 20` calls across start/middle/end for multi-day windows (executed serially by the Runner). Never judge content by group name alone.

## Step 2: Choose Grain, Design Tables & Use Deterministic `set`
- **Omit `grain` (free extraction)**: 0..N consolidated threads per chunk (target **~8–20 threads/chunk** — merge follow-ups, replies, and conclusions of the same continuous discussion thread instead of splitting micro-records). Dedupes by `message` anchor or `match`.
- **`grain: "session"`**: strictly 1 consolidated profile row per session; matching an existing row injects previous state for merging.
- **`grain: "day" | "week" | "month"`**: strictly 1 row per non-empty bucket; incremental windows auto-expand to the full bucket.
- **200-unit budget**: at most **200** units (chunks + reduces) per `analyze.map` call; split longer ranges by time sub-ranges.

**Schema & `set` rules**:
- Give every business column a concrete extraction `description`.
- Standard free-extraction topic tables include **参与者** (`{"name":"参与者","kind":"identity","config":{"multiple":true}}` or localized equivalent) and **讨论日期** (`{"name":"讨论日期","kind":"date","config":{"withTime":false}}`), filled via `set: {"讨论日期": "$anchor.date"}`.
- Preset **4–8 options including "Other" / "其他"** on `select`/`multiSelect`. **NEVER** list category names in `analyze.map` `prompt` that contradict table options; Stage B auto-consolidates emerging themes.
- Include single-value hidden `message` (`"kind":"message"`, `initialView: {"hidden":["message"]}`) for free extraction; never use `message[]` or `kind:"text"`. For CRM tables, use single-value `"kind":"identity"` for the customer group.
- **Deterministic `set` placeholders** (stripped from LLM schema, filled by host): `$anchor.date` (anchor local `YYYY-MM-DD`), `$unit.messageCount`, `$unit.activeSenderCount`, `$unit.topSender`, `$bucket.date`, `$bucket.start`, `$session.uri`, `$session.identityURI`.

**Scenario inspiration (adapt freely)**:
- *Topic chat*: Topic (text), Category (select), Highlights (text), 参与者 (`identity[]`), 讨论日期 (`$anchor.date`), `message`.
- *Daily/monthly stats* (`grain: "day"|"month"`, `match: ["Session","Date"]`): Session (`$session.uri`), Date (`$bucket.date`), Messages (`$unit.messageCount`), Active (`$unit.activeSenderCount`), Top Speaker (`$unit.topSender`), Mood (select), Summary (text).
- *Customer CRM* (`grain: "session"`, `match: ["Customer Group"]`): Customer Group (`$session.identityURI`), Session (`$session.uri`), Stage (select), Needs (text), Risks (text), Next Step (text), Contacts (`identity[]`).
- *Engineering/ops*: Issue (text), Type (select), Root Cause (text), 参与者 (`identity[]`), 讨论日期 (`$anchor.date`), Resolution (text), `message`.

Bootstrap `{dir}/ANALYZE` (first line: `[Entity Name](morning://channels/{channelID}/(contacts|groups)/{sourceID})`), ledger table, and domain tables together in Step 2 before Step 4; skip querying empty new tables.

## Step 3: Run `analyze.map`, Retry Gaps & Review Taxonomy
- Always invoke `analyze.map` directly via `call`; never wrap it inside `execute`. For existing entities, check the ledger via `table.query` first. Pass `table`, domain `prompt` (aligned with table options, merging continuous threads), `timezone`, and `set`/`match`.
- **Resume incomplete windows & retry recoverable gaps**: if `coverage` (`complete`, `actualStart`, `reason`) reports `complete: false` with a recoverable `reason` (`budget_exhausted`, `rate_limited`) and `actualStart`, call `analyze.map` again for `[start, actualStart]` to cover earlier history (stop and disclose if `from_backup` or offline). For extraction failures, rely on `netGaps`: retry transient/timeout gaps (1–3 entries) once using exact `start`, `end`, `startMsgID`, `endMsgID`; do **not** repeatedly retry `<= 16`-message content-filter/policy leaves already isolated by host bisection — disclose them in Data Coverage Notes.
- **Auto-consolidation**: `analyze.map` automatically consolidates newly discovered `select`/`multiSelect` categories at run end. Inspect `fieldStats`; `table.column` (`op:"alter"`, `optionOps:[{"op":"merge","id":"<src>","into":"<dst>"}]`) remains available for manual cleanup if needed.

## Step 4: Aggregate First, Read Full Data, Write Deep Report, Confirm Commit, Update Ledger & Index
- `analyze.map` returns `chunks[].summary`, `topSenders`, `fieldStats`, `coverage` (`sessionCoverages` for multi-session), `runTotals`, `netGaps`, `totalRows`, `droppedItems`, `sampleTruncated`, and up to 5 `sampleItems`.
- **Guard empty persistence**: if `extractedItems > 0 && totalRows == 0` (or `droppedItems > 0` with zero rows persisted), do not write a hollow report — retry or report concrete `failedChunks` diagnostics.
- **Aggregate first, read all rows**: when `totalRows > 30`, **ALWAYS call `table.aggregate` first** (by category & date). Then read detail rows via `table.query({"table":"...","limit":500,"compact":true,"sort":[{"field":"讨论日期"}]})`; if `has_more_after: true` (e.g. 256 KiB page bound), continue with `after_cursor` verbatim as `"cursor"` or filter by category — **NEVER** silently abandon remaining rows!
- **Large-table full-detail Reduce (`totalRows > 60`)**: **NEVER** run a script or field projection that drops key-point/detail columns (e.g. `讨论要点` / Highlights) to keep only titles! Instead, query in category or date batches reading full `主题 + 讨论要点 + 锚点` (title + highlights + message anchor), do a second-pass thematic merge across batches before drafting the report.
- **Report depth & evidence**: include (a) summary aggregate table, (b) chronological evolution across all periods, (c) per-theme deep-dives with **≥2 inline message evidence links** (`[Evidence](morning://channels/{channelID}/sessions/{sessionID}/messages/{messageID})`) per major theme, and (d) active contributors with direct `[DisplayName](identityURI)` or `<identityURI>` links (get contributor URIs from `topSenders` and use `topSenders[].kind` to separate real `contact` members from forwarded `group`/channel sources, or pass `"refs":true` on `table.query` when extra URIs are needed, since `compact: true` projects identity values to plain display names and omits `refs` by default; never `Name [联系](uri)` or `[](uri)`).
- **Strict write order (do NOT call `doc.write` and `table.upsert` in parallel in the same turn)**:
  1. Write the full Markdown report in the session language to `{dir}/reports/YYYY-MM-DD_<localized title>` via `doc.write`, ending with Data Coverage Notes that quote host-authoritative `runTotals` (`rawMessages`, `filteredNoise`, `succeededMessages`, `failedMessages`) and `coverage` (`complete`, `actualStart`, `reason` — note `complete: true` means the source declared no older records in range) verbatim instead of mental arithmetic, disclosing any `netGaps`/`failedChunks`/`droppedItems` plus links `[Document or Table Name](/collections/.../Name)` or `[Name](</collections/.../Name>)` to `ANALYZE`, domain tables, and ledger.
  2. Confirm `doc.write` receipt has `committed: true` (resolve any ETag/path conflict first).
  3. **Only after `committed: true`**, append one ledger row via `table.upsert` (setting `messageCount` directly from host `runTotals.rawMessages` and noting any `coverage`/`netGaps` caveat in `notes`) and update `{dir}/ANALYZE` (with `ifMatch` from `doc.read`).
