// Canonical TypeScript contract for Morning views (window.morning)
// and backend plugin script/hook runtimes (morning).

type MorningViewCapability =
  | "api.channel"
  | "call"
  | "events"
  | "files.choose"
  | "files.get"
  | "files.save"
  | "files.upload"
  | "kv"
  | "publishContext"
  | "table.read"
  | "table.write"
  | "ui.askAssistant"
  | "ui.copyText"
  | "ui.insertDraft"
  | "ui.invokeAction"
  | "ui.openPage"
  | "ui.setHeader"
  | "ui.setHeight"
  | "ui.setRoute"
  | "ui.setSubnavOpen"
  | "ui.toast";

type MorningViewBridgeOp = "http" | "abort" | "files" | "ui" | "events" | "lifecycle";

type MorningHostShortcut = "mod+k" | "mod+," | "mod+\\" | "mod+shift+\\";

interface MorningBridgeError extends Error {
  status?: number;
  code?: string;
  data?: unknown;
  current?: unknown;
}

type MorningChannelApiGetPath =
  | ""
  | "/sessions"
  | "/sessions/{sessionID}"
  | "/sessions/{sessionID}/messages"
  | "/sessions/{sessionID}/messages/estimate"
  | "/sessions/{sessionID}/messages/{messageID}"
  | "/sessions/{sessionID}/messages/{messageID}/submessages"
  | "/sessions/{sessionID}/subsessions/{subID}"
  | "/messages"
  | "/messages/search"
  | "/contacts"
  | "/contacts/{contactID}"
  | "/groups"
  | "/groups/{groupID}"
  | "/groups/{groupID}/members"
  | "/tools"
  | "/tools/{name}"
  | "/tasks";

type MorningChannelApiPostPath = "/messages" | "/sync";

interface MorningChannelApiGetOptions {
  channelID?: string;
  path?: Record<string, string>;
  query?: Record<string, string | number | boolean | Record<string, unknown> | null | undefined>;
  signal?: AbortSignal;
}

interface MorningChannelApiGetResult<T = unknown> {
  data: T;
  source?: "backup";
}

interface MorningChannelApiPostOptions {
  channelID?: string;
  body?: Record<string, unknown>;
  contextRevision?: number;
  signal?: AbortSignal;
}

interface MorningChannelApiPostResult<T = unknown> {
  data: T;
}

interface MorningFileGetOptions {
  channelID?: string;
}

interface MorningFileChooseOptions {
  accept?: string;
  multiple?: boolean;
}

interface MorningFileUploadOptions {
  name?: string;
  channelID?: string;
}

interface MorningFileSaveOptions {
  ref?: string;
  blob?: Blob;
  name: string;
  channelID?: string;
}

type MorningViewUploadOrigin = "choose" | "upload" | "drop";

interface MorningViewUploadInfo {
  uploadID: string;
  name: string;
  size: number;
  mimeType?: string;
}

interface MorningViewUploadFileResult {
  ref: string;
  name: string;
  mimeType?: string;
  size?: number;
}

interface MorningViewUploadFrame extends MorningViewUploadInfo {
  origin?: MorningViewUploadOrigin;
  point?: { x: number; y: number };
  status: "uploading" | "ready" | "error" | "canceled";
  loaded: number;
  total: number;
  file?: MorningViewUploadFileResult;
  error?: string;
}

type MorningHeaderIcon =
  | "search"
  | "info"
  | "refresh"
  | "users"
  | "calendar"
  | "filter"
  | "plus"
  | "download"
  | "cloud-off"
  | "database"
  | "settings"
  | "panel-right";

interface MorningViewHeaderCrumb {
  id: string;
  label: string;
}

interface MorningViewHeaderBadge {
  tone: "warning" | "neutral";
  icon?: MorningHeaderIcon;
  label: string;
}

interface MorningViewHeaderAction {
  id: string;
  label: string;
  icon: MorningHeaderIcon;
  pressed?: boolean;
  disabled?: boolean;
  shortcut?: "mod+f";
}

interface MorningViewHeaderSpec {
  title?: string;
  crumbs?: MorningViewHeaderCrumb[];
  badges?: MorningViewHeaderBadge[];
  actions?: MorningViewHeaderAction[];
  subnav?: boolean;
}

type MorningViewActionEvent =
  | { kind: "crumb"; id: string }
  | { kind: "action"; id: string; channelID?: string; sessionID?: string; messageID?: string };

interface MorningViewRoute {
  sessionID?: string;
  messageID?: string;
  at?: string;
  view?: string;
  subpath?: string;
  params?: Record<string, string | number | boolean | null | undefined>;
}

interface MorningAskAssistantOptions {
  prompt: string;
  context?: string | Record<string, unknown>;
  selection?: string | Record<string, unknown>;
}

