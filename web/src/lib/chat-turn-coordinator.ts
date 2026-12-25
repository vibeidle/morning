import { ApiError, errorMessage, type ChatStreamEvent, type Message, type Schemas } from "./api";
import type { StreamOutcome } from "./sse";
import { applyFrame, type Live } from "./turn";

export type ChatPermissionMode = Schemas["http.ChatConfigResp"]["permissionMode"];

/** DRAFT_QUEUE_PREFIX namespaces pre-session draft queues by blank-page scope (general vs per-Bot). */
export const DRAFT_QUEUE_PREFIX = "draft:";

/** draftQueueKey returns an isolated queue bucket key for an uncreated blank-page conversation. */
export function draftQueueKey(botID?: string): string {
  return botID ? `${DRAFT_QUEUE_PREFIX}bot:${botID}` : `${DRAFT_QUEUE_PREFIX}general`;
}

/** isDraftQueueKey reports whether a queue bucket key represents a pre-session draft scope. */
export function isDraftQueueKey(key: string): boolean {
  return key.startsWith(DRAFT_QUEUE_PREFIX);
}

export type ChatQueuedMessage = {
  id: string;
  sessionID: string;
  content: string;
  media?: Message["media"];
  permissionMode: ChatPermissionMode;
  retriedOnce?: boolean;
  state?: "queued" | "sending" | "failed";
  error?: string;
};

export type ChatQueueEditState = {
  id: string;
  draft: string;
};

export type ChatPendingMessage = {
  id: string;
  sessionID?: string;
  content: string;
  media?: Message["media"];
};

export type ChatStoppingTarget = {
  sessionID: string;
  messageID?: string;
  seq: number;
};

export type ChatSessionSummary = Schemas["http.ChatSessionResp"];

export type ChatTurnSnapshot = {
  readonly live: Live | undefined;
  readonly pending: ChatPendingMessage | undefined;
  readonly busy: boolean;
  readonly stoppingTarget: ChatStoppingTarget | undefined;
  readonly queue: readonly ChatQueuedMessage[];
  readonly queueEdits: Readonly<Record<string, ChatQueueEditState>>;
};

export type ChatTurnScopeState = {
  sessionID?: string;
  activeQueueKey: string;
  activeBotID: string;
  effectivePermissionMode?: ChatPermissionMode;
  canWrite: boolean;
  isBoundBotDisabled: boolean;
  hasBlockingDock: boolean;
  awaitingTurn: boolean;
  sessionQueriesReady: boolean;
  normalSendBlocked: boolean;
  serverRunning: boolean;
  runningTurnID?: string;
};

export type ChatTurnDraftState = {
  text: string;
  readyMedia: NonNullable<Message["media"]>;
  attachmentsCount: number;
  attachmentsLocked: boolean;
  attachmentsHasError: boolean;
};

export type ChatTurnTransport = {
  startStream: (
    contents: Schemas["http.ChatSendReq"]["contents"],
    onEvent: (event: ChatStreamEvent) => void,
    options?: { sessionID?: string; permissionMode?: ChatPermissionMode },
  ) => { signal: AbortSignal; result: Promise<StreamOutcome> };
  createBotSession: (botID: string) => Promise<ChatSessionSummary>;
  sendSteer: (body: Schemas["http.ChatSendReq"]) => Promise<unknown>;
  cancelSession: (sessionID: string) => Promise<Schemas["http.ChatCancelResp"] | undefined>;
};

export type ChatTurnReader = {
  getScope: () => ChatTurnScopeState;
  getDraft: () => ChatTurnDraftState;
  getSessionBotID?: (sessionID: string) => string | undefined;
  isBotDisabled?: (botID: string) => boolean;
};

export type ChatTurnEffects = {
  clearDraft: () => void;
  restoreDraft: (content: string, media: NonNullable<Message["media"]>) => void;
  scrollToLatest: () => void;
  navigateToSession: (sessionID: string) => void;
  saveMessage: (sessionID: string, message: Message, acceptance?: boolean) => void;
  patchWorkspaceRunning: (sessionID: string, running: boolean) => void;
  refreshWorkspace: (sessionID: string) => void;
  onBotSessionCreated: (botID: string, session: ChatSessionSummary, content: string, stillActiveScope: boolean) => void;
  onGeneralSessionCreated: (session: ChatSessionSummary) => void;
  onStreamSettled: (sessionID: string, outcomeFinished: boolean) => Promise<void> | void;
  invalidateBotDetail: (botID: string) => void;
  invalidateAfterCancel: (sessionID: string) => void;
  notifyError: (message: string) => void;
  notifyConnectionInterrupted: () => void;
  sendInterruptedText: () => string;
  onScopeSwitch?: () => void;
};

