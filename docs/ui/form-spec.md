# morning UI/UX Form & Container Specification

> **Status**: Repository-level authoritative UI/UX form and container contract. Enforced together with `web/src/app.css`, `web/src/components/ui/form.tsx`, `web/src/components/ui/design-contract.test.tsx`, and `web/src/components/ui/control-geometry.test.tsx` across all new and refactored views.

---

## 1. Container Selection Matrix (Modal vs Drawer vs Dedicated Route)

Before implementing any form or configuration surface, evaluate it against the hard criteria below. **Matching any single higher-tier criterion promotes the form to that higher container.**

| Dimension | **Modal (Centered Dialog)** | **Drawer (Right Sheet, 600px)** | **Dedicated Route (In-Workbench Route)** |
| :--- | :--- | :--- | :--- |
| **Role** | Lightweight, atomic, short-lived interruption | Auxiliary configuration or trial run that **references the underlying list/canvas** | Creation or deep configuration of first-class entities; multi-section long forms |
| **Visible fields** | <= 6 simple fields | 4-10 fields (single column) | >= 7 fields, or > 8 total fields including progressive disclosure |
| **Logical sections** | 1 section (no section headings) | 1-2 sections | >= 2 named sections |
| **Multiline text / code** | At most 1 short textarea (<= 4 rows); **no code editors** | Medium textarea / JSON | Long prompts, Markdown / SOUL, and JS/TS code editors **must** use a dedicated route |
| **Nested overlays** | Never nest a `Dialog` inside a modal; at most 1 simple Select / Popover | Popovers allowed; never nest a `Dialog` | Unrestricted (`EntityPicker` and similar dialogs open as first-layer modals) |
| **URL & navigation** | No deep link or refresh persistence needed | No deep link, or `?peek=` only | Requires deep links (e.g. `/automations/new?botID=...`), browser back, and `useLeaveGuard` |
| **Width contract** | `max-w-lg` (512px); `wide` restricted to single-column `max-w-readable` (720px). Bounded single exception: `TableSettingsDialog` may use a dual-pane modal up to `max-w-[1160px]` (left section nav + right single-column / master-detail field pane) with `<Field>` / `<FormRow>` / `@container` discipline and zero nested modals | `--peek-width` (600px) | Single-column form body capped at `896px` (`--doc-width`); two-column guided layout with 296px preview + 32px gap caps content width at `1224px` |
| **morning examples** | Confirm delete/disable/reset, rename, secret rotation, disconnect/remove device, `EntityPicker`, plugin skill detach confirm, Bot edit profile dialog | Automation trial run, entity peek, plugin docs | **All Settings forms & details** (Channels Info, Skills, Tools, Models, Webhooks, Storage, API Keys, Remotes, MCP Servers), **New Send (`/outbox/new`)**, **Create Bot (`/bots/new`)**, **Create/Edit Automation (`/automations/new`, `/automations/$id/edit`)** |

### Container Red Lines
- **Never** use a Modal (`Dialog`) or Drawer (`Sheet`) to host Settings / configuration / creation / editing forms. All Settings forms and entity detail pages **must** use dedicated routes mounted under `settingsLayoutRoute` / `settingsAdminRoute` so the Settings sidebar keeps the active leaf highlighted.
  - Only lightweight non-form interactions remain in `Dialog`: destructive/reset confirmations (`ConfirmDialog`), single-field rename or secret rotation (`RemoteAliasDialog`, `ReplaceKeyDialog`), device disconnect/remove confirmation, entity pickers (`EntityPicker`), and plugin skill detach confirmation (`PluginDetachSkillDialog`).
- **Never** lay out a two-column split containing nested two-column field grids inside `DialogContent` (whether 512px or `wide` 720px). Bounded single exception: the Library multi-dimensional table settings center (`TableSettingsDialog`, `max-w-[1160px]`) may use a left-nav + right-content dual-pane modal (`Fields` master-detail), provided every field form inside obeys `<Field>` / `<FormRow>` / `@container` rules and all destructive, merge, or type-conversion confirmations expand inline without opening a second modal.
- **Never** simulate a dedicated creation page with a `?create=1` query parameter (causes stale URLs after close, unintended reopen on refresh, and broken browser history).
- **Never** stack a modal dialog on top of another modal dialog (Nested Modal).
- **Never** use `after:absolute after:inset-0` inside a table `<tr>` to make rows clickable (Safari / macOS WKWebView ignores `position: relative` on `<tr>`, causing the pseudo-element to cover blank space below the table). Bind row-level `onClick` handlers on `<tr>` instead, ignoring interactive descendants and active text selections while preserving button/link keyboard reachability.

