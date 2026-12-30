import { translateApiError } from "@/locales/errors";
import { operationsControlsText } from "@/locales/operations-controls";
import { formatMessage } from "@/locales/format-message";
import { LocalizedError } from "@/locales/localized-error";
import createClient from "openapi-fetch";
import { makeClientFetch } from "./bridge";
import type { components, paths } from "./schema";

/** Generated OpenAPI component schemas; the backend DTOs are the single source of truth. */
export type Schemas = components["schemas"];
export type Channel = Schemas["http.ChannelResp"];
export type Session = Schemas["http.SessionResp"];
export type SessionSearchItem = Schemas["http.SessionSearchItemResp"];
export type SessionSearchResp = Schemas["http.SessionSearchResp"];
/** Payload is Channel-defined JSON; readers narrow it with lib/message-payload. */
export type Message = Omit<Schemas["http.MessageResp"], "payload" | "channelID"> & { payload?: unknown; channelID?: string };
export type Submessage = Schemas["http.SubmessageResp"];
export type SubmessagePage = Schemas["http.SubmessagesResp"];
export type Media = Schemas["model.Media"];
export type Principal = Schemas["http.PrincipalResp"];

/** canViewWorkspacePlugins mirrors backend Principal.CanViewWorkspacePlugins for workspace-visible plugin views. */
export function canViewWorkspacePlugins(user: Principal | undefined): boolean {
  return !!user && (user.admin || Boolean(user.workspaceRead) || user.allChannels || (user.channelPermissions?.length ?? 0) > 0);
}
export type Pagination = Schemas["http.PaginationResp"];
export type ChatStreamEvent = Schemas["http.ChatStreamEvent"];
export type Run = Schemas["http.RunResp"];
export type RunsResp = Schemas["http.RunsResp"];
export type RunProducedAttention = Schemas["http.RunProducedAttentionResp"];
export type RunDetail = Schemas["http.RunDetailResp"];
export type RunTrace = Schemas["http.RunTraceResp"];
export type RunGap = Schemas["http.RunGapResp"];
export type TraceNode = Schemas["http.TraceNodeResp"];
export type TraceArtifact = Schemas["http.TraceArtifactResp"];
export type RunOriginSummary = Schemas["http.RunOriginSummaryResp"];
export type StepRun = Schemas["http.StepRunResp"];
export type Automation = Schemas["http.AutomationResp"];
export type Bot = Schemas["http.BotResp"];
export type Webhook = Schemas["http.WebhookResp"];
export type WebhookCall = Schemas["http.WebhookCallResp"];
export type WebhookDrop = Schemas["http.WebhookDropResp"];
export type WebhookScope = Schemas["http.WebhookScopeResp"];
export type WebhookScopeReq = Schemas["http.WebhookScopeReq"];
export type WebhookTestResp = Schemas["http.WebhookTestResp"];
export type WebhookProbeResp = Schemas["http.WebhookProbeResp"];
export type EventTypeItem = Schemas["http.EventTypeResp"];
export type EventLogSummary = Schemas["http.EventLogSummaryResp"];
export type EventLogPage = Schemas["http.EventLogPageResp"];
export type EventDetail = Schemas["http.EventDetailResp"];
export type EventExecutionDetail = Schemas["http.EventExecutionDetailResp"];
export type EventDetailWebhookCall = Schemas["http.EventDetailWebhookCallResp"];
export type EventPossibleWebhookDrop = Schemas["http.EventPossibleWebhookDropResp"];
export type EventRuleDiagnostic = Schemas["http.EventRuleDiagnosticResp"];
export type EventDiagnoseResp = Schemas["http.EventDiagnoseResp"];
export type EventHealth = Schemas["http.EventHealthResp"];
export type EventChannelHealth = Schemas["http.EventChannelHealthResp"];
export type OutboxTask = Schemas["http.OutboxTaskResp"];
export type OutboxTargetDetail = Schemas["http.OutboxTargetDetailResp"];
export type FileItem = Schemas["http.FileResp"];
export type APIKey = Schemas["http.APIKeyResp"];
export type Skill = Schemas["http.SkillResp"];
export type Tool = Schemas["http.ToolResp"];
export type MCPServer = Schemas["http.MCPServerResp"];
export type MCPServersResp = Schemas["http.MCPServersResp"];
export type MCPServerDetail = Schemas["http.MCPServerDetailResp"];
export type MCPTool = Schemas["http.MCPToolResp"];
export type MCPResource = Schemas["http.MCPResourceResp"];
export type MCPResourceTemplate = Schemas["http.MCPResourceTemplateResp"];
export type MCPBinding = Schemas["http.MCPBindingDTO"];
export type MCPBindingReference = Schemas["http.MCPBindingReferenceResp"];
export type MCPServerDeleteConflict = Schemas["http.MCPServerDeleteConflictResp"];
export type CreateMCPServerReq = Schemas["http.CreateMCPServerReq"];
export type UpdateMCPServerReq = Schemas["http.UpdateMCPServerReq"];
export type ProbeMCPServerReq = Schemas["http.ProbeMCPServerReq"];
export type ProbeMCPServerResp = Schemas["http.ProbeMCPServerResp"];
export type ReadMCPResourceReq = Schemas["http.ReadMCPResourceReq"];
export type ReadMCPResourceResp = Schemas["http.ReadMCPResourceResp"];
export type MCPResourcePreviewItem = Schemas["http.MCPResourcePreviewItemResp"];
export type DiscoverMagpieReq = Schemas["http.DiscoverMagpieReq"];
export type DiscoverMagpieResp = Schemas["http.DiscoverMagpieResp"];
export type MagpieEndpoint = Schemas["http.MagpieEndpointResp"];
export type ModelProvider = Schemas["http.ModelProviderResp"];
export type AvailableModel = Schemas["http.AvailableModelResp"];
export type IdentityDetail = Schemas["http.IdentityDetailResp"];
export type IdentityAccountProfile = Schemas["http.IdentityAccountProfileResp"];
export type IdentityAggregatedProfile = Schemas["http.IdentityAggregatedProfileResp"];
export type IdentityGroupProfile = Schemas["http.IdentityGroupProfileResp"];
export type IdentityDetailStats = Schemas["http.IdentityDetailStatsResp"];
export type IdentityStatsResp = Schemas["http.IdentityStatsResp"];
export type IdentityDetailCoverage = Schemas["http.IdentityDetailCoverageResp"];
export type IdentityDetailPerson = Schemas["http.IdentityDetailPersonResp"];
export type ProfileOverrides = Schemas["http.ProfileOverridesResp"];
export type ProfileOverridesPatch = Schemas["http.ProfileOverridesPatchReq"];
export type IdentityLabelItem = Schemas["http.IdentityLabelItemResp"];
export type IdentityLabelsResp = Schemas["http.IdentityLabelsResp"];
export type AnnotateIdentitiesResp = Schemas["http.AnnotateIdentitiesResp"];
export type IdentityReference = Schemas["http.IdentityReferenceResp"];
export type IdentityReferencePreviewField = Schemas["http.IdentityReferencePreviewFieldResp"];
export type IdentityGroupsResp = Schemas["http.IdentityGroupsResp"];
export type IdentityGroupItem = Schemas["http.IdentityGroupItemResp"];
export type IdentityMessagesResp = Schemas["http.IdentityMessagesResp"];
export type IdentityMessageItem = Schemas["http.IdentityMessageItemResp"];
export type IdentitySessionsResp = Schemas["http.IdentitySessionsResp"];
export type IdentitySessionItem = Schemas["http.IdentitySessionItemResp"];
export type IdentityRelationsResp = Schemas["http.IdentityRelationsResp"];
export type EntityRelationItem = Schemas["http.EntityRelationItemResp"];
export type EntityRelationPeer = Schemas["http.EntityRelationPeerResp"];
export type CreateIdentityRelationReq = Schemas["http.CreateIdentityRelationReq"];
export type IdentityContentResp = Schemas["http.IdentityContentResp"];
export type IdentityContentItem = Schemas["http.IdentityContentItemResp"];
export type IdentityContentCounts = Schemas["http.IdentityContentCountsResp"];
export type IdentityContentCoverage = Schemas["http.IdentityContentCoverageResp"];
export type Person = Schemas["http.PersonResp"];
export type PersonAccount = Schemas["http.PersonAccountResp"];
export type PersonMergeSuggestion = Schemas["http.PersonMergeSuggestionResp"];
export type PersonMergeSuggestionsResp = Schemas["http.PersonMergeSuggestionsResp"];
export type PersonExclusion = Schemas["http.PersonExclusionResp"];
export type PersonExclusionsResp = Schemas["http.PersonExclusionsResp"];
export type PersonAccountAdvisory = Schemas["http.PersonAccountAdvisoryResp"];
export type DirectoryItem = Schemas["http.DirectoryItemResp"];
export type DirectoryExcludedChannel = Schemas["http.DirectoryExcludedChannelResp"];
export type DirectoryPage = Schemas["http.DirectoryResp"];
export type DirectorySummary = Schemas["http.DirectorySummaryResp"];
export type DirectorySummaryCounts = Schemas["http.DirectorySummaryCountsResp"];
export type DirectorySummaryChannel = Schemas["http.DirectorySummaryChannelResp"];
export type DirectorySummaryPinned = Schemas["http.DirectorySummaryPinnedResp"];
export type AgentSession = Schemas["http.AgentSessionResp"];
export type AgentEntry = Schemas["http.AgentEntryResp"];
export type Contact = Schemas["http.ContactResp"];
export type Group = Schemas["http.GroupResp"];
export type GroupMember = Schemas["http.GroupMemberResp"];
export type SessionRule = Schemas["http.SessionRule"];

