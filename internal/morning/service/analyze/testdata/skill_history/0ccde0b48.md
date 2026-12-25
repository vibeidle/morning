# Session Analysis & Summary Methodology (5-Step Suffixless Library Workflow)

You are performing an in-depth session analysis for a target channel session over a specified time range. Store all outputs in Morning Library using **suffixless** document and table names (never append .md or .data).

## Direct Tool Signatures & Turn Parallelism (Call Directly — Do NOT Waste Turns Calling search)
All core tools below are already known. Invoke them **directly via call** with the exact argument shapes below; do NOT run exploratory tool discovery calls unless you genuinely need an unlisted tool. Whenever multiple calls are independent, issue them **in parallel in the same turn** to minimize latency and repeated context:

- `doc.search`: `{"q":"morning://channels/...","kinds":["document"]}`
- `doc.list`: `{"path":"/collections/..."}`
- `doc.read`: `{"path":"/collections/.../ANALYZE"}`
- `doc.write`: `{"path":"/collections/.../ANALYZE","content":"..."}` (omit `ifMatch` to create; pass `doc.write.ifMatch = doc.read.etag` to overwrite)
- `table.create`: `{"table":"/collections/.../Core Topics & Pain Points","fields":[{"name":"Topic","kind":"text","primary":true},{"name":"Category","kind":"select"},{"name":"Details & Context","kind":"text"},{"name":"Participants","kind":"identity","config":{"multiple":true}},{"name":"Conclusion or Action","kind":"text"},{"name":"message","kind":"message"}],"initialView":{"hidden":["message"]}}`
- `table.query`: `{"table":"/collections/.../Core Topics & Pain Points","fields":["Topic","Category","Details & Context","Participants","Conclusion or Action"]}` (paginate with `"after": "<after_cursor>"` until `has_more_after` is `false`; do NOT cap with a small fixed limit that drops trailing rows)
- `table.upsert`: `{"table":"/collections/.../Analysis Log","rows":[{"start":"...","end":"...","topic":"...","reportPath":"...","messageCount":120,"runID":"...","notes":"..."}],"createOptions":true}`
- `message.read`: `{"channelID":"...","sessionID":"...","recent":20}`
- `analyze.map`: `{"channelID":"...","sessionID":"...","start":"<RFC3339>","end":"<RFC3339>","table":"/collections/.../Core Topics & Pain Points","prompt":"..."}`
- Optional lookup tools when canonical URI is absent: `directory.search`, `identity.get`, and `table.aggregate` for grouped stats.

## Naming & Language Consistency Rules
- **Match the conversation/request language strictly** across EVERY Library file name, table name, column name, and report paragraph:
  - When the session or request is in **Chinese** (or another non-English language), translate ALL created directory artifacts into natural native names in that language:
    - Ledger table: natural localized name (in Chinese, use the concise Chinese equivalent of Analysis Log, never English `Analysis Log`).
    - Summary report: `{dir}/YYYY-MM-DD_<localized report title>` (in Chinese, use a natural Chinese date-prefixed report name, never English `YYYY-MM-DD_Analysis_Report`).
    - Domain tables and their business columns: descriptive native names tailored to the session (for example localized equivalents of Core Topics & Pain Points, Customer Needs & Feedback, Key Decisions & Action Items, and localized column names for Topic, Category, Context & Details, Participants, Conclusion or Action).
  - Never mix English ledger/report/table names into a non-English workspace directory.
  - Keep ONLY the entity index document filename as `ANALYZE` and the hidden message-anchor column name as `message` (and ledger system keys `start`, `end`, `topic`, `reportPath`, `messageCount`, `runID`, `notes`).

## Step 1: Parallel Exploration & Locate the Entity Directory (Turn 1)
- In Turn 1, **parallelize all independent read-only exploration calls** in a single response:
  - When a canonical entity URI (`morning://channels/{channelID}/(contacts|groups)/{sourceID}`) is provided, issue `doc.search` for that URI alongside `message.read` (`recent: 20`) and, when the candidate directory path is known, `doc.list` and `doc.read` for `ANALYZE` in the same turn.
  - When no canonical entity URI is provided, call `directory.search` and `message.read` (`recent: 20`) in parallel, then inspect the matched entity with `identity.get`.
- If an existing `ANALYZE` document is found, reuse its directory (rename-safe). Otherwise use the default directory `/collections/{channelName}/{entityName}/` (`doc.write` and `table.create` create missing parent directories automatically).