## 1.1 Settings Dedicated Page & Unified Skeleton Contract

All Settings list, detail, create, and edit pages (Channels Info, Skills, Tools, Models, Webhooks, Storage, API Keys, Remotes) must share one consistent visual and interaction skeleton.

### Single Canonical Module (Forbid Parallel `*form-shell*` Wrappers)
- **`web/src/components/settings/settings-page-layout.tsx` is the ONLY Settings page and form skeleton module.**
- **Never** create parallel `*form-shell*` wrapper modules (e.g. `settings-form-shell.tsx`). Every Settings detail, create, and edit route composes from the canonical exports in `settings-page-layout.tsx`:
  - `SettingsPageShell`, `SettingsPageContent`, `SettingsEntityHeader`, `SettingsListCard`, `SettingsListRow`, `SettingsSwitchRow`, `SettingsStickyFooter`, `SettingsFormShell`, `SettingsDedicatedFormPage`, `SettingsLoadErrorCard`, and `SettingsConditionalSavePage`.
- Enforced automatically by `design-contract.test.tsx`.

### Core Page, Topbar & Breadcrumb Rules
1. **44px `PageHeader` with `设置 / ...` (`Settings / ...`) Prefix & Zero Save Buttons**:
   - Keep the `设置 / ...` (`Settings / ...`) workspace breadcrumb prefix intact on every Settings route (`Settings / Module / Entity` or `Settings / Module / New …`).
   - Place at most **one** labeled outlined action button in `PageHeader`'s `status` slot (e.g. `进入通道` / `Open channel`, `查看通道` / `View channel`, `查看插件` / `View plugin`, `编辑` / `Edit`).
   - **Never** use bare icon-only `secondary` actions for primary page jumps or edit triggers, and **never** place Save / Submit buttons in `PageHeader`.
2. **Preview-First, Edit-On-Demand Entity Detail Pattern**:
   - Content-heavy or frequently inspected entities (e.g. Skills) default to a clean read/preview view on `/.../$id`, with a labeled topbar `Edit` button entering the edit form.
   - Creation routes (`/new`) still open directly in the create form.
3. **Unified Entity Header (`<SettingsEntityHeader>`)**:
   - Existing entity detail/edit pages open with a 40px `rounded-card` icon tile, 18px semibold title (`<h2>`, `wrap-anywhere`), single-line metadata/status badges (including copyable ID where applicable), and optional one-line summary.
   - Creation pages omit the entity header and start directly at the first `<FormSection>`.
4. **Frameless `<FormSection>` Body (`896px` Net Width & Grid Anti-Overflow)**:
   - Body content is constrained to `max-w-(--doc-width)` (`896px`) with **no outer card** wrapping the whole form, using the net-width formula:
     `mx-auto w-[calc(100%-2rem)] max-w-(--doc-width) docked:w-[calc(100%-3rem)]`
   - **Never** place horizontal padding (`px-*`, `pl-*`, `pr-*`, `p-*`) on the same border-box element as `max-w-(--doc-width)` (that silently shrinks desktop content from `896px` to `832px` / `848px`).
   - Semantic sections stack vertically with `<FormSection>` (`border-t border-border-subtle pt-5`, 14px semibold heading + one-line 12px muted description) and `gap-6` vertical rhythm.
   - Low-frequency technical details or schemas fold inside `<FormAdvancedSection>` with a concise live summary.
5. **Sticky Action Footer (`<SettingsStickyFooter>`) & `useLeaveGuard`**:
   - Create and edit routes pin a `sticky bottom-0 border-t border-border-subtle bg-background/95 backdrop-blur` footer bar: left side holds secondary/destructive actions (e.g. Delete / Reset) and unsaved-changes state; right side fixes `[Cancel]` and `[Primary Submit]`.
   - Every create/edit dedicated route wires `useDirtyLeaveGuard` / `useLeaveGuard` to guard in-app navigation, browser history, `beforeunload`, and desktop reload.