interface MorningViewRouteOptions {
  replace?: boolean;
  contextRevision?: number;
}

interface MorningToastPayload {
  kind: "info" | "success" | "error";
  message: string;
}

interface MorningInsertDraftOptions {
  channelID?: string;
  sessionID?: string;
  contextRevision?: number;
}

interface MorningInvokeActionPayload {
  package?: string;
  sessionID?: string;
  messageID?: string;
  contextRevision?: number;
}

interface MorningOpenPageOptions {
  reference?: string;
  plugin?: string;
  nodeID?: string;
  path?: string;
  row?: string;
  channelID?: string;
}

interface MorningViewSuggestion {
  label: string;
  text: string;
}

interface MorningPublishedContext {
  summary?: string;
  suggestions?: MorningViewSuggestion[];
}

interface MorningKVEntry {
  key: string;
  value: string;
  revision: number;
  updatedAt?: string;
}

interface MorningKVList {
  items: MorningKVEntry[];
  nextCursor?: string;
  truncated?: boolean;
}

interface MorningKVListOptions {
  prefix?: string;
  limit?: number;
  cursor?: string;
}

interface MorningKVPatchOp {
  op?: "set" | "delete";
  key: string;
  value?: string;
  expectedRevision?: number;
}

interface MorningKVPatchItemResult {
  key: string;
  ok: boolean;
  version?: number;
  conflict?: boolean;
  current?: MorningKVEntry;
  error?: string;
}

interface MorningKVPatchResult {
  items: MorningKVPatchItemResult[];
}

interface MorningViewEvent<T = unknown> {
  id?: string;
  type: string;
  time?: string;
  data?: T;
}

interface MorningTheme {
  colorScheme?: "light" | "dark";
  [token: string]: string | undefined;
}

interface MorningViewLayout {
  docked: boolean;
  subnav: boolean;
  wide: boolean;
}

interface MorningViewSubnav {
  docked: boolean;
  open: boolean;
}

interface MorningPluginIconObject {
  name?: string;
  path?: string;
  viewBox?: string;
  mode?: "stroke" | "fill";
}

type MorningPluginIcon = string | MorningPluginIconObject;

interface MorningContextAction {
  id: string;
  package: string;
  placement: "session.menu" | "message.menu";
  title: string;
  icon?: MorningPluginIcon;
}

type MorningViewSlot =
  | "page"
  | "channel.aside"
  | "entity.detail"
  | "table.view"
  | "dashboard.widget"
  | "record.detail";

interface MorningEntityDetailSource {
  channelID: string;
  kind: "contact" | "group";
  contactID?: string;
  groupID?: string;
}

interface MorningViewContextBase {
  channelID?: string;
  channelType?: string;
  identityURI?: string;
  source?: MorningEntityDetailSource;
  locale?: string;
  sessionID?: string;
  messageID?: string;
  at?: string;
  view?: string;
  subpath?: string;
  params?: Record<string, string>;
  reference?: string;
  canWrite?: boolean;
  isAdmin?: boolean;
  contextRevision?: number;
  actions?: MorningContextAction[];
  layout?: MorningViewLayout;
  subnav?: MorningViewSubnav;
  tableID?: string;
  viewID?: string;
  rowID?: string;
  dashboardID?: string;
  widgetID?: string;
  widgetConfig?: Record<string, unknown>;
  allowedTableIDs?: readonly string[];
}

interface MorningPageViewContext extends MorningViewContextBase {
  slot: "page";
}

interface MorningChannelAsideViewContext extends MorningViewContextBase {
  slot: "channel.aside";
}

interface MorningEntityDetailViewContext extends MorningViewContextBase {
  slot: "entity.detail";
  identityURI?: string;
  source?: MorningEntityDetailSource;
}

interface MorningTableViewContext extends MorningViewContextBase {
  slot: "table.view";
  tableID?: string;
  viewID?: string;
}

interface MorningDashboardWidgetViewContext extends MorningViewContextBase {
  slot: "dashboard.widget";
  dashboardID?: string;
  widgetID?: string;
  tableID?: string;
  widgetConfig?: Record<string, unknown>;
}

interface MorningRecordDetailViewContext extends MorningViewContextBase {
  slot: "record.detail";
  tableID?: string;
  rowID?: string;
}

type MorningViewContext =
  | MorningPageViewContext
  | MorningChannelAsideViewContext
  | MorningEntityDetailViewContext
  | MorningTableViewContext
  | MorningDashboardWidgetViewContext
  | MorningRecordDetailViewContext;

type MorningViewVisibility = "visible" | "hidden";