export type ChatTurnCoordinatorPorts = {
  transport: ChatTurnTransport;
  reader: ChatTurnReader;
  effects: ChatTurnEffects;
};

export type ChatSubmitPayload = {
  content: string;
  media?: NonNullable<Message["media"]>;
  permissionMode: ChatPermissionMode;
  targetSessionID?: string;
  queueItemID?: string;
  retriedOnce?: boolean;
};

export type ChatEnqueuePayload = {
  sessionID?: string;
  content: string;
  media?: NonNullable<Message["media"]>;
  permissionMode?: ChatPermissionMode;
};

export type ChatSteerPayload = {
  content: string;
  media?: NonNullable<Message["media"]>;
  permissionMode: ChatPermissionMode;
  retriedOnce?: boolean;
  queueItemID?: string;
  sessionID?: string;
};

export type ChatStreamReconcileContext = {
  sessionID?: string;
  pendingID?: string;
  queueItemID?: string;
  content?: string;
  media?: NonNullable<Message["media"]>;
};

export type ChatStreamReconcileResult = {
  sessionID?: string;
  sentConfirmed: boolean;
  errorText?: string;
};

type RecoverFailedSendParams = {
  targetSessionID?: string;
  fallbackBucketKey?: string;
  content: string;
  media: NonNullable<Message["media"]>;
  permissionMode: ChatPermissionMode;
  errorText: string;
  queueItemID?: string;
  allowEditorRestore: boolean;
  retriedOnce?: boolean;
};

const EMPTY_SNAPSHOT: ChatTurnSnapshot = {
  live: undefined,
  pending: undefined,
  busy: false,
  stoppingTarget: undefined,
  queue: [],
  queueEdits: {},
};

/** selectStopping reports whether the active turn in sessionID has a matching stop request. */
export function selectStopping(
  snapshot: ChatTurnSnapshot,
  sessionID: string | undefined,
  isRunning: boolean,
  runningTurnID?: string,
): boolean {
  const target = snapshot.stoppingTarget;
  if (!sessionID || !isRunning || target?.sessionID !== sessionID) return false;
  const currentRunningID = runningTurnID ?? snapshot.live?.messageID;
  return !target.messageID || !currentRunningID || target.messageID === currentRunningID;
}

/**
 * ChatTurnCoordinator owns turn delivery, per-scope queue and inline edits, 409 steer silent single retry,
 * blank-page Bot/General session bootstrap, and turn-scoped stopping convergence without framework coupling.
 */
export class ChatTurnCoordinator {
  private readonly getPorts: () => ChatTurnCoordinatorPorts;
  private snapshot: ChatTurnSnapshot = EMPTY_SNAPSHOT;
  private readonly listeners = new Set<() => void>();
  private queueSeq = 0;
  private pendingSeq = 0;
  private cancelSeq = 0;
  private botCreateSeq = 0;
  private dequeuing = false;

  constructor(ports: ChatTurnCoordinatorPorts | (() => ChatTurnCoordinatorPorts)) {
    this.getPorts = typeof ports === "function" ? ports : () => ports;
  }

  getSnapshot = (): ChatTurnSnapshot => this.snapshot;

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  isStopping(sessionID: string | undefined, isRunning: boolean, runningTurnID?: string): boolean {
    return selectStopping(this.snapshot, sessionID, isRunning, runningTurnID);
  }

  async submit(payload?: ChatSubmitPayload): Promise<void> {
    if (!payload) {
      const { reader, effects } = this.ports();
      const scope = reader.getScope();
      const draft = reader.getDraft();
      const input = draft.text.trim();
      const attachments = draft.readyMedia;
      const isRunning = this.snapshot.busy || scope.serverRunning;
      if (
        scope.normalSendBlocked ||
        !scope.effectivePermissionMode ||
        (!input && !attachments.length) ||
        isRunning ||
        draft.attachmentsLocked ||
        draft.attachmentsHasError
      ) {
        return;
      }
      effects.clearDraft();
      await this.submitPayload({
        content: input,
        media: attachments,
        permissionMode: scope.effectivePermissionMode,
        targetSessionID: scope.sessionID,
      });
      return;
    }
    await this.submitPayload({
      content: payload.content,
      media: payload.media ?? [],
      permissionMode: payload.permissionMode,
      targetSessionID: payload.targetSessionID,
      queueItemID: payload.queueItemID,
      retriedOnce: payload.retriedOnce,
    });
  }