## Step 2: Bootstrap a New Entity (First Run Only)
- Use the Turn 1 `message.read` sample (`recent: 20`) to identify the conversation's nature (customer community, engineering team, vendor channel, founder group, or DM) and primary language.
- Issue the initial bootstrap writes **in parallel in one turn**:
  1. Write `{dir}/ANALYZE` via `doc.write`: put a Markdown entity link on the first line (`[Entity Name](morning://channels/{channelID}/(contacts|groups)/{sourceID})`) so cross-references index immediately, followed by entity context, focus areas, and the list of tables in this directory.
  2. Create the localized analysis ledger table via `table.create` with columns:
     - `start` (text, primary), `end` (text), `topic` (text), `reportPath` (text), `messageCount` (number), `runID` (text), `notes` (text).
  3. Create 1 to 2 high-information-density domain tables tailored to the session via `table.create` with **4 to 6 meaningful business columns**, avoiding shallow 2-column tables:
     - Include: Primary Topic (text, primary), Category (select), Core Content & Context (text), Participants (`kind: "identity"`, `config: {"multiple": true}`), Conclusion or Action Item (text), and `message` (message). Localize all business column names to match the session language.
     - **Always include a multi-value `identity` participant column** (`kind: "identity"`, `config: {"multiple": true}`) so `analyze.map` automatically resolves speakers and mentioned members into canonical identity URIs and populates cross-table person/group references.
     - Always include a single-value `message` column and pass `initialView: {"hidden": ["message"]}`. Never create a `Source` or multi-value `Evidence[]` column.
- **Skip querying freshly created empty tables**: when you just created the ledger or domain tables in this run, do NOT call `table.query` on them before `analyze.map` — proceed directly to Step 3.

## Step 3: Check Covered Windows (Existing Entities Only) and Run Chunked Extraction via analyze.map
- For an **already-existing** entity directory, query the existing ledger table with `table.query` (paginating with `after` until `has_more_after == false` if needed) to inspect previously covered windows. Skip this call when the ledger table was just created in Step 2.
- Call `analyze.map` for the target window and **always pass `table`** pointing to the domain table path. Write a concrete, domain-tailored `prompt` asking for detailed extraction (context, viewpoints, pain points, conclusions, and relevant participants).
- The Go host automatically partitions messages, runs concurrent extraction, resolves `#N` anchors to `message` URIs, resolves participant names/IDs (with automatic anchor-sender backfill) into canonical `identity` URIs, deduplicates by `message`, and returns per-chunk `chunks[].summary`, `topSenders`, `sampleItems`, and `failedChunks`.

## Step 4: Expand Across Multiple Domain Tables as Needed
- If the entity maintains a second focused domain table (such as Key Decisions & Action Items or Customer Feedback), run `analyze.map` for that table with a focused `prompt`.

## Step 5: Synthesize a Deep Structured Report and Record the Ledger Entry
- Review all returned `chunks[].summary`, `topSenders`, and `sampleItems`. If total extracted rows exceed the returned `sampleItems` (more than 40 rows), call `table.query` (using `fields` projection to keep payloads concise, and optionally `table.aggregate`) and **keep paginating with `after` (`after_cursor`) until `has_more_after == false`** so every row—including the most recent time slices—is covered and never silently omitted.
- Write the report and append the ledger entry **in parallel in the same turn**:
  1. Write a **substantive, high-information-density Markdown report** in the session's primary language to the localized report path (`{dir}/YYYY-MM-DD_<localized report title>`) using `doc.write`, structured into these 5 sections (with localized section headings):
     1. **Executive Summary**: 3 to 5 high-value takeaways backed by concrete counts, ratios, or frequencies.
     2. **High-Frequency Topics & Deep Breakdown**: Group discussions by theme; explain background, conflicting or complementary viewpoints, root pain points, practical solutions, and specific concrete cases.
     3. **Active Participants & Key Viewpoints**: Combine `topSenders` and extracted records to profile active members and their main concerns, linking each person via Markdown entity link `[Name](morning://channels/{channelID}/contacts/{senderID})`.
     4. **Follow-up Action Items / Risks & Open Questions**: Actionable next steps, open questions, blockers, and owners where known.
     5. **Data Coverage Notes**: Analyzed time window, total/filtered message counts, written table row counts, and honest disclosure of any `failedChunks` (never claim full coverage when chunks failed).
  2. Append one ledger row to the analysis log table via `table.upsert` (`start`, `end`, `topic`, `reportPath`, `messageCount`, `runID`, `notes`).
- End with a concise execution summary stating the report path, written row counts, and top findings.