interface MorningViewAPI {
  get<T = unknown>(
    path: MorningChannelApiGetPath | (string & {}),
    options?: MorningChannelApiGetOptions,
  ): Promise<MorningChannelApiGetResult<T>>;
  post<T = unknown>(
    path: MorningChannelApiPostPath | (string & {}),
    options?: MorningChannelApiPostOptions,
  ): Promise<MorningChannelApiPostResult<T>>;
}

interface MorningViewFiles {
  /**
   * Synchronously resolves a valid media://file_<uuidv7> or bare file_<uuidv7> reference
   * to a direct /files/<path> capability URL against document.baseURI for <img>/<video>/<audio>.
   * Throws on invalid or path-traversal references.
   */
  url(ref: string): string;
  get(ref: string, options?: MorningFileGetOptions): Promise<Blob>;
  choose(options?: MorningFileChooseOptions): Promise<MorningViewUploadInfo[]>;
  upload(blob: Blob, options?: MorningFileUploadOptions): Promise<MorningViewUploadInfo>;
  cancel(uploadID: string): Promise<void>;
  onUpload(fn: (frame: MorningViewUploadFrame) => void): () => void;
  save(options: MorningFileSaveOptions): Promise<void>;
}

interface MorningViewUI {
  setHeader(header: MorningViewHeaderSpec): Promise<void>;
  onAction(fn: (event: MorningViewActionEvent) => void): () => void;
  setRoute(route?: MorningViewRoute, options?: MorningViewRouteOptions): Promise<void>;
  setSubnavOpen(open: boolean): Promise<void>;
  setHeight(height: number): Promise<void>;
  toast(payload: MorningToastPayload): Promise<void>;
  copyText(text: string): Promise<void>;
  insertDraft(text: string, options?: MorningInsertDraftOptions): Promise<void>;
  invokeAction(actionID: string, payload?: MorningInvokeActionPayload): Promise<void>;
  openPage(pageID: string, options?: MorningOpenPageOptions): Promise<void>;
  askAssistant(options: MorningAskAssistantOptions): Promise<void>;
  /**
   * Subscribes to plain-text draft insertions from a host suggestion chip or channel.aside panel.
   * Return false to decline the insertion so the host reports view_not_ready to the caller.
   */
  onDraftInsert(fn: (text: string) => boolean | void): () => void;
}

interface MorningViewKV {
  get(key: string): Promise<MorningKVEntry>;
  get(): Promise<MorningKVList>;
  get(key?: string): Promise<MorningKVEntry | MorningKVList>;
  list(options?: MorningKVListOptions): Promise<MorningKVList>;
  set(key: string, value: string, expectedRevision?: number): Promise<MorningKVEntry>;
  patch(ops: readonly MorningKVPatchOp[]): Promise<MorningKVPatchResult>;
  delete(key: string, expectedRevision?: number): Promise<void>;
}

interface MorningViewTable {
  getSchema<T = unknown>(tableID?: string): Promise<T>;
  queryWindow<T = unknown>(query: Record<string, unknown>, tableID?: string): Promise<T>;
  queryStats<T = unknown>(query: Record<string, unknown>, tableID?: string): Promise<T>;
  mutateRows<T = unknown>(payload: Record<string, unknown>, tableID?: string): Promise<T>;
  openRecord(rowID: string, tableID?: string): Promise<void>;
}

interface MorningOpenMessageOptions {
  /** When true, open the message inside Morning's stack-top EvidencePeek drawer instead of navigating away. */
  peek?: boolean;
}

interface MorningViewBridge {
  has(capability: MorningViewCapability | (string & {})): boolean;
  call<T = unknown>(name: string, args?: Record<string, unknown>): Promise<T>;
  openMessage(ref: string, options?: MorningOpenMessageOptions): Promise<void>;
  openEntity(identityURI: string): Promise<void>;
  openPage(pageID: string, options?: MorningOpenPageOptions): Promise<void>;
  openExternal(url: string): Promise<void>;
  readonly api: MorningViewAPI;
  readonly files: MorningViewFiles;
  readonly ui: MorningViewUI;
  readonly kv: MorningViewKV;
  readonly table: MorningViewTable;
  publishContext(payload: MorningPublishedContext): Promise<void>;
  /**
   * Subscribes to plain-text draft insertions from a host suggestion chip or channel.aside panel.
   * Return false to decline the insertion so the host reports view_not_ready to the caller.
   */
  onDraftInsert(fn: (text: string) => boolean | void): () => void;
  onEvent<T = unknown>(fn: (event: MorningViewEvent<T>) => void): () => void;
  readonly theme: MorningTheme;
  onTheme(fn: (theme: MorningTheme) => void): () => void;
  readonly context: MorningViewContext;
  onContext(fn: (context: MorningViewContext) => void): () => void;
  readonly visibility: MorningViewVisibility;
  onVisibility(fn: (visibility: MorningViewVisibility) => void): () => void;
}