  enqueue(payload?: ChatEnqueuePayload): ChatQueuedMessage | undefined {
    const { reader, effects } = this.ports();
    const scope = reader.getScope();
    if (!payload) {
      const draft = reader.getDraft();
      const input = draft.text.trim();
      const attachments = draft.readyMedia;
      if (
        !scope.canWrite ||
        !scope.effectivePermissionMode ||
        !scope.sessionID ||
        scope.hasBlockingDock ||
        (!input && !attachments.length) ||
        draft.attachmentsLocked ||
        draft.attachmentsHasError
      ) {
        return undefined;
      }
      effects.clearDraft();
      return this.appendQueuedItem({
        sessionID: scope.sessionID,
        content: input,
        media: attachments,
        permissionMode: scope.effectivePermissionMode,
      });
    }
    const sessionID = payload.sessionID ?? scope.sessionID;
    const permissionMode = payload.permissionMode ?? scope.effectivePermissionMode;
    const input = payload.content.trim();
    const attachments = payload.media ?? [];
    if (!sessionID || !permissionMode || (!input && !attachments.length)) {
      return undefined;
    }
    return this.appendQueuedItem({
      sessionID,
      content: input,
      media: attachments,
      permissionMode,
    });
  }

  async steer(payload?: ChatSteerPayload): Promise<void> {
    if (!payload) {
      const { reader, effects } = this.ports();
      const scope = reader.getScope();
      const draft = reader.getDraft();
      const input = draft.text.trim();
      const attachments = draft.readyMedia;
      const isRunning = this.snapshot.busy || scope.serverRunning;
      if (
        !scope.canWrite ||
        !scope.effectivePermissionMode ||
        scope.hasBlockingDock ||
        this.isStopping(scope.sessionID, isRunning, scope.runningTurnID) ||
        (!input && !attachments.length) ||
        !scope.sessionID ||
        draft.attachmentsLocked ||
        draft.attachmentsHasError
      ) {
        return;
      }
      effects.clearDraft();
      await this.steerPayload({
        content: input,
        media: attachments,
        permissionMode: scope.effectivePermissionMode,
      });
      return;
    }
    await this.steerPayload({
      content: payload.content,
      media: payload.media ?? [],
      permissionMode: payload.permissionMode,
      retriedOnce: payload.retriedOnce,
      queueItemID: payload.queueItemID,
      sessionID: payload.sessionID,
    });
  }

  async steerQueued(id: string): Promise<void> {
    const scope = this.ports().reader.getScope();
    const isRunning = this.snapshot.busy || scope.serverRunning;
    if (
      !scope.canWrite ||
      this.isStopping(scope.sessionID, isRunning, scope.runningTurnID) ||
      scope.awaitingTurn ||
      scope.hasBlockingDock ||
      !scope.sessionQueriesReady
    ) {
      return;
    }
    if (isRunning && !scope.sessionID) return;
    const target = this.snapshot.queue.find((item) => item.id === id && item.sessionID === scope.activeQueueKey);
    if (!target || target.state === "sending") return;
    if (isDraftQueueKey(target.sessionID) && !scope.sessionID) return;
    if (isRunning) {
      await this.steerPayload({
        content: target.content,
        media: target.media ?? [],
        permissionMode: target.permissionMode,
        retriedOnce: target.retriedOnce,
        queueItemID: target.id,
      });
    } else {
      await this.submitPayload({
        content: target.content,
        media: target.media ?? [],
        permissionMode: target.permissionMode,
        targetSessionID: scope.sessionID,
        queueItemID: target.id,
        retriedOnce: target.retriedOnce,
      });
    }
  }