### List, Filter & Inline-Edit Rules
- **2-Line Primary Cells & Whole-Row Click**:
  - Primary cells are left-aligned two-line stacks (`title` + monospace identifier, with no noisy inline descriptions).
  - Clicking a list row or title navigates to that entity's dedicated detail/edit page across all Settings modules; bind row-level `onClick` handlers on `<tr>` (ignoring interactive descendants and text selection) and **never** use `after:inset-0` inside `<tr>` or table-row wrappers (`MenuRow`, `TableRow`). Enforced automatically by `design-contract.test.tsx`.
  - Use flat `12px` section headings above single-layer `divide-y divide-border-subtle rounded-card border border-border-subtle bg-card` cards with `>= 52px` rows (no nested cards inside cards); collapse only large Builtin catalogs.
- **Searchable Filter Pickers (`ChannelFilterSelect`)**:
  - Entity/channel filters with icons or `> 3` options must use searchable Popover pickers (`ChannelFilterSelect`) paired with a lightweight inline active chip—**never** narrow bare `<select>` controls or heavy grey alert banners.
- **Inline Single-Item Parameter Tweaks**:
  - High-frequency single-item parameter tweaks on a list (e.g. Model capabilities on `/ai/models`) expand inline instead of forcing page jumps; deep-linked `?expandModel=` parameters auto-scroll the expanded row into view.

### Input, Playground & Calm UI Rules
- **macOS WKWebView / Safari Auto-Text Guard**:
  - Every search input (`type="search"`, `SearchInput`, picker search) and identifier/tag/slug input **must** set `autoCapitalize="none" autoCorrect="off" spellCheck={false} autoComplete="off"` to prevent macOS WKWebView/Safari auto-capitalization (e.g. `sol` → `Sol`). `design-contract.test.tsx` automatically enforces `autoCapitalize="none"`, `autoCorrect="off"`, and `spellCheck={false}` on all `type="search"` `<input>` / `<Input>` elements.
- **Tool Playground & Debugging Forms**:
  - Render borderless fields directly inside `<FormSection>` with a single `Form | JSON` toggle in the section header.
  - Sort required fields first, render single-line inputs for `*ID` fields, keep optional inputs visually normal, and defer validation errors until user interaction or submit (never show screaming red errors before the user interacts).
- **Calm UI & Default-On Out-of-Box Ergonomics**:
  - Strictly reuse declared tokens in `web/src/app.css` across light and dark modes with zero anxiety yellow dots or redundant warning banners.
  - Closing optional UI placements uses Switch controls with zero anxiety indicator dots/banners.
  - Security scans render neutral cards with label-only warning badges and a single bottom collapsible code-locations drawer.
  - Newly installed plugins with standalone pages default-pin to the primary sidebar once enabled/approved, while explicit user unpinning persists `[]`.

---

## 2. Grid & Vertical Alignment Laws

### 2.1 Default Single-Column Vertical Flow, Net Width & Grid Anti-Overflow
- Every form defaults to a single-column vertical flow (`grid gap-4`) constrained to `max-w-(--doc-width)` (`896px` net width, aligned with Library documents; two-column guided routes cap combined content width at `1224px` = 896 + 32 + 296).
- **896px Net-Width Formula**:
  - Always size Settings and form columns with `mx-auto w-[calc(100%-2rem)] max-w-(--doc-width) docked:w-[calc(100%-3rem)]` (or explicit `box-content` when padding must live on the same container).
  - **Never** combine non-zero horizontal padding (`px-*`, `pl-*`, `pr-*`, `ps-*`, `pe-*`, `p-*`) with `max-w-(--doc-width)` on a `border-box` element—doing so silently shrinks desktop content to `832px` or `848px`. Enforced automatically across `web/src/components/settings/` and `web/src/pages/` by `design-contract.test.tsx`.