interface MorningWorkspaceBinding {
  nodeID: string;
  admissionPath?: string;
}

interface MorningPluginTemplateBinding {
  package: string;
  poolNodeID: string;
  template: string;
  tableNodeID: string;
}

interface MorningPluginViewReference {
  pageID?: string;
  poolNodeID: string;
  segments: string[];
}

interface MorningScriptContext {
  readonly function?: string;
  readonly codeDigest?: string;
  readonly acceptedAt?: string;
  readonly runID: string;
  readonly requestID?: string;
  readonly config?: Record<string, unknown>;
  readonly invocation?: Record<string, unknown>;
  readonly paths?: Record<string, string>;
  readonly pool?: MorningWorkspaceBinding;
  readonly templates?: Record<string, MorningPluginTemplateBinding>;
  readonly view?: MorningPluginViewReference;
  readonly os?: "darwin" | "windows" | "linux" | (string & {});
  readonly arch?: string;
  readonly homeDir?: string;
}

interface MorningExecStartInput {
  argv: string[];
  env?: Record<string, string>;
  stdin?: string;
  redactStdin?: boolean;
  redactEnv?: boolean;
  cwd?: string;
  allowBreakaway?: boolean;
}

interface MorningExecStartResult {
  jobID: string;
}

interface MorningExecWaitInput {
  jobID: string;
  timeoutSeconds?: number;
}

interface MorningExecWaitResult {
  status: "running" | "exited" | "killed" | "failed_to_start";
  exitCode?: number;
  stdout: string;
  stderr: string;
  truncated?: boolean;
}

interface MorningExecKillInput {
  jobID: string;
}

interface MorningExecJob {
  jobID: string;
  package: string;
  argv: string[];
  startedAt: string;
  status: "running" | "exited" | "killed" | "failed_to_start";
}

type MorningExecServicePhase = "starting" | "running" | "restarting" | "stopped" | "failed";

type MorningExecServiceDesiredState = "running" | "stopped";

interface MorningExecStartServiceInput {
  name: string;
  argv: string[];
  env?: Record<string, string>;
  cwd?: string;
}

interface MorningExecStopServiceInput {
  name: string;
}

interface MorningExecService {
  package: string;
  name: string;
  argv: string[];
  cwd?: string;
  desiredState: MorningExecServiceDesiredState;
  phase: MorningExecServicePhase;
  failure?: string;
  restartCount: number;
  startedAt?: string;
  updatedAt: string;
  digestMismatch?: boolean;
}

interface MorningLLMGenerateInput {
  prompt?: string;
  instructions?: string;
  messages?: MorningHookMessage[];
  model?: string;
  outputSchema?: Record<string, unknown>;
  prepare?: boolean;
  parallel?: boolean;
  continueFrom?: string;
  correction?: string;
  returnErrors?: boolean;
  [key: string]: unknown;
}

interface MorningLLMGenerateResult {
  callID?: string;
  text?: string;
  output?: unknown;
  inputLimit?: number;
  outputLimit?: number;
  failureKind?: string;
  [key: string]: unknown;
}

interface MorningAgentRunInput {
  prompt?: string;
  instructions?: string;
  tools?: string[];
  model?: string;
  parallel?: boolean;
  [key: string]: unknown;
}

interface MorningAgentRunResult {
  output?: unknown;
  text?: string;
  [key: string]: unknown;
}

interface MorningScriptViews {
  post(event: string, payload?: unknown): { ok: true };
}

interface MorningScriptExec {
  start(input: MorningExecStartInput): MorningExecStartResult;
  wait(input: MorningExecWaitInput): MorningExecWaitResult;
  kill(input: MorningExecKillInput): MorningExecJob;
  list(): MorningExecJob[];
  startService(input: MorningExecStartServiceInput): MorningExecService;
  stopService(input: MorningExecStopServiceInput): MorningExecService;
  listServices(): MorningExecService[];
}

interface MorningScriptLLM {
  generate(input: MorningLLMGenerateInput & { parallel: true }): Promise<MorningLLMGenerateResult>;
  generate(input: MorningLLMGenerateInput): MorningLLMGenerateResult;
}

interface MorningScriptAgent {
  run(input: MorningAgentRunInput & { parallel: true }): Promise<MorningAgentRunResult>;
  run(input: MorningAgentRunInput): MorningAgentRunResult;
}

interface MorningScriptHTTPFetchOptions {
  method?: "GET" | "POST" | "PUT" | "PATCH" | "DELETE" | "HEAD";
  headers?: Record<string, string>;
  body?: string;
  timeoutMs?: number;
}

