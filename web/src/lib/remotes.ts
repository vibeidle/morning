import { queryOptions, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";
import { ApiError, client, isPlainObject, unwrap, type APIKey, type Schemas } from "./api";

export type RemoteDevice = Schemas["http.RemoteResp"];
export type RemotesResponse = Schemas["http.RemotesResp"];
export type RemoteChannelOffer = Schemas["http.RemoteChannelOfferResp"];
export type RemoteChannelsResponse = Schemas["http.RemoteChannelsResp"];
export type ChannelOwnershipClaim = Schemas["http.ChannelOwnershipClaimResp"];
export type ChannelOwnershipClaimsResponse = Schemas["http.ChannelOwnershipClaimsResp"];
export type RemoteRemovalPreview = Schemas["http.RemoteRemovalPreviewResp"];
export type RemovalChannelPreview = Schemas["http.RemovalChannelPreviewResp"];
export type RemovalAPIKeyPreview = Schemas["http.RemovalAPIKeyPreviewResp"];
export type PendingShareRequest = Schemas["http.PendingShareRequestResp"];
export type DirectoryState = Schemas["http.DirectoryStateResp"];
export type RemoteIdentityReplacementMatch = Schemas["http.RemoteIdentityReplacementMatchResp"];
export type RemoteIdentityCleanableChannel = {
  channelID: string;
  name: string;
  displayName?: string;
  type: string;
  selfID?: string;
  ownedByPrevious: boolean;
  enablement: "enabled" | "disabled" | "undecided";
  cleanableReason: "unmatched" | "account_mismatch" | "type_mismatch";
  defaultChecked: boolean;
  contactsCount: number;
  groupsCount: number;
  membersCount: number;
  archivedCount: number;
  hasLocalAliasOrComment: boolean;
  automationsCount: number;
  webhooksCount: number;
  pendingOutboxCount: number;
  likelyReplacedBy?: {
    channelID: string;
    name: string;
    displayName?: string;
  };
};

export type MatchedReplacementChannel = {
  channelID: string;
  name: string;
  displayName?: string;
  type: string;
  selfID?: string;
  online: boolean;
  accountMatch?: "matched" | "unverifiable" | "account_mismatch" | "type_mismatch" | string;
};

export type RemoteProbeStatus = "ok" | "auth_failed" | "unreachable";

export type IdentityChangeCandidate = {
  previousMorningID: string;
  previousMorningName?: string;
  newMorningID: string;
  newMorningName: string;
  url: string;
  identityUnchanged?: boolean;
  keyValid: boolean;
  keyRestricted?: boolean;
  probeStatus: RemoteProbeStatus;
  previousStillConnected?: boolean;
  previousHasInbound?: boolean;
  matchedChannels: MatchedReplacementChannel[];
  cleanableChannels: RemoteIdentityCleanableChannel[];
};

export type RemoteIdentityGuardState = "replacing" | "replaced" | null;

type RemoteGuardStore = {
  states: Map<string, Exclude<RemoteIdentityGuardState, null>>;
  listeners: Set<() => void>;
};

const remoteGuardStores = new WeakMap<QueryClient, RemoteGuardStore>();

function getRemoteGuardStore(queryClient: QueryClient): RemoteGuardStore {
  let store = remoteGuardStores.get(queryClient);
  if (!store) {
    store = { states: new Map(), listeners: new Set() };
    remoteGuardStores.set(queryClient, store);
  }
  return store;
}

function emitRemoteGuardStore(store: RemoteGuardStore): void {
  for (const listener of store.listeners) listener();
}

export function markRemoteReplacing(queryClient: QueryClient, remoteID: string): void {
  if (!remoteID) return;
  const store = getRemoteGuardStore(queryClient);
  if (store.states.get(remoteID) === "replaced") return;
  if (store.states.get(remoteID) === "replacing") return;
  store.states.set(remoteID, "replacing");
  emitRemoteGuardStore(store);
}

export function markRemoteReplaced(queryClient: QueryClient, remoteID: string): void {
  if (!remoteID) return;
  const store = getRemoteGuardStore(queryClient);
  if (store.states.get(remoteID) === "replaced") return;
  store.states.set(remoteID, "replaced");
  emitRemoteGuardStore(store);
}

export function clearRemoteGuard(queryClient: QueryClient, remoteID: string): void {
  if (!remoteID) return;
  const store = getRemoteGuardStore(queryClient);
  if (!store.states.has(remoteID)) return;
  store.states.delete(remoteID);
  emitRemoteGuardStore(store);
}

export function getRemoteGuardState(queryClient: QueryClient, remoteID: string): RemoteIdentityGuardState {
  if (!remoteID) return null;
  return getRemoteGuardStore(queryClient).states.get(remoteID) ?? null;
}

export function isRemoteGuarded(queryClient: QueryClient, remoteID: string): boolean {
  return getRemoteGuardState(queryClient, remoteID) !== null;
}

export function useRemoteGuard(remoteID: string): RemoteIdentityGuardState {
  const queryClient = useQueryClient();
  const store = getRemoteGuardStore(queryClient);
  return useSyncExternalStore(
    (listener) => {
      store.listeners.add(listener);
      return () => {
        store.listeners.delete(listener);
      };
    },
    () => (remoteID ? store.states.get(remoteID) ?? null : null),
    () => null,
  );
}

export type LastRemovedReceipt = {
  deviceID: string;
  deviceName: string;
  url?: string;
  archivedCount: number;
  mode: "standard" | "deep";
  removedAt: number;
};

export const remoteKeys = {
  list: () => ["admin", "remotes"] as const,
  detail: (ref: string) => ["admin", "remote", ref] as const,
  channels: (ref: string) => ["admin", "remote-channels", ref] as const,
  claims: (status = "pending") => ["admin", "channel-claims", status] as const,
  removalPreview: (ref: string) => ["admin", "remote-removal-preview", ref] as const,
};

export function remotesListQuery() {
  return queryOptions({
    queryKey: remoteKeys.list(),
    queryFn: () => unwrap<RemotesResponse>(client.GET("/api/v1/remotes")),
  });
}

function retryUnlessNotFound(failureCount: number, error: unknown): boolean {
  if (error instanceof ApiError && error.status === 404) return false;
  return failureCount < 2;
}

export function remoteDetailQuery(ref: string) {
  return queryOptions({
    queryKey: remoteKeys.detail(ref),
    queryFn: () => unwrap<RemoteDevice>(client.GET("/api/v1/remotes/{ref}", { params: { path: { ref } } })),
    retry: retryUnlessNotFound,
  });
}

export function remoteChannelsQuery(ref: string) {
  return queryOptions({
    queryKey: remoteKeys.channels(ref),
    queryFn: () => unwrap<RemoteChannelsResponse>(client.GET("/api/v1/remotes/{ref}/channels", { params: { path: { ref } } })),
    retry: retryUnlessNotFound,
  });
}

export function channelClaimsQuery(status = "pending") {
  return queryOptions({
    queryKey: remoteKeys.claims(status),
    queryFn: () =>
      unwrap<ChannelOwnershipClaimsResponse>(
        client.GET("/api/v1/channel-claims", { params: { query: { status } } }),
      ),
  });
}

export function remoteRemovalPreviewQuery(ref: string) {
  return queryOptions({
    queryKey: remoteKeys.removalPreview(ref),
    queryFn: () =>
      unwrap<RemoteRemovalPreview>(
        client.GET("/api/v1/remotes/{ref}/removal-preview", { params: { path: { ref } } }),
      ),
    retry: retryUnlessNotFound,
    staleTime: 0,
    gcTime: 0,
  });
}

export function remoteDisplayName(device: Pick<RemoteDevice, "name" | "alias" | "id">): string {
  return device.alias?.trim() || device.name?.trim() || device.id;
}

export function remoteHost(url?: string): string {
  if (!url) return "";
  try {
    return new URL(url).host;
  } catch {
    return url;
  }
}

export type RemoteVisualStatus =
  | "pending_claims"
  | "needs_attention"
  | "disconnected"
  | "connected"
  | "connecting"
  | "offline";

export function isRemoteIdentityChanged(
  device: Pick<RemoteDevice, "outboundConnected" | "lastErrorCode">,
): boolean {
  return !device.outboundConnected && device.lastErrorCode === "link.identity_changed";
}

export function remoteVisualStatus(device: RemoteDevice): RemoteVisualStatus {
  if (isRemoteIdentityChanged(device)) return "needs_attention";
  if ((device.pendingClaimsCount ?? 0) > 0) return "pending_claims";
  if (device.url && !device.outboundConnected && !device.outboundPaused && (!device.enabled || Boolean(device.lastError))) {
    return "needs_attention";
  }
  if ((device.outboundPaused || device.inboundPaused) && !device.outboundConnected && !device.inboundConnected) {
    return "disconnected";
  }
  if (device.outboundConnected || device.inboundConnected) return "connected";
  if (device.url && device.enabled) return "connecting";
  return "offline";
}

export function isRemoteConnected(device: RemoteDevice): boolean {
  return Boolean(device.outboundConnected || device.inboundConnected);
}

export function isRemotePaused(device: RemoteDevice): boolean {
  return Boolean(device.outboundPaused || device.inboundPaused);
}

export function isLocalRestoreClaim(claim: ChannelOwnershipClaim, localMorningID?: string): boolean {
  if (claim.status && claim.status !== "pending") return false;
  if (claim.kind === "moved_to_local") return true;
  if (localMorningID && (claim.incomingMorningID === localMorningID || claim.incomingPeerDeviceID === localMorningID)) {
    return true;
  }
  if (
    !claim.incomingPeerDeviceID
    && (claim.kind === "account_mismatch" || claim.kind === "type_mismatch" || claim.kind === "both_online" || claim.kind === "replacement")
  ) {
    return true;
  }
  return false;
}

export function claimTargetRemoteID(claim: ChannelOwnershipClaim, localMorningID?: string): string {
  if (isLocalRestoreClaim(claim, localMorningID)) return "";
  const candidates = [claim.incomingPeerDeviceID, claim.incomingMorningID, claim.currentMorningID];
  for (const id of candidates) {
    if (id && id !== localMorningID) return id;
  }
  return "";
}

export type SharedToPeerSummary = {
  count: number;
  waitingCount: number;
  allChannels: boolean;
  waitingPeerAllow: boolean;
};

/** sharedToPeerSummary merges active inbound API key channel grants with outbound shares while keeping unapproved outbound shares separate. */
export function sharedToPeerSummary(device: RemoteDevice, inboundKey?: APIKey): SharedToPeerSummary {
  const outboundIDs = new Set(
    (device.sharedChannelPermissions ?? []).map((p) => p.channelID).filter(Boolean),
  );
  const inboundActive = Boolean(inboundKey && inboundKey.status === 1);
  const allChannels = Boolean(inboundActive && (inboundKey!.admin || inboundKey!.allChannels));
  const inboundIDs = new Set(
    inboundActive ? (inboundKey!.channelPermissions ?? []).map((p) => p.channelID).filter(Boolean) : [],
  );
  const outboundApproved = device.peerAcceptsShares !== false;
  const activeIDs = new Set<string>([...inboundIDs, ...(outboundApproved ? outboundIDs : [])]);
  const waitingIDs = outboundApproved
    ? []
    : [...outboundIDs].filter((id) => !allChannels && !inboundIDs.has(id));
  return {
    count: activeIDs.size,
    waitingCount: waitingIDs.length,
    allChannels,
    waitingPeerAllow: waitingIDs.length > 0,
  };
}

export function pendingAttentionDevicesCount(remotes: RemoteDevice[] | undefined): number {
  if (!remotes) return 0;
  return remotes.filter(
    (item) =>
      !item.local
      && ((item.pendingClaimsCount ?? 0) > 0 || (item.pendingShareRequest?.count ?? 0) > 0 || isRemoteIdentityChanged(item)),
  ).length;
}

export type GatewayCheckState = "disabled" | "local_only" | "locked_local" | "missing_external_url" | "ready";

function isLoopbackOrigin(raw?: string): boolean {
  if (!raw) return true;
  try {
    const host = new URL(raw).hostname.toLowerCase();
    return host === "localhost" || host === "127.0.0.1" || host === "::1" || host === "[::1]" || host === "0.0.0.0";
  } catch {
    return false;
  }
}

function isContainerBridgeOrigin(raw?: string): boolean {
  if (!raw) return false;
  try {
    const host = new URL(raw).hostname.toLowerCase();
    const parts = host.split(".").map((n) => Number(n));
    if (parts.length === 4 && parts.every((n) => Number.isInteger(n) && n >= 0 && n <= 255)) {
      if (parts[0] === 172 && parts[1] >= 16 && parts[1] <= 31) return true;
    }
    return false;
  } catch {
    return false;
  }
}

export function gatewayReachableAddresses(sharing?: Schemas["http.LANSharingResp"]): string[] {
  if (!sharing || !sharing.httpEnabled || !sharing.enabled) return [];
  const urls: string[] = [];
  if (sharing.publicURL && !isLoopbackOrigin(sharing.publicURL)) {
    urls.push(sharing.publicURL);
  }
  for (const lan of sharing.lanURLs ?? []) {
    if (lan && !isLoopbackOrigin(lan) && !urls.includes(lan)) urls.push(lan);
  }
  return urls;
}

export function gatewayCheckState(sharing?: Schemas["http.LANSharingResp"]): GatewayCheckState {
  if (!sharing) return "disabled";
  if (!sharing.httpEnabled) {
    return sharing.readOnly ? "locked_local" : "disabled";
  }
  if (!sharing.enabled) {
    return sharing.readOnly ? "locked_local" : "local_only";
  }
  const reachable = gatewayReachableAddresses(sharing);
  if (reachable.length === 0) {
    return "missing_external_url";
  }
  if (sharing.publicURLExplicit === false && !sharing.canToggleHTTP && (sharing.readOnly || isContainerBridgeOrigin(reachable[0]))) {
    return "missing_external_url";
  }
  return "ready";
}

function parseCleanableChannel(item: unknown): RemoteIdentityCleanableChannel | undefined {
  if (!isPlainObject(item) || typeof item.channelID !== "string" || !item.channelID) return undefined;
  const enablement =
    item.enablement === "disabled" || item.enablement === "undecided" ? item.enablement : "enabled";
  const cleanableReason =
    item.cleanableReason === "account_mismatch" || item.cleanableReason === "type_mismatch"
      ? item.cleanableReason
      : "unmatched";
  const rawReplaced = isPlainObject(item.likelyReplacedBy) && typeof item.likelyReplacedBy.channelID === "string" && item.likelyReplacedBy.channelID
    ? {
        channelID: item.likelyReplacedBy.channelID,
        name: typeof item.likelyReplacedBy.name === "string" ? item.likelyReplacedBy.name : item.likelyReplacedBy.channelID,
        displayName: typeof item.likelyReplacedBy.displayName === "string" ? item.likelyReplacedBy.displayName : undefined,
      }
    : undefined;
  return {
    channelID: item.channelID,
    name: typeof item.name === "string" ? item.name : item.channelID,
    displayName: typeof item.displayName === "string" ? item.displayName : undefined,
    type: typeof item.type === "string" ? item.type : "",
    selfID: typeof item.selfID === "string" ? item.selfID : undefined,
    ownedByPrevious: Boolean(item.ownedByPrevious),
    enablement,
    cleanableReason,
    defaultChecked: Boolean(item.defaultChecked),
    contactsCount: typeof item.contactsCount === "number" ? item.contactsCount : 0,
    groupsCount: typeof item.groupsCount === "number" ? item.groupsCount : 0,
    membersCount: typeof item.membersCount === "number" ? item.membersCount : 0,
    archivedCount: typeof item.archivedCount === "number" ? item.archivedCount : 0,
    hasLocalAliasOrComment: Boolean(item.hasLocalAliasOrComment),
    automationsCount: typeof item.automationsCount === "number" ? item.automationsCount : 0,
    webhooksCount: typeof item.webhooksCount === "number" ? item.webhooksCount : 0,
    pendingOutboxCount: typeof item.pendingOutboxCount === "number" ? item.pendingOutboxCount : 0,
    likelyReplacedBy: rawReplaced,
  };
}

export function normalizeIdentityCandidate(raw: unknown): IdentityChangeCandidate | undefined {
  if (!isPlainObject(raw)) return undefined;
  if (typeof raw.previousMorningID !== "string" || typeof raw.newMorningID !== "string") {
    return undefined;
  }
  const matchedRaw = Array.isArray(raw.matchedChannels) ? raw.matchedChannels : [];
  const matchedChannels: MatchedReplacementChannel[] = [];
  for (const item of matchedRaw) {
    if (!isPlainObject(item) || typeof item.channelID !== "string") continue;
    matchedChannels.push({
      channelID: item.channelID,
      name: typeof item.name === "string" ? item.name : item.channelID,
      displayName: typeof item.displayName === "string" ? item.displayName : undefined,
      type: typeof item.type === "string" ? item.type : "",
      selfID: typeof item.selfID === "string" ? item.selfID : undefined,
      online: Boolean(item.online),
      accountMatch: typeof item.accountMatch === "string" ? item.accountMatch : undefined,
    });
  }
  const cleanableRaw = Array.isArray(raw.cleanableChannels) ? raw.cleanableChannels : [];
  const cleanableChannels: RemoteIdentityCleanableChannel[] = [];
  for (const item of cleanableRaw) {
    const parsed = parseCleanableChannel(item);
    if (parsed) cleanableChannels.push(parsed);
  }
  const probeStatus: RemoteProbeStatus =
    raw.probeStatus === "auth_failed" || raw.probeStatus === "unreachable" || raw.probeStatus === "ok"
      ? raw.probeStatus
      : "ok";
  const keyValid = typeof raw.keyValid === "boolean" ? raw.keyValid : probeStatus !== "auth_failed";
  return {
    previousMorningID: raw.previousMorningID,
    previousMorningName: typeof raw.previousMorningName === "string" ? raw.previousMorningName : undefined,
    newMorningID: raw.newMorningID,
    newMorningName: typeof raw.newMorningName === "string" ? raw.newMorningName : raw.newMorningID,
    url: typeof raw.url === "string" ? raw.url : "",
    identityUnchanged: Boolean(raw.identityUnchanged),
    keyValid,
    keyRestricted: Boolean(raw.keyRestricted),
    probeStatus,
    previousStillConnected: Boolean(raw.previousStillConnected),
    previousHasInbound: Boolean(raw.previousHasInbound),
    matchedChannels,
    cleanableChannels,
  };
}

export async function previewRemoteReplace(
  ref: string,
  body?: { url?: string; key?: string },
): Promise<IdentityChangeCandidate> {
  const data = await unwrap<Schemas["http.RemoteIdentityCandidateResp"]>(
    client.POST("/api/v1/remotes/{ref}/replace-preview", {
      params: { path: { ref } },
      body: body ?? {},
    }),
  );
  const candidate = normalizeIdentityCandidate(data);
  if (!candidate) {
    throw new Error("Invalid replace preview response");
  }
  return candidate;
}

export function extractIdentityCandidate(error: unknown): IdentityChangeCandidate | undefined {
  if (!(error instanceof ApiError) || error.status !== 409 || !isPlainObject(error.data)) {
    return undefined;
  }
  return normalizeIdentityCandidate(error.data.candidate);
}

export type DuplicateRemoteErrorInfo = {
  remoteID: string;
  remoteName?: string;
};

export function extractDuplicateRemote(error: unknown): DuplicateRemoteErrorInfo | undefined {
  if (!(error instanceof ApiError) || error.status !== 409) return undefined;
  if (isPlainObject(error.data) && typeof error.data.remoteID === "string" && error.data.remoteID) {
    return {
      remoteID: error.data.remoteID,
      remoteName: typeof error.data.remoteName === "string" ? error.data.remoteName : undefined,
    };
  }
  return undefined;
}

export type ProtocolMismatchErrorInfo = {
  localVersion: string;
  remoteVersion: string;
};

export function extractProtocolMismatch(error: unknown): ProtocolMismatchErrorInfo | undefined {
  if (!(error instanceof ApiError) || error.status !== 409) return undefined;
  if (
    isPlainObject(error.data)
    && typeof error.data.localVersion === "string"
    && typeof error.data.remoteVersion === "string"
  ) {
    return {
      localVersion: error.data.localVersion,
      remoteVersion: error.data.remoteVersion,
    };
  }
  return undefined;
}

export type ConnectErrorKind =
  | "identity_changed"
  | "duplicate"
  | "protocol_mismatch"
  | "self_link"
  | "peer_paused"
  | "auth_refused"
  | "unreachable"
  | "conflict"
  | "invalid_input"
  | "unknown";

export function classifyConnectError(error: unknown): ConnectErrorKind {
  if (!(error instanceof ApiError)) return "unknown";
  if (extractIdentityCandidate(error)) return "identity_changed";
  if (error.code === "link.duplicate" || extractDuplicateRemote(error)) return "duplicate";
  if (error.code === "link.protocol_mismatch" || extractProtocolMismatch(error)) return "protocol_mismatch";
  if (error.code === "link.self") return "self_link";
  if (error.status === 423 || error.code === "link.paused") return "peer_paused";
  if (error.status === 502 || error.status === 401 || error.status === 403) return "auth_refused";
  if (error.status === 503) return "unreachable";
  if (error.status === 409) return "conflict";
  if (error.status === 400) return "invalid_input";
  return "unknown";
}

export function isAgentSessionChannelType(type?: string): boolean {
  return type === "claude-code" || type === "codex" || type === "pi" || type === "antigravity" || type === "agent-session";
}

const removedReceiptKey = "morning:last-removed-remote";

export function readLastRemovedReceipt(): LastRemovedReceipt | undefined {
  try {
    const raw = sessionStorage.getItem(removedReceiptKey);
    if (!raw) return undefined;
    const parsed = JSON.parse(raw) as unknown;
    if (!isPlainObject(parsed) || typeof parsed.deviceName !== "string" || typeof parsed.deviceID !== "string") {
      return undefined;
    }
    return {
      deviceID: parsed.deviceID,
      deviceName: parsed.deviceName,
      url: typeof parsed.url === "string" ? parsed.url : undefined,
      archivedCount: typeof parsed.archivedCount === "number" ? parsed.archivedCount : 0,
      mode: parsed.mode === "deep" ? "deep" : "standard",
      removedAt: typeof parsed.removedAt === "number" ? parsed.removedAt : Date.now(),
    };
  } catch {
    return undefined;
  }
}

export function writeLastRemovedReceipt(receipt?: LastRemovedReceipt): void {
  try {
    if (!receipt) {
      sessionStorage.removeItem(removedReceiptKey);
      return;
    }
    sessionStorage.setItem(removedReceiptKey, JSON.stringify(receipt));
  } catch {
    return;
  }
}