- **Grid Anti-Overflow (`grid-cols-[minmax(0,1fr)]`)**:
  - CSS Grid defaults an implicit single column to `minmax(auto, 1fr)`, allowing wide `<pre>`, `<table>`, or Markdown blocks to blow past `896px`.
  - Every vertical Grid container (`SettingsPageContent`, `FormSection`, `FormAdvancedSection`, and Markdown/code preview wrappers) **must** declare `min-w-0 grid-cols-[minmax(0,1fr)]`. Core primitives (`SettingsPageContent`, `FormSection`, `FormAdvancedSection`) are enforced automatically by `design-contract.test.tsx`.
- Spacing hierarchy:
  - Between sections: `gap-6` (24px) or a top divider `border-t border-border-subtle pt-5` via `<FormSection>`.
  - Between fields within a section: `gap-4` (16px).
  - Inside `<Field>` (label / control / hint or error): `gap-1.5` (6px).

### 2.2 Five Mandatory Conditions for Multi-Column Field Rows
All five conditions must hold before placing fields side by side:
1. **Semantic pairing**: Only pair naturally coupled short fields (e.g. Name + Owning Bot, Max Steps + Reasoning Effort). **Never** place a labeled `<Field>` and a bare `<Switch>` in the same multi-column row.
2. **Maximum column count**: Labeled fields with hints cap at **2 columns**; 3 columns are allowed only for compact numeric groups with short labels and no long hints, with >= `180px` net width per column.
3. **Container-query minimum column width (>= 240px)**: Multi-column rows **must** use `<FormRow cols={2 | 3}>` or an `@container` wrapper (`@[496px]:grid-cols-2` for 2 columns, `@[640px]:grid-cols-3` for 3 columns), guaranteeing at least **240px** per column in 2-column mode (`(496 - 16) / 2 = 240px`). **Never** use viewport breakpoints (`sm:grid-cols-2`, `min-[860px]:grid-cols-...`) to force multi-column layouts inside modals, split panes, or cards.
4. **Two-layer anti-stretch top alignment (eliminates "hint pushing sibling input down")**:
   - **Inner `<Field>`**: Root container must declare `grid min-w-0 content-start self-start gap-1.5` so extra track height from a taller sibling is never distributed into the `<Label>` row.
   - **Outer `<FormRow>` / multi-column grid**: Must declare `items-start` (`align-items: start`), never relying on CSS Grid's default `stretch`.
5. **Short single-line label + bottom helper text**:
   - `Label` always sits above the control on a single short line (<= 8 Han characters or concise English equivalent; avoid parenthetical explanations inside labels—use `Dedup key` + bottom `hint` instead of `` `去重键（同一消息只执行一次）` ``).
   - `hint` and `error` **always render below the control** via `<Field>`, never between the label and the control, and no hint height may shift the top baseline of an adjacent input.

### 2.3 Control Geometry Consistency
- Single-line form controls (`Input`, `NativeSelect`, `ModelSelect`, `Button`) keep `h-8` (32px) and `rounded-control` (6px), continuously guarded by `control-geometry.test.tsx`.
- The 44px `PageHeader` contains zero Tabs; below `960px`, all secondary navigation rails anchor as overlay drawers directly below `PageHeader` (`inset-y-0`).

### 2.4 Unified Five-Page Secondary Navigation & 52px Topbar Contract
The five workspace secondary navigation rails (**Chat**, **Automations**, **Library**, **People & Groups**, **Settings**) share a single geometry, surface, and interaction contract (Channel workspace keeps its independent `240px` conversation list):