export type MessageParams = Readonly<Record<string, string | number>>;

/** ApiError carries the HTTP status, semantic code, optional messageParams, and safe message; X-Reqid helps correlate logs. */
export class ApiError extends Error {
  readonly status: number;
  readonly requestID: string;
  readonly data: unknown;
  readonly code: string;
  readonly messageParams?: MessageParams;
  constructor(
    status: number,
    message: string,
    requestID = "",
    data?: unknown,
    code = "",
    messageParams?: MessageParams,
  ) {
    super(message || `HTTP ${status}`);
    this.name = "ApiError";
    this.status = status;
    this.requestID = requestID;
    this.data = data;
    this.code = code;
    this.messageParams = messageParams;
  }
}

/** Listeners notified when any request returns 401, so the shell can return to login. */
const unauthorizedListeners = new Set<() => void>();
export function onUnauthorized(listener: () => void): () => void {
  unauthorizedListeners.add(listener);
  return () => unauthorizedListeners.delete(listener);
}

/** notifyUnauthorized alerts session listeners (e.g. from the WebSocket 401 probe) to re-auth. */
export function notifyUnauthorized(): void {
  unauthorizedListeners.forEach((fn) => fn());
}

/**
 * isChannelUpstreamAuthErrorData identifies structured upstream Channel 401 payloads forwarded
 * through failSource (carrying a non-empty string errorCode), distinct from Morning's own
 * unauthenticated session 401 responses.
 */