  async cancel(): Promise<void> {
    const scope = this.ports().reader.getScope();
    const sessionID = scope.sessionID;
    const isRunning = this.snapshot.busy || scope.serverRunning;
    if (!sessionID || this.isStopping(sessionID, isRunning, scope.runningTurnID)) return;
    const targetMessageID = scope.runningTurnID ?? this.snapshot.live?.messageID;
    const seq = ++this.cancelSeq;
    this.setState((prev) => ({
      ...prev,
      stoppingTarget: { sessionID, messageID: targetMessageID, seq },
    }));
    try {
      const res = await this.ports().transport.cancelSession(sessionID);
      if (!res?.canceled) {
        this.setState((prev) => (prev.stoppingTarget?.seq === seq ? { ...prev, stoppingTarget: undefined } : prev));
      }
      this.ports().effects.invalidateAfterCancel(sessionID);
    } catch (e) {
      this.setState((prev) => (prev.stoppingTarget?.seq === seq ? { ...prev, stoppingTarget: undefined } : prev));
      this.ports().effects.notifyError(errorMessage(e));
    }
  }

  startEditQueued(id: string, initialDraft: string, bucketKey?: string): void {
    const key = bucketKey ?? this.ports().reader.getScope().activeQueueKey;
    this.setState((prev) => ({
      ...prev,
      queueEdits: { ...prev.queueEdits, [key]: { id, draft: initialDraft } },
    }));
  }

  changeEditQueuedDraft(draft: string, bucketKey?: string): void {
    const key = bucketKey ?? this.ports().reader.getScope().activeQueueKey;
    this.setState((prev) => {
      const current = prev.queueEdits[key];
      if (!current) return prev;
      return {
        ...prev,
        queueEdits: { ...prev.queueEdits, [key]: { ...current, draft } },
      };
    });
  }

  cancelEditQueued(bucketKey?: string): void {
    const key = bucketKey ?? this.ports().reader.getScope().activeQueueKey;
    this.setState((prev) => {
      if (!(key in prev.queueEdits)) return prev;
      const copy = { ...prev.queueEdits };
      delete copy[key];
      return { ...prev, queueEdits: copy };
    });
  }

  editQueued(id: string, nextContent: string, bucketKey?: string): void {
    const key = bucketKey ?? this.ports().reader.getScope().activeQueueKey;
    this.setState((prev) => {
      const queue = prev.queue.map((item) => (item.id === id ? { ...item, content: nextContent } : item));
      let queueEdits = prev.queueEdits;
      if (prev.queueEdits[key]?.id === id) {
        const copy = { ...prev.queueEdits };
        delete copy[key];
        queueEdits = copy;
      }
      return { ...prev, queue, queueEdits };
    });
  }

  removeQueued(id: string, bucketKey?: string): void {
    const key = bucketKey ?? this.ports().reader.getScope().activeQueueKey;
    this.setState((prev) => {
      const queue = prev.queue.filter((item) => item.id !== id);
      let queueEdits = prev.queueEdits;
      if (prev.queueEdits[key]?.id === id) {
        const copy = { ...prev.queueEdits };
        delete copy[key];
        queueEdits = copy;
      }
      return { ...prev, queue, queueEdits };
    });
  }

  reconcileStreamEvent(event: ChatStreamEvent, context?: ChatStreamReconcileContext): ChatStreamReconcileResult {
    let current = context?.sessionID;
    let sentConfirmed = false;
    let errorText: string | undefined;
    const attachments = context?.media ?? [];
    const { effects } = this.ports();

    switch (event.type) {
      case "sent": {
        sentConfirmed = true;
        if (context?.queueItemID) {
          const qid = context.queueItemID;
          this.setState((prev) => ({
            ...prev,
            queue: prev.queue.filter((item) => item.id !== qid),
          }));
        }
        const session = event.messages?.[0]?.sessionID ?? event.data?.sessionID;
        if (!current && session) {
          current = session;
          if (context?.pendingID) {
            const pid = context.pendingID;
            this.setState((prev) =>
              prev.pending?.id === pid ? { ...prev, pending: { ...prev.pending, sessionID: session } } : prev,
            );
          }
          const message = event.messages?.[0];
          effects.onGeneralSessionCreated({
            id: session,
            name: message?.sessionName ?? "",
            contactID: "",
            groupID: "",
            lastMessageTime: message?.time,
            content: message?.content ?? context?.content ?? "",
            running: true,
          });
          effects.navigateToSession(session);
        }
        if (current) {
          effects.refreshWorkspace(current);
        }
        if (current && event.messages) {
          for (const m of event.messages) {
            if (m.id) {
              const saved: Message = {
                ...m,
                id: m.id,
                sessionID: m.sessionID ?? current,
                type: m.type ?? "text",
                isSelf: true,
                media: m.media?.length ? m.media : attachments,
              };
              this.saveAndClearSelfPending(current, saved, true);
            }
          }
        }
        break;
      }
      case "submessage":
      case "submessage.delta":
        this.setState((prev) => {
          const nextLive = applyFrame(prev.live, event);
          return nextLive === prev.live ? prev : { ...prev, live: nextLive };
        });
        break;
      case "message":
        if (event.message && current) {
          this.saveAndClearSelfPending(current, event.message, false);
          if (event.message.isSelf === false && event.message.senderID !== "system" && event.message.status) {
            const nextRunning = event.message.status === "running";
            effects.patchWorkspaceRunning(current, nextRunning);
            if (!nextRunning) {
              const session = current;
              const messageID = event.message.id;
              this.setState((prev) =>
                prev.stoppingTarget &&
                prev.stoppingTarget.sessionID === session &&
                (!prev.stoppingTarget.messageID || prev.stoppingTarget.messageID === messageID)
                  ? { ...prev, stoppingTarget: undefined }
                  : prev,
              );
            }
          }
          if (event.message.isSelf === false && event.message.status === "running" && event.message.id) {
            const mid = event.message.id;
            this.setState((prev) =>
              prev.live && prev.live.messageID === mid
                ? prev
                : { ...prev, live: { messageID: mid, text: "", reasoning: "", blocks: [] } },
            );
          }
        }
        break;
      case "error":
        if (event.text) errorText = event.text;
        break;
    }

    return { sessionID: current, sentConfirmed, errorText };
  }