interface MorningScriptHTTPFetchError {
  code: string;
  message: string;
}

interface MorningScriptHTTPFetchResult {
  ok: boolean;
  status: number;
  headers: Record<string, string>;
  body: string;
  error?: MorningScriptHTTPFetchError;
}

interface MorningScriptHTTP {
  fetch(url: string, options?: MorningScriptHTTPFetchOptions): MorningScriptHTTPFetchResult;
}

interface MorningScriptKVScopeOptions {
  scope?: "shared" | "user";
}

interface MorningScriptKVListOptions extends MorningKVListOptions, MorningScriptKVScopeOptions {}

interface MorningScriptKVSetOptions extends MorningScriptKVScopeOptions {
  expectedRevision?: number;
}

interface MorningScriptKVSetResult {
  ok: boolean;
  key?: string;
  value?: string;
  revision?: number;
  updatedAt?: string;
  current?: MorningKVEntry | null;
}

interface MorningScriptKVDeleteResult {
  ok: boolean;
  deleted?: boolean;
  key?: string;
  revision?: number;
  current?: MorningKVEntry | null;
}

interface MorningScriptKV {
  get(key: string, options?: MorningScriptKVScopeOptions): MorningKVEntry | null;
  list(options?: MorningScriptKVListOptions): MorningKVList;
  set(key: string, value: string, options?: number | MorningScriptKVSetOptions): MorningScriptKVSetResult;
  patch(ops: readonly MorningKVPatchOp[], options?: MorningScriptKVScopeOptions): MorningKVPatchResult;
  delete(key: string, options?: number | MorningScriptKVSetOptions): MorningScriptKVDeleteResult;
}

interface MorningScriptEventEmitResult {
  ok: true;
  type: string;
  sequence: number;
  depth: number;
  time: string;
}

interface MorningScriptEventListQuery {
  types?: string[];
  channelID?: string;
  afterSeq?: number;
  limit?: number;
}

interface MorningScriptEventRecord {
  sequence: number;
  type: string;
  channelID?: string;
  sessionID?: string;
  data: Record<string, unknown>;
  depth: number;
  time: string;
}

interface MorningScriptEventListResult {
  items: MorningScriptEventRecord[];
  nextAfterSeq?: number;
  hasMore: boolean;
}

interface MorningScriptEvents {
  emit(name: string, data?: Record<string, unknown>): MorningScriptEventEmitResult;
  list(query?: MorningScriptEventListQuery): MorningScriptEventListResult;
}

interface MorningScriptRuntime {
  readonly context: MorningScriptContext;
  requestID(): string;
  log(message: unknown, data?: unknown): void;
  call<T = unknown>(
    name: string,
    args?: Record<string, unknown>,
    options?: { channel?: string },
  ): T;
  readonly http: MorningScriptHTTP;
  readonly kv: MorningScriptKV;
  readonly events: MorningScriptEvents;
  readonly views: MorningScriptViews;
  readonly exec: MorningScriptExec;
  readonly llm: MorningScriptLLM;
  readonly agent: MorningScriptAgent;
}

interface MorningHookTextPart {
  type: "text";
  text: string;
}

interface MorningHookMessage {
  role: "user" | "host" | "assistant" | "system";
  parts: MorningHookTextPart[];
}

interface MorningAgentPrepareHookInput {
  instructions: string;
  messages: MorningHookMessage[];
  tools: Record<string, unknown>[];
  step: number;
}

interface MorningAgentPrepareHookOutput {
  appendInstructions?: string;
  appendMessages?: Array<{
    role: "user" | "host";
    parts: MorningHookTextPart[];
  }>;
}

type MorningAgentPrepareHookResult = MorningAgentPrepareHookOutput | null | undefined;

interface MorningToolBeforeHookInput {
  tool: string;
  args: Record<string, unknown> | string;
  readOnly: boolean;
}

type MorningToolBeforeHookResult =
  | { deny: string }
  | { replaceArgs: Record<string, unknown> }
  | null
  | undefined;

interface MorningToolAfterHookInput {
  tool: string;
  output: string;
}

type MorningToolAfterHookResult = { replaceOutput?: string } | null | undefined;

interface MorningSendMedia {
  url: string;
  type: string;
  name?: string;
  mimeType?: string;
  size?: number;
}

interface MorningSendMention {
  contactID?: string;
  name?: string;
  isSelf?: boolean;
  all?: boolean;
}

interface MorningSendContentPart {
  type: string;
  content: string;
  media?: MorningSendMedia[];
  mentions?: MorningSendMention[];
  replyToMessageID?: string;
}