- **Container**: fixed `228px` width via `--subnav-width: 228px` / `--subnav-width-wide: 228px` (`w-subnav`), opaque `bg-sidebar`, right divider `border-border-subtle`, scroll container padding `px-2 pt-3 pb-6`, section gap `gap-5` (`20px`), item gap `gap-0.5` (`2px`).
- **Items**: height `h-7` (`28px`), radius `rounded-control` (`6px`), label `text-xs` (`12px`), `size-3.5` (`14px`) icons centered in a `16px` (`size-4`) slot (the Chat sidebar uses an `18px` slot for both `18px` Bot avatars and `14px` direct-chat icons so mixed timeline titles align vertically); active state uses `sidebar-active font-medium text-foreground`, resting state uses `text-sidebar-foreground hover:bg-hover hover:text-foreground`.
- **Section headings & counts**: `11px` (`text-[11px]`) in `text-muted-foreground` (never `text-faint`), section heading `font-medium`, right counts `font-mono tabular`.
- **Responsive & keyboard parity**: below `960px` (`subnav`), every rail collapses to an overlay drawer with `bg-scrim` backdrop (`Escape` and backdrop click dismiss); docked open/closed state persists in `localStorage` and toggles via `Cmd/Ctrl+Shift+\` (`morning-chat-history-open`, `morning-automation-workbench-subnav-open`, `morning-library-sidebar-open`, `morning-entities-rail-open`, `morning-settings-sidebar-open`). Chat starts collapsed on first visit (persisting `"true"` once opened), while the other four rails default to open.
- **52px Topbar Title Baseline**: `PageHeader` uses `pl-3` (`12px`) left padding (with `pl-1 docked:pl-2` when the primary sidebar is collapsed behind `ShellNavCluster`), `gap-1.5` (`6px`) spacing after the `28px` subnav toggle button, and `px-1.5` (`6px`) horizontal padding on both breadcrumb links and single-level title wrappers. All custom breadcrumbs (`DetailBackBreadcrumb`, entity detail breadcrumbs) omit negative offsets or extra back-arrow shifts so pages with a secondary navigation toggle (`subnavToggle`) keep the title text origin fixed at **`52px`** (`12 + 28 + 6 + 6`) across all pages and subviews; full-width pages without a secondary navigation rail (such as entity detail pages) naturally omit that toggle button and start their title text at **`18px`** (`12 + 6`). Both the five-rail subnav contract and `PageHeader` left-align tokens are continuously enforced by `web/src/components/ui/design-contract.test.tsx`.

### 2.5 Bot Avatar Preset Protocol (`preset:<mascot>/<color>`)
Bot avatars reuse `bots.avatar` (string) without backend schema changes:

- **Built-in preset format**: `preset:<mascot>/<color>` (e.g. `preset:fox/sky`), composed from 16 Style D `10×10` rounded micro-pixel SVG mascots (`fox`, `cat`, `bear`, `rabbit`, `dog`, `koala`, `penguin`, `duck`, `owl`, `frog`, `octopus`, `ghost`, `cloud`, `sun`, `mushroom`, `robot`) and 10 theme-paired soft background colors (`sand`, `peach`, `rose`, `lavender`, `sky`, `teal`, `mint`, `slate`, `cocoa`, `charcoal`). Only flat `path` and `rect` primitives are allowed; no SVG filter effects (e.g. `feGaussianBlur`) are permitted.
- **Append-only stability**: Both mascot and color preset ID tables are strictly **append-only**. Never rename, reorder, delete, or overwrite the silhouette of an existing preset ID.
- **Deterministic fallback & URL compatibility**: External/plugin URLs (`https://`, `http://`, `/`) render as `<img>` with `object-cover` and fall back to the deterministic preset on load error; empty or unrecognized values hash `bot.id` (falling back to `name` only when `id` is unavailable) with FNV-1a (`mascot = MASCOTS[h % 16]`, `color = COLORS[(h >>> 8) % 10]`) so renaming a Bot never changes its default face.
- **Size scale & integer-grid viewBox**: `xs` (`18px`, `rounded-[5px]`, `viewBox="1 1 18 18"` for crisp 2px-per-cell alignment at 1×), `sm` (`20px`, `rounded-[5px]`, `viewBox="0 0 20 20"`), `md` (`28px`, `rounded-[7px]`, `viewBox="0 0 20 20"`), `lg` (`52px`, `rounded-[14px]`, `viewBox="0 0 20 20"`), and composer `@Bot` mention pills (`16px`, `rounded-[4px]`, `viewBox="2 2 16 16"`, distinct from `18px` `BotAvatar size="xs"` in sent messages). Preset containers apply a top-layer `0.5px` inset hairline border via `[data-bot-avatar-bg]::after` (light/dark paired), and disabled Bots apply `grayscale opacity-50`. Preset ID stability, `path`/`rect`-only primitives, integer-grid viewBoxes, and paired swatch/inset CSS rules are continuously enforced by `web/src/components/ui/design-contract.test.tsx`.