  reconcileWSMessage(eventType: "message.created" | "message.updated", data: Message | undefined): void {
    const sessionID = this.ports().reader.getScope().sessionID;
    if (!sessionID || data?.sessionID !== sessionID || !data.id) return;
    if (data.isSelf) {
      this.setState((prev) => (prev.pending?.sessionID === sessionID ? { ...prev, pending: undefined } : prev));
    }
    if (data.isSelf === false && data.status && data.senderID !== "system") {
      this.ports().effects.patchWorkspaceRunning(sessionID, data.status === "running");
      if (data.status !== "running") {
        this.setState((prev) =>
          prev.stoppingTarget?.sessionID === sessionID &&
          (!prev.stoppingTarget.messageID || prev.stoppingTarget.messageID === data.id)
            ? { ...prev, stoppingTarget: undefined }
            : prev,
        );
      } else if (eventType === "message.created") {
        this.setState((prev) =>
          prev.stoppingTarget?.sessionID === sessionID &&
          (prev.stoppingTarget.messageID ? prev.stoppingTarget.messageID !== data.id : !prev.busy)
            ? { ...prev, stoppingTarget: undefined }
            : prev,
        );
      }
    }
  }

  reconcileIdle(sessionID?: string, isRunning?: boolean): void {
    const scope = sessionID === undefined || isRunning === undefined ? this.ports().reader.getScope() : undefined;
    const effectiveSessionID = sessionID ?? scope?.sessionID;
    const effectiveRunning = isRunning ?? (this.snapshot.busy || Boolean(scope?.serverRunning));
    if (effectiveSessionID && this.snapshot.stoppingTarget?.sessionID === effectiveSessionID && !effectiveRunning) {
      this.setState((prev) =>
        prev.stoppingTarget?.sessionID === effectiveSessionID ? { ...prev, stoppingTarget: undefined } : prev,
      );
    }
  }

  onScopeSwitch(): void {
    this.ports().effects.onScopeSwitch?.();
    this.setState((prev) => {
      if (!prev.live && !prev.pending && !prev.busy && !prev.stoppingTarget) return prev;
      return {
        ...prev,
        live: undefined,
        pending: undefined,
        busy: false,
        stoppingTarget: undefined,
      };
    });
  }

  dequeueIfReady(): Promise<void> | undefined {
    if (this.dequeuing || this.snapshot.queue.length === 0) return undefined;
    const scope = this.ports().reader.getScope();
    const sessionID = scope.sessionID;
    if (!sessionID || isDraftQueueKey(sessionID)) return undefined;
    const activeEdit = this.snapshot.queueEdits[scope.activeQueueKey];
    const hasControlledEdit = Boolean(
      activeEdit && this.snapshot.queue.some((item) => item.sessionID === scope.activeQueueKey && item.id === activeEdit.id),
    );
    const isRunning = this.snapshot.busy || scope.serverRunning;
    const enabled =
      scope.sessionQueriesReady &&
      scope.canWrite &&
      !isRunning &&
      !scope.awaitingTurn &&
      !scope.hasBlockingDock &&
      !hasControlledEdit;
    if (!enabled) return undefined;
    if (this.snapshot.queue.some((item) => item.sessionID === sessionID && item.state === "sending")) {
      return undefined;
    }
    const head = this.snapshot.queue.find(
      (item) => item.sessionID === sessionID && (item.state ?? "queued") === "queued",
    );
    if (!head) return undefined;
    this.dequeuing = true;
    return this.submitPayload({
      content: head.content,
      media: head.media ?? [],
      permissionMode: head.permissionMode,
      targetSessionID: head.sessionID,
      queueItemID: head.id,
      retriedOnce: head.retriedOnce,
    }).finally(() => {
      this.dequeuing = false;
    });
  }