interface MorningMessageBeforeSendHookInput {
  channelID: string;
  channelType: string;
  sessionID: string;
  subsessionID?: string;
  contents: MorningSendContentPart[];
  callerKind: string;
  callerID: string;
  outboxID?: string;
  via?: string;
}

type MorningMessageBeforeSendHookResult =
  | { deny: string }
  | { replaceContents: MorningSendContentPart[] }
  | null
  | undefined;

interface MorningToastHelpers {
  show(payload: MorningToastPayload): Promise<void>;
  info(message: string): Promise<void>;
  success(message: string): Promise<void>;
  error(message: string): Promise<void>;
}

interface MorningClient extends MorningViewBridge {
  readonly available: boolean;
  onEvents<T = unknown>(handlers: {
    onEvent: (event: MorningViewEvent<T>) => void;
    onResync?: (event: MorningViewEvent) => void;
  }): () => void;
  readonly toast: MorningToastHelpers;
}

type MorningKitTagName =
  | "mk-avatar"
  | "mk-composer"
  | "mk-drawer"
  | "mk-icon"
  | "mk-lightbox"
  | "mk-markdown"
  | "mk-media"
  | "mk-menu"
  | "mk-popover"
  | "mk-scroll-view"
  | "mk-split-pane"
  | "mk-time";

type MkTimeMode = "relative" | "datetime" | "date" | "time" | "day";
type MkMarkdownMode = "doc" | "im";
type MkMediaKind = "auto" | "image" | "sticker" | "video" | "audio" | "file";
type MkMediaLoadState = "idle" | "loading" | "loaded" | "error";
type MkDrawerSide = "left" | "right" | "bottom";
type MkDrawerCloseReason = "backdrop" | "escape" | "close-button" | "api";
type MkLightboxCloseReason = "backdrop" | "escape" | "close-button" | "api";
type MkAvatarShape = "circle" | "rounded";
type MkSplitPaneSidebarSource = "host" | "scrim" | "escape" | "api";
type MkSplitPaneAsideSource = "scrim" | "escape" | "api";
type MkScrollAnchor = "top" | "bottom";
type MkOverlaySide = "top" | "bottom" | "left" | "right";
type MkOverlayAlign = "start" | "center" | "end";
type MkPopoverOpenReason = "trigger" | "outside" | "escape" | "api";

interface MkUploadedFile {
  ref: string;
  name: string;
  mimeType?: string;
  size?: number;
}

interface MkAttachmentState {
  id: string;
  uploadID?: string;
  name: string;
  size: number;
  mimeType?: string;
  previewUrl?: string;
  status: "uploading" | "ready" | "error";
  progress: number;
  file?: MkUploadedFile;
  error?: string;
}

interface MkComposerInputDetail {
  value: string;
  selectionStart: number;
  selectionEnd: number;
}

interface MkComposerSubmitDetail {
  text: string;
  files: MkUploadedFile[];
  reset: () => void;
}

interface MkComposerAttachmentsChangeDetail {
  items: MkAttachmentState[];
  uploading: boolean;
}

interface MkComposerFilesSelectedDetail {
  files: File[];
}

interface MkComposerKeyDownDetail {
  key: string;
  code: string;
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
  repeat: boolean;
  isComposing: boolean;
  originalEvent: KeyboardEvent;
}

interface MkDrawerOpenChangeDetail {
  open: boolean;
  reason: MkDrawerCloseReason;
}

interface MkLightboxItem {
  src: string;
  kind?: "image" | "video";
  alt?: string;
  name?: string;
  poster?: string;
  previewSrc?: string;
  loop?: boolean;
  muted?: boolean;
  width?: number;
  height?: number;
}

interface MkLightboxOpenChangeDetail {
  open: boolean;
  reason: MkLightboxCloseReason;
}

interface MkLightboxIndexChangeDetail {
  index: number;
  item: MkLightboxItem;
}

interface MkLightboxDownloadDetail {
  item: MkLightboxItem;
  index: number;
}

interface MkMediaLoadStateDetail {
  loadState: MkMediaLoadState;
  src: string;
  kind: Exclude<MkMediaKind, "auto">;
}

interface MkMediaClickDetail {
  src: string;
  kind: Exclude<MkMediaKind, "auto">;
  alt: string;
  poster?: string;
  width?: number;
  height?: number;
  media?: MkMediaItem;
}

interface MorningKitSanitizeHTMLOptions {
  allowedTags?: readonly string[];
  allowedAttrs?: readonly string[];
  allowDataAttrs?: boolean;
}

type MkMenuItem =
  | {
      type: "separator";
    }
  | {
      type?: "item";
      id: string;
      label: string;
      icon?: MorningPluginIcon;
      shortcut?: string;
      disabled?: boolean;
      danger?: boolean;
      selected?: boolean;
    };