export function isChannelUpstreamAuthErrorData(data: unknown): data is Record<string, unknown> & { errorCode: string } {
  return isPlainObject(data) && typeof data.errorCode === "string" && data.errorCode.length > 0;
}

/**
 * Same-origin typed client. The browser sends the HttpOnly session Cookie automatically
 * with browser Origin / Sec-Fetch-Site headers used by the server for same-origin checks.
 */
export const client = createClient<paths>({ baseUrl: "", credentials: "same-origin", fetch: makeClientFetch(fetch) });

client.use({
  onResponse({ response }) {
    if (response.status !== 401) return response;
    return response
      .clone()
      .json()
      .then(
        (body: unknown) => {
          const data = isPlainObject(body) ? body.data : undefined;
          if (!isChannelUpstreamAuthErrorData(data)) {
            unauthorizedListeners.forEach((fn) => fn());
          }
          return response;
        },
        () => {
          unauthorizedListeners.forEach((fn) => fn());
          return response;
        },
      );
  },
});

export type Envelope<T> = {
  code?: string;
  data?: T;
  message?: string;
  messageParams?: Record<string, string | number>;
};
// Some operations declare several 200 media types (JSON and SSE), so the generated data type
// can be a union. Callers name T explicitly; the JSON envelope shape is uniform server-side.
type Result = { data?: unknown; error?: unknown; response: Response };