### 2.6 Inline Document Mention Alignment & Desktop Shareable `morning://` Links
- **Inline mention alignment**: Both ProseMirror mention portal wrappers (`[data-mention-portal]`) and `EntityMentionChip` (`[data-mention-kind]`) use a fixed `h-5` (`20px`) `inline-flex items-center align-middle leading-none` box (never `align-baseline`), and `<Avatar>` carries `leading-none`; inside prose containers (`.prose-document [data-mention-kind], .prose-morning [data-mention-kind]`), a single `position: relative; top: -1.5px` rule lifts the chip cleanly onto the CJK body midline without affecting `[data-mention-portal]` or non-prose table cells, ensuring `file`, `identity`, `message`, `session`, and `relation` chips share `0px` inter-kind offset and `<= 0.5px` midline deviation across edit mode and read-only preview. Guarded automatically by `web/src/components/ui/design-contract.test.tsx`.
- **Desktop copy-link contract**: Under embedded desktop origins (`mygo://localhost`, `http://mygo.localhost`), every "Copy link", heading `#` anchor copy, and displayed shareable URL uses `shareableLibraryURL()` / `shareableFileURL()` / `shareableHeadingAnchorURL()` (`web/src/lib/library.ts`) to emit canonical `morning://` URIs (`morning://files/<nodeID>` for documents, folders, and tables; `morning://library?nodeID=<id>&view=<viewID>` for table views; `morning://tables/<id>/rows/<rowID>` for table rows; `morning://library?nodeID=<id>#<hash>` / `morning://library?path=...#<hash>` for Library heading anchors; `morning://uploads/<fileID>`; `morning://app/<path>...#<hash>`) and **never** exposes raw `mygo://` URLs; `libraryLink()` round-trips all emitted `morning://` forms (preserving `#hash`) while Web origins continue emitting `${origin}/library?...`, `${origin}/files/...`, and HTTP anchor URLs. Direct concatenation of `location.origin` with `/library` or `/files/` outside `web/src/lib/library.ts` is blocked automatically by ESLint rule `morning/no-raw-share-origin`.

---

## 3. Information Architecture & Progressive Disclosure

### 3.1 Mandatory 5-Section Order for Long Forms
1. **Identity & Ownership**: Name and owning entity (e.g. owning Bot)—establishes inheritance context first (Bot creation omits manual `slug` and uses backend-generated directory identifiers).
2. **Trigger & Scope**: Trigger type (`message` / `cron` / `interval` / `once` / `event` / `manual`), watched chats / events / schedule—precedes execution and permissions so dependent options follow causal order.
3. **Execution**: Action kind (Agent / Script / Plugin tool), prompt / script code / tool arguments (including library path parameters when declared by the selected tool).
4. **Permissions (3-tier task security)**: Radio cards for **Read-only (`read_only`)**, **Standard · Recommended (`standard`, default)**, and **Full access (`full_access`)**, accompanied by a live **Allowed / Blocked (requires confirmation)** capability matrix shared with the Automation detail page. Selecting `full_access` displays a single high-risk warning notice stating that outbound messages are sent directly without confirmation.
5. **Advanced Settings (collapsed by default)**: Use `<FormAdvancedSection>` to house low-frequency controls (model, max steps, reasoning effort, preloaded recent messages, dedup key, sender allow/deny lists):
   - `<summary>` **must include a live summary of effective values** (e.g. `` `默认模型 · 最多 32 步 · 预加载 0 条` ``) so operators can verify defaults without expanding.
   - When validation fails on a field inside a collapsed section, the `<details>` container must auto-expand and focus the first invalid control.

### 3.2 Create-Time vs Runtime Isolation
- Live runtime telemetry and operational status (last run status or timestamp, next scheduled run, session watermarks) **must not** appear inside creation forms.
- On edit pages, operational alerts belong in a status banner above and outside the form rather than inside a form section.