type MkMenuActionPayload = Pick<MorningInvokeActionPayload, "sessionID" | "messageID">;

interface MkMenuSelectDetail {
  id: string;
  source: "item" | "host-action";
  item?: Extract<MkMenuItem, { id: string }>;
  action?: MorningContextAction;
  contextRevision?: number;
}

interface MkMenuOpenChangeDetail {
  open: boolean;
}

interface MkPopoverAnchorRect {
  x: number;
  y: number;
  width?: number;
  height?: number;
}

type MkPopoverAnchor = HTMLElement | MkPopoverAnchorRect | null;

interface MkPopoverOpenChangeDetail {
  open: boolean;
  reason: MkPopoverOpenReason;
}

interface MkMediaItem {
  url: string;
  type?: string;
  name?: string;
  mimeType?: string;
  size?: number;
  width?: number;
  height?: number;
  durationMs?: number;
  thumbnail?: string;
}

interface MkLinkClickDetail {
  href: string;
  text: string;
  kind: "external" | "media" | "mailto";
}

interface MkMediaLoadDetail {
  src: string;
  kind: Exclude<MkMediaKind, "auto">;
}

interface MkMediaErrorDetail {
  src: string;
  kind: Exclude<MkMediaKind, "auto">;
  status: "failed";
}

interface MkMediaSaveDetail {
  src: string;
  name: string;
}

interface MkAvatarErrorDetail {
  src: string;
}

interface MkSidebarChangeDetail {
  open: boolean;
  docked: boolean;
  source: MkSplitPaneSidebarSource;
}

interface MkAsideChangeDetail {
  open: boolean;
  source: MkSplitPaneAsideSource;
}

interface MkResizeDetail {
  sidebarWidth: number;
}

interface MkScrollToKeyOptions {
  align?: "start" | "center" | "end";
  highlight?: boolean;
  behavior?: "auto" | "smooth";
}

interface MkScrollToEndOptions {
  stick?: boolean;
}

interface MkReachStartDetail {
  scrollTop: number;
}

interface MkReachEndDetail {
  distanceFromEnd: number;
}

interface MkStickChangeDetail {
  stuckToEnd: boolean;
  detached: boolean;
}

interface MorningKitLightboxOptions {
  src: string;
  kind?: "image" | "video";
  alt?: string;
  poster?: string;
  width?: number;
  height?: number;
  trigger?: Element | null;
}

interface MorningKitDialogOptions {
  closeOnBackdrop?: boolean;
  onClose?: () => void;
}

interface MorningKitDialogController {
  open(trigger?: Element | null): void;
  close(returnValue?: string): void;
  dispose(): void;
}

interface MorningKitFormatTimeOptions {
  mode?: MkTimeMode;
  locale?: string;
  seconds?: boolean;
}

type MorningKitChartType = "bar" | "horizontalBar" | "line" | "area" | "pie" | "donut";

interface MorningKitChartDatum {
  label: string;
  value: number;
  color?: string;
}

interface MorningKitChartOptions {
  type: MorningKitChartType;
  data: readonly MorningKitChartDatum[];
  title?: string;
  width?: number;
  height?: number;
  showValues?: boolean;
  showLegend?: boolean;
  emptyText?: string;
  formatValue?: (value: number) => string;
}

interface MorningKitChartHandle {
  update(options: MorningKitChartOptions): void;
  destroy(): void;
}

interface MorningKitRuntime {
  readonly build: string;
  readonly elements: readonly MorningKitTagName[];
  has(tag: MorningKitTagName | (string & {})): boolean;
  readonly client: MorningClient;
  chart(container: HTMLElement, options: MorningKitChartOptions): MorningKitChartHandle;
  openLightbox(options: MorningKitLightboxOptions): void;
  bindDialog(dialog: HTMLDialogElement, options?: MorningKitDialogOptions): MorningKitDialogController;
  pauseAllMedia(root?: ParentNode | null): number;
  sanitizeHTML(html: string, options?: MorningKitSanitizeHTMLOptions): string;
  formatTime(value: string | number | undefined, options?: MorningKitFormatTimeOptions): string;
}

interface MkAvatarElement extends HTMLElement {
  src: string;
  name: string;
  seed: string;
  size: number;
  shape: MkAvatarShape;
}

interface MkComposerElement extends HTMLElement {
  value: string;
  placeholder: string;
  disabled: boolean;
  submitting: boolean;
  attachments: boolean;
  accept: string;
  multiple: boolean;
  acceptDraftInsert: boolean;
  acceptDrops: boolean;
  maxRows: number;
  submitLabel: string;
  readonly uploading: boolean;
  readonly readyFiles: readonly MkUploadedFile[];
  readonly canSubmit: boolean;
  focus(options?: FocusOptions): void;
  reset(): void;
  insertText(text: string): void;
  openFilePicker(accept?: string): Promise<void>;
  addFiles(files: File[] | FileList): Promise<void>;
  clearAttachments(): void;
}