  private ports(): ChatTurnCoordinatorPorts {
    return this.getPorts();
  }

  private setState(updater: (prev: ChatTurnSnapshot) => ChatTurnSnapshot): void {
    const next = updater(this.snapshot);
    if (next === this.snapshot) return;
    if (
      next.live === this.snapshot.live &&
      next.pending === this.snapshot.pending &&
      next.busy === this.snapshot.busy &&
      next.stoppingTarget === this.snapshot.stoppingTarget &&
      next.queue === this.snapshot.queue &&
      next.queueEdits === this.snapshot.queueEdits
    ) {
      return;
    }
    this.snapshot = next;
    for (const listener of this.listeners) {
      listener();
    }
  }

  private appendQueuedItem({
    sessionID,
    content,
    media,
    permissionMode,
  }: {
    sessionID: string;
    content: string;
    media: NonNullable<Message["media"]>;
    permissionMode: ChatPermissionMode;
  }): ChatQueuedMessage {
    const item: ChatQueuedMessage = {
      id: `q_${++this.queueSeq}`,
      sessionID,
      content,
      media: media.length ? media : undefined,
      permissionMode,
      state: "queued",
    };
    this.setState((prev) => ({
      ...prev,
      queue: [...prev.queue, item],
    }));
    return item;
  }

  private saveAndClearSelfPending(sessionID: string, message: Message, acceptance: boolean): void {
    this.ports().effects.saveMessage(sessionID, message, acceptance);
    if (message.isSelf) {
      this.setState((prev) =>
        prev.pending && (!prev.pending.sessionID || prev.pending.sessionID === sessionID)
          ? { ...prev, pending: undefined }
          : prev,
      );
    }
  }

  private recoverFailedSend({
    targetSessionID,
    fallbackBucketKey,
    content,
    media,
    permissionMode,
    errorText,
    queueItemID,
    allowEditorRestore,
    retriedOnce,
  }: RecoverFailedSendParams): void {
    const bucketSessionID = targetSessionID ?? fallbackBucketKey ?? draftQueueKey();
    const { reader, effects } = this.ports();
    const scope = reader.getScope();
    const draft = reader.getDraft();
    const sameSession = scope.sessionID === targetSessionID && scope.activeQueueKey === bucketSessionID;
    const editorEmpty = !draft.text.trim() && draft.attachmentsCount === 0;
    const samePermission = scope.effectivePermissionMode === permissionMode;
    if (allowEditorRestore && sameSession && editorEmpty && samePermission) {
      if (queueItemID) {
        this.setState((prev) => ({
          ...prev,
          queue: prev.queue.filter((item) => item.id !== queueItemID),
        }));
      }
      effects.restoreDraft(content, media);
      return;
    }
    this.setState((prev) => {
      if (queueItemID && prev.queue.some((item) => item.id === queueItemID)) {
        return {
          ...prev,
          queue: prev.queue.map((item) =>
            item.id === queueItemID
              ? { ...item, sessionID: bucketSessionID, state: "failed", error: errorText }
              : item,
          ),
        };
      }
      const id = queueItemID ?? `q_${++this.queueSeq}`;
      return {
        ...prev,
        queue: [
          ...prev.queue,
          {
            id,
            sessionID: bucketSessionID,
            content,
            media: media.length ? media : undefined,
            permissionMode,
            retriedOnce,
            state: "failed",
            error: errorText,
          },
        ],
      };
    });
  }