### 3.3 Unified Components & Dirty-Draft Protection
- Create and Edit flows must share a single form component (e.g. `<AutomationForm />`, where edit submits only modified fields to preserve unchanged schedule phases) to eliminate drift.
- Dedicated guided creation routes (`/outbox/new`, `/bots/new`, `/automations/new`, `/automations/$id/edit`) place the single-column numbered flow (capped at `896px`) inside an `@container` workspace alongside a 296px live preview panel (32px gap, combined content width cap `1224px`) that collapses below the form when container width is `< 1008px`, anchored by a sticky action bar.
- Dedicated route forms **must** wire `useLeaveGuard` / `useDirtyLeaveGuard` (`web/src/lib/leave-guard.ts`) to cover in-app routing, browser back/forward, `beforeunload`, and desktop `Cmd+R`.
- Modals with multiline inputs or >= 4 fields must intercept `Escape` and backdrop clicks when dirty and prompt for discard confirmation.
- Validation errors must bind to specific `<Field error={...} fieldKey={...}>` instances rather than only showing an unanchored banner string.

---

## 4. Copy, Placeholders, i18n & CSS Token Whitelist

1. **Neutral, professional placeholders (no anthropomorphic or pet names)**:
   - Use plain, domain-neutral examples (e.g. `` `客户支持` `` / `customer-support`, `` `值班运维` `` / `ops-oncall`, `` `每日研发群简报` `` / `Daily Engineering Briefing`).
   - **Never** use cutesy, pet, or anthropomorphic names (e.g. `` `小灵` ``, `support-ling`, `` `小助手` ``, `` `哨兵` ``, `` `小秘` ``, `` `宝宝` ``).
2. **No spatial direction hardcoding**:
   - UI copy and script template comments **must not** rely on breakpoint-sensitive spatial directions (`` `左侧` ``, `` `右侧` ``, `` `上方` ``, `` `下方` ``); reference named sections instead (e.g. the Permissions section).
3. **Verbatim action references**:
   - Guidance referencing a next step must match the exact visible label of the target control (e.g. `` `试跑` ``, `` `新建规则` ``).
4. **Full i18n coverage**:
   - Visible labels, placeholders, errors, toasts, and template titles/descriptions for new and refactored views should live in paired English/Chinese entries under `web/src/locales/*.ts`.
5. **Strict CSS token whitelist**:
   - Use only semantic color and layout tokens declared in `web/src/app.css` `@theme` / `@theme inline` (`primary`, `muted`, `card`, `border`, `destructive`, `success`, `warning`, `option-0..9-bg/fg`, etc.).
   - **Never** reference undeclared semantic utility classes (`bg-info-soft`, `text-info`, `border-info`, `bg-surface`), enforced automatically by `design-contract.test.tsx` (gates C1 / C2 / C3).

---

## 5. Mandatory 5-Section Template for Future UI/UX Specs

Every spec or intake brief introducing or refactoring a create/edit flow **must** contain the following 5 sections before coding starts:

```markdown
### 1. Container Decision
- Selected container: [Modal / Drawer / Dedicated Route]
- Scoring basis: visible fields = X, sections = Y, long text/code = yes/no, nested overlay = yes/no
- Routing & navigation: URL path / search params / post-submit redirect (`replace?`) / dirty-leave guard

### 2. Three-Breakpoint Wireframe (1440 / 1024 / 640)
- Specify primary sidebar, secondary sidebar, workspace net width, form `max-w`, and `@container` column breakpoints

### 3. Field Inventory Table (Single Source of Truth)
| Section | Field key | Short label | Control | Required | Default | Bottom hint | Validation | Conditional logic |
| :--- | :--- | :--- | :--- | :---: | :--- | :--- | :--- | :--- |

### 4. State Matrix
- Empty create / template prefill / edit / dirty leave confirmation / validation focus (including collapsed sections) / submitting / server error / concurrency conflict (ETag/409)

### 5. Alignment & Copy Review Checklist (Required for PR Review)
- [ ] Every input renders through `<Field>` with no raw label+input misalignment
- [ ] Every 2-column row uses `<FormRow cols={2}>` (`@container` + `items-start` + >= 240px per column)
- [ ] Labels stay short on one line; all hints sit below controls
- [ ] Zero undeclared CSS tokens (`info` / `surface`, etc.)
- [ ] Zero pet-name placeholders or spatial direction words; all copy in `web/src/locales/`
- [ ] Create and Edit share a single form component with zero duplication
```