interface MkDrawerElement extends HTMLElement {
  open: boolean;
  side: MkDrawerSide;
  size: string;
  label: string;
  dismissOnBackdrop: boolean;
  dismissOnEscape: boolean;
  modal: boolean;
  show(): void;
  close(reason?: MkDrawerCloseReason): void;
  toggle(): void;
}

interface MkIconElement extends HTMLElement {
  name: string;
  size: number;
  strokeWidth: number;
  label: string;
  icon: MorningPluginIcon | undefined;
}

interface MkLightboxElement extends HTMLElement {
  open: boolean;
  src: string;
  kind: "image" | "video";
  alt: string;
  poster: string;
  items: readonly MkLightboxItem[] | undefined;
  index: number;
  readonly zoom: number;
  show(index?: number): void;
  close(): void;
  next(): void;
  prev(): void;
  zoomIn(): void;
  zoomOut(): void;
  resetZoom(): void;
  pause(): void;
}

interface MkMarkdownElement extends HTMLElement {
  content: string;
  mode: MkMarkdownMode;
  defaultMediaKind: string;
  mediaItems: readonly MkMediaItem[] | undefined;
  readonly loadState: MkMediaLoadState;
}

interface MkMediaElement extends HTMLElement {
  src: string;
  kind: MkMediaKind;
  name: string;
  mimeType: string;
  size: number | undefined;
  width: number | undefined;
  height: number | undefined;
  durationMs: number | undefined;
  poster: string;
  compact: boolean;
  noLightbox: boolean;
  media: MkMediaItem | undefined;
  readonly loadState: MkMediaLoadState;
  retry(): void;
  openPreview(): void;
  pause(): void;
}

interface MkMenuElement extends HTMLElement {
  open: boolean;
  side: MkOverlaySide;
  align: MkOverlayAlign;
  offset: number;
  actionPlacement: string;
  items: readonly MkMenuItem[] | undefined;
  actionPayload: MkMenuActionPayload | undefined;
  contextRevision: number | undefined;
  show(): void;
  openAt(clientX: number, clientY: number): void;
  close(): void;
}

interface MkPopoverElement extends HTMLElement {
  open: boolean;
  side: MkOverlaySide;
  align: MkOverlayAlign;
  offset: number;
  dismissOnOutside: boolean;
  dismissOnEscape: boolean;
  returnFocus: boolean;
  matchAnchorWidth: boolean;
  anchor: MkPopoverAnchor | undefined;
  show(): void;
  hide(): void;
  toggle(): void;
  reposition(): void;
}

interface MkScrollViewElement extends HTMLElement {
  anchor: MkScrollAnchor;
  preloadMargin: number;
  stickThreshold: number;
  atEnd: boolean;
  highlightDuration: number;
  readonly stuckToEnd: boolean;
  readonly detached: boolean;
  scrollToKey(key: string, opts?: MkScrollToKeyOptions): boolean;
  scrollToStart(): void;
  scrollToEnd(opts?: MkScrollToEndOptions): void;
}

interface MkSplitPaneElement extends HTMLElement {
  sidebarWidth: string;
  minSidebarWidth: number;
  maxSidebarWidth: number;
  asideWidth: string;
  resizable: boolean;
  sidebarOpen: boolean;
  asideOpen: boolean;
  dockBreakpoint: number;
  syncSubnav: boolean;
  setSidebarOpen(open: boolean): void;
  setAsideOpen(open: boolean): void;
  resetSidebarWidth(): void;
}

interface MkTimeElement extends HTMLElement {
  value: string | number | undefined;
  mode: MkTimeMode;
  seconds: boolean;
  locale: string | undefined;
}

interface HTMLElementTagNameMap {
  "mk-avatar": MkAvatarElement;
  "mk-composer": MkComposerElement;
  "mk-drawer": MkDrawerElement;
  "mk-icon": MkIconElement;
  "mk-lightbox": MkLightboxElement;
  "mk-markdown": MkMarkdownElement;
  "mk-media": MkMediaElement;
  "mk-menu": MkMenuElement;
  "mk-popover": MkPopoverElement;
  "mk-scroll-view": MkScrollViewElement;
  "mk-split-pane": MkSplitPaneElement;
  "mk-time": MkTimeElement;
}

interface Window {
  readonly morning: MorningViewBridge;
  readonly morningKit: MorningKitRuntime;
}

declare const morning: MorningScriptRuntime;