  private async submitPayload({
    content: input,
    media: attachments,
    permissionMode,
    targetSessionID,
    queueItemID,
    retriedOnce = false,
  }: {
    content: string;
    media: NonNullable<Message["media"]>;
    permissionMode: ChatPermissionMode;
    targetSessionID?: string;
    queueItemID?: string;
    retriedOnce?: boolean;
  }): Promise<void> {
    const initialPorts = this.ports();
    const initialScope = initialPorts.reader.getScope();
    const originSessionID = targetSessionID ?? initialScope.sessionID;
    const launchDraftKey = originSessionID ? undefined : initialScope.activeQueueKey;
    const launchBotID = initialScope.activeBotID;
    const pendingID = `p_${++this.pendingSeq}`;
    let current = originSessionID;
    let sentConfirmed = false;
    let failedHandled = false;
    let streamError = "";

    this.setState((prev) => ({
      ...prev,
      queue: queueItemID
        ? prev.queue.map((item) => (item.id === queueItemID ? { ...item, state: "sending", error: undefined } : item))
        : prev.queue,
      stoppingTarget: prev.stoppingTarget?.sessionID === originSessionID ? undefined : prev.stoppingTarget,
      busy: true,
      pending: { id: pendingID, sessionID: originSessionID, content: input, media: attachments },
    }));
    initialPorts.effects.scrollToLatest();

    if (!current && launchBotID) {
      const myCreateSeq = ++this.botCreateSeq;
      try {
        const created = await this.ports().transport.createBotSession(launchBotID);
        current = created.id;
        const latestPorts = this.ports();
        const stillActiveScope =
          latestPorts.reader.getScope().activeQueueKey === launchDraftKey && this.botCreateSeq === myCreateSeq;
        latestPorts.effects.onBotSessionCreated(launchBotID, created, input, stillActiveScope);
        if (!stillActiveScope) {
          this.recoverFailedSend({
            targetSessionID: created.id,
            content: input,
            media: attachments,
            permissionMode,
            errorText: latestPorts.effects.sendInterruptedText(),
            queueItemID,
            allowEditorRestore: false,
            retriedOnce,
          });
          return;
        }
        this.setState((prev) =>
          prev.pending?.id === pendingID ? { ...prev, pending: { ...prev.pending, sessionID: created.id } } : prev,
        );
        latestPorts.effects.navigateToSession(created.id);
      } catch (e) {
        const errText = errorMessage(e);
        const latestPorts = this.ports();
        latestPorts.effects.notifyError(errText);
        const stillActiveScope =
          latestPorts.reader.getScope().activeQueueKey === launchDraftKey && this.botCreateSeq === myCreateSeq;
        this.setState((prev) => ({
          ...prev,
          busy: stillActiveScope ? false : prev.busy,
          pending: prev.pending?.id === pendingID ? undefined : prev.pending,
        }));
        this.recoverFailedSend({
          targetSessionID: undefined,
          fallbackBucketKey: launchDraftKey,
          content: input,
          media: attachments,
          permissionMode,
          errorText: errText,
          queueItemID,
          allowEditorRestore: !queueItemID && !retriedOnce,
          retriedOnce,
        });
        if (e instanceof ApiError && e.status === 409 && launchBotID) {
          latestPorts.effects.invalidateBotDetail(launchBotID);
        }
        return;
      }
    }

    const streamPorts = this.ports();
    const activeSessionID = streamPorts.reader.getScope().sessionID;
    const { signal, result } = streamPorts.transport.startStream(
      [{ type: "text", content: input, media: attachments }],
      (e) => {
        const update = this.reconcileStreamEvent(e, {
          sessionID: current,
          pendingID,
          queueItemID,
          content: input,
          media: attachments,
        });
        if (update.sentConfirmed) sentConfirmed = true;
        if (update.sessionID) current = update.sessionID;
        if (update.errorText) streamError = update.errorText;
      },
      {
        sessionID: current && current !== activeSessionID ? current : undefined,
        permissionMode,
      },
    );

    let outcomeFinished = false;
    try {
      const outcome = await result;
      if (signal.aborted) return;
      outcomeFinished = outcome.finished;
      if (!outcome.finished) this.ports().effects.notifyConnectionInterrupted();
      else if (streamError) this.ports().effects.notifyError(streamError);
    } catch (e) {
      if (!signal.aborted) {
        failedHandled = true;
        const errText = errorMessage(e);
        const latestEffects = this.ports().effects;
        latestEffects.notifyError(errText);
        if (!sentConfirmed) {
          this.recoverFailedSend({
            targetSessionID: current,
            fallbackBucketKey: launchDraftKey,
            content: input,
            media: attachments,
            permissionMode,
            errorText: errText,
            queueItemID,
            allowEditorRestore: !queueItemID && !retriedOnce,
            retriedOnce,
          });
        }
        if (e instanceof ApiError && e.status === 409 && launchBotID) {
          latestEffects.invalidateBotDetail(launchBotID);
        }
      }
    } finally {
      if (!sentConfirmed && !failedHandled) {
        const reason = streamError || this.ports().effects.sendInterruptedText();
        if (queueItemID) {
          this.setState((prev) => ({
            ...prev,
            queue: prev.queue.map((item) =>
              item.id === queueItemID ? { ...item, state: "failed", error: reason } : item,
            ),
          }));
        } else if (!signal.aborted) {
          this.recoverFailedSend({
            targetSessionID: current,
            fallbackBucketKey: launchDraftKey,
            content: input,
            media: attachments,
            permissionMode,
            errorText: reason,
            allowEditorRestore: false,
            retriedOnce,
          });
        }
      }
      if (!signal.aborted) {
        this.setState((prev) => ({
          ...prev,
          busy: false,
          pending: prev.pending?.id === pendingID ? undefined : prev.pending,
          live: undefined,
        }));
      }
      if (current) {
        const settled = this.ports().effects.onStreamSettled(current, outcomeFinished);
        if (settled) await settled;
      }
    }
  }