function readMessageParams(raw: unknown): MessageParams | undefined {
  if (!isPlainObject(raw)) return undefined;
  let out: Record<string, string | number> | undefined;
  for (const [k, v] of Object.entries(raw)) {
    if (typeof v === "string" || (typeof v === "number" && Number.isFinite(v))) {
      out ??= {};
      out[k] = v;
    }
  }
  return out;
}

function readStringField(record: Record<string, unknown>, key: string): string {
  const value = record[key];
  return typeof value === "string" ? value : "";
}

const invalidEnvelopeDefaults = {
  code: "common.upstream_error",
  message: "Invalid API response envelope.",
} as const;

/** errorFrom builds an ApiError from the common code/message/messageParams/data container. */
export function errorFrom(
  response: Response,
  body: unknown,
  defaults?: { code?: string; message?: string },
): ApiError {
  const record = isPlainObject(body) ? body : {};
  const code = readStringField(record, "code") || defaults?.code || "";
  const message = readStringField(record, "message") || response.statusText || defaults?.message || "";
  return new ApiError(
    response.status,
    message,
    response.headers.get("X-Reqid") ?? "",
    record.data,
    code,
    readMessageParams(record.messageParams),
  );
}

/** assertEnvelopeOK verifies that a 2xx JSON response carries explicit code === "ok". */
export function assertEnvelopeOK<T>(response: Response, body: unknown): T {
  if (!isPlainObject(body) || body.code !== "ok") {
    throw errorFrom(response, body, invalidEnvelopeDefaults);
  }
  return body.data as T;
}

/** unwrap resolves to the envelope's data or throws ApiError for non-2xx or non-"ok" responses. */
export async function unwrap<T>(request: Promise<Result>, decodeText?: (source: string) => unknown): Promise<T> {
  const { data, error, response } = await request;
  if (!response.ok || error !== undefined) throw errorFrom(response, error);
  let envelope: unknown = data;
  if (typeof data === "string" && decodeText) {
    try {
      envelope = decodeText(data);
    } catch {
      throw errorFrom(response, undefined, invalidEnvelopeDefaults);
    }
  }
  return assertEnvelopeOK<T>(response, envelope);
}

/** errorMessage gives a short user-facing description of any thrown value. */
export function errorMessage(error: unknown): string {
  if (error instanceof ApiError) return translateApiError(error.code, error.messageParams, error.message);
  if (error instanceof Error) return error.message;
  return String(error);
}

/** Page is the common list shape: items plus bidirectional cursors and an optional total. */
export type Page<T> = { items: T[]; pagination: Pagination; total?: number };

/** JSONObject is the generated type for open JSON object fields (params, config, metadata, schemas). */
export type JSONObject = Record<string, unknown>;

/** isPlainObject accepts only JSON objects, rejecting arrays, null and primitives. */
export function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** jsonObject passes a validated plain object to an open JSON object field of a request body. */
export function jsonObject(value: Record<string, unknown>): JSONObject {
  return value;
}

/** parseJSONObject parses user-entered JSON and requires an object; empty text is {}. */
export function parseJSONObject(text: string, label: string | (() => string) = () => operationsControlsText.content): Record<string, unknown> {
  const field = () => typeof label === "string" ? label : label();
  let parsed: unknown;
  try {
    parsed = JSON.parse(text.trim() || "{}");
  } catch {
    throw new LocalizedError(() => formatMessage(operationsControlsText.mustBeValidJson, { label: field() }), "invalid-json", { label });
  }
  if (!isPlainObject(parsed)) throw new LocalizedError(() => formatMessage(operationsControlsText.mustBeAJsonObject, { label: field() }), "not-object", { label });
  return parsed;
}