  private async steerPayload({
    content: input,
    media: attachments,
    permissionMode,
    retriedOnce = false,
    queueItemID,
    sessionID,
  }: {
    content: string;
    media: NonNullable<Message["media"]>;
    permissionMode: ChatPermissionMode;
    retriedOnce?: boolean;
    queueItemID?: string;
    sessionID?: string;
  }): Promise<void> {
    const scope = this.ports().reader.getScope();
    const originSessionID = sessionID ?? scope.sessionID;
    if ((!input && !attachments.length) || !originSessionID) return;
    const pendingID = `p_${++this.pendingSeq}`;
    this.setState((prev) => ({
      ...prev,
      queue: queueItemID
        ? prev.queue.map((item) => (item.id === queueItemID ? { ...item, state: "sending", error: undefined } : item))
        : prev.queue,
      pending: { id: pendingID, sessionID: originSessionID, content: input, media: attachments },
    }));
    try {
      const body: Schemas["http.ChatSendReq"] = {
        sessionID: originSessionID,
        contents: [{ type: "text", content: input, media: attachments }],
        permissionMode,
      };
      await this.ports().transport.sendSteer(body);
      if (queueItemID) {
        this.setState((prev) => ({
          ...prev,
          queue: prev.queue.filter((item) => item.id !== queueItemID),
        }));
      }
    } catch (e) {
      const errText = errorMessage(e);
      const isConflict = e instanceof ApiError && e.status === 409;
      const { reader, effects } = this.ports();
      const latestScope = reader.getScope();
      const sameSession = latestScope.sessionID === originSessionID;
      const originBotID = reader.getSessionBotID?.(originSessionID) || (sameSession ? latestScope.activeBotID : "");
      const originBotDisabled =
        (sameSession && latestScope.isBoundBotDisabled) ||
        Boolean(originBotID && reader.isBotDisabled?.(originBotID));
      const originBlocked = sameSession && (latestScope.hasBlockingDock || latestScope.awaitingTurn);

      if (isConflict && originBotID) {
        effects.invalidateBotDetail(originBotID);
      }
      if (isConflict && !originBotDisabled && !originBlocked && !retriedOnce) {
        this.setState((prev) => {
          const rest = queueItemID ? prev.queue.filter((item) => item.id !== queueItemID) : prev.queue;
          const id = queueItemID ?? `q_${++this.queueSeq}`;
          return {
            ...prev,
            pending: prev.pending?.id === pendingID ? undefined : prev.pending,
            queue: [
              {
                id,
                sessionID: originSessionID,
                content: input,
                media: attachments.length ? attachments : undefined,
                permissionMode,
                retriedOnce: true,
                state: "queued",
              },
              ...rest,
            ],
          };
        });
        return;
      }
      effects.notifyError(errText);
      this.setState((prev) => ({
        ...prev,
        pending: prev.pending?.id === pendingID ? undefined : prev.pending,
      }));
      this.recoverFailedSend({
        targetSessionID: originSessionID,
        content: input,
        media: attachments,
        permissionMode,
        errorText: errText,
        queueItemID,
        allowEditorRestore: false,
        retriedOnce,
      });
    }
  }
}
