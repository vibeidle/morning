import { useInfiniteQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  AtSign,
  Check,
  FileText,
  Image as ImageIcon,
  Info,
  Paperclip,
  Plus,
  Quote,
  Send,
  Trash2,
  WifiOff,
  X,
} from "lucide-react";
import { useMemo, useRef, useState, useSyncExternalStore, type FormEvent } from "react";
import { toast } from "sonner";
import { AutomationWorkbenchLayout } from "@/components/automations/automation-shell";
import {
  GuidedFormLayout,
  GuidedStep,
  GuidedSuccessPanel,
  SegmentedControl,
  computeStepStatuses,
  scheduleElementFocus,
  scheduleFirstInvalidFieldFocus,
} from "@/components/automations/guided-form";
import { DetailBackBreadcrumb } from "@/components/automations/workbench-ui";
import { ChannelIcon } from "@/components/channel-icon";
import { Button } from "@/components/ui/button";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { modShortcut } from "@/lib/platform";
import { Field, Input, NativeSelect, Textarea } from "@/components/ui/form";
import {
  client,
  errorMessage,
  unwrap,
  type Channel,
  type OutboxTask,
  type Page,
  type Schemas,
  type Session,
} from "@/lib/api";
import { attentionKeys } from "@/lib/attention";
import { channelLabel, useChannels, useChannelsLive, useReadOnlyChannels } from "@/lib/channels";
import { outboxKeys } from "@/lib/outbox";
import { compact, useNewestList } from "@/lib/query";
import { scopeLabels, sessionKey } from "@/lib/scope-labels";
import { cn, formatDateTime, fromLocalInput, toLocalInput } from "@/lib/utils";
import { automationsText } from "@/locales/automations";
import { chatText } from "@/locales/chat";
import { formatMessage } from "@/locales/format-message";
import { liveCopy } from "@/locales/operations-copy";
import { outboxText } from "@/locales/outbox";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

const outboxNewRoute = getRouteApi("/app/outbox/new");

type TargetItem = { channelID: string; sessionID: string };

type BubbleMediaDraft = {
  url: string;
  type: "image" | "voice" | "video" | "file" | "sticker";
  name: string;
  mimeType?: string;
  size?: number;
};

type BubbleDraft = {
  id: number;
  content: string;
  media: BubbleMediaDraft[];
  mentionAll: boolean;
  quoteOpen: boolean;
  replyToMessageID: string;
};

type FieldKey = "targets" | "name" | "bubbles" | "timing" | "scheduledAt";
type FieldErrors = Partial<Record<FieldKey, () => string>>;
type TimingMode = "now" | "later";
type ManagedFile = Schemas["http.FileResp"];

const MAX_SUBJECT_LENGTH = 120;

function mediaTypeFromFile(file: ManagedFile): BubbleMediaDraft["type"] {
  const mime = (file.mimeType ?? "").toLowerCase();
  if (mime.startsWith("image/")) return "image";
  if (mime.startsWith("video/")) return "video";
  if (mime.startsWith("audio/")) return "voice";
  return "file";
}

function isBubbleFilled(b: BubbleDraft): boolean {
  return b.content.trim().length > 0 || b.media.length > 0;
}

function targetKey(t: TargetItem): string {
  return `${t.channelID}:${t.sessionID}`;
}

function splitMentionsForPreview(text: string): Array<{ text: string; isMention: boolean }> {
  return text
    .split(/(@[^\s，。：、；,;:!?]+)/)
    .filter((part) => part.length > 0)
    .map((part) => ({ text: part, isMention: part.startsWith("@") }));
}

function buildQuickSchedulePresets(): Array<{ key: string; label: () => string; value: string }> {
  const now = new Date();
  const in1Hour = new Date(now.getTime() + 60 * 60 * 1000);
  in1Hour.setSeconds(0, 0);

  const today18 = new Date(now);
  today18.setHours(18, 0, 0, 0);

  const tomorrow9 = new Date(now);
  tomorrow9.setDate(tomorrow9.getDate() + 1);
  tomorrow9.setHours(9, 0, 0, 0);

  const out: Array<{ key: string; label: () => string; value: string }> = [
    { key: "in1h", label: () => outboxText.composeQuickIn1Hour, value: toLocalInput(in1Hour.toISOString()) },
  ];
  if (today18.getTime() > now.getTime() + 5 * 60 * 1000) {
    out.push({ key: "today18", label: () => outboxText.composeQuickToday18, value: toLocalInput(today18.toISOString()) });
  }
  out.push({ key: "tomorrow9", label: () => outboxText.composeQuickTomorrow9, value: toLocalInput(tomorrow9.toISOString()) });
  return out;
}

function SelectedTargetChip({
  target,
  channel,
  knownNames,
  isReadOnly,
  onRemove,
}: {
  target: TargetItem;
  channel?: Channel;
  knownNames: Record<string, string>;
  isReadOnly: boolean;
  onRemove: () => void;
}) {
  const labels = scopeLabels(useQueryClient());
  const cached = useSyncExternalStore(labels.subscribe, () =>
    labels.lookup(sessionKey(target.channelID, target.sessionID)),
  );
  const resolved =
    knownNames[targetKey(target)] || (typeof cached === "string" ? cached : "") || target.sessionID;
  const offline = Boolean(channel && !channel.online);

  return (
    <span
      data-target-chip={targetKey(target)}
      className={cn(
        "inline-flex h-7 max-w-full items-center gap-1.5 rounded-card border px-2 pr-1 text-xs whitespace-nowrap",
        isReadOnly
          ? "border-destructive/50 bg-destructive-soft text-destructive"
          : offline
            ? "border-warning/50 bg-warning-soft text-warning"
            : "border-border bg-background text-foreground",
      )}
      title={`${channel ? channelLabel(channel) : target.channelID} / ${target.sessionID}`}
    >
      {channel && <ChannelIcon type={channel.type} icon={channel.icon} size={14} tone="tinted" />}
      <span className="truncate font-medium">{resolved}</span>
      {isReadOnly && (
        <span className="rounded-pill bg-destructive/15 px-1.5 py-0.5 text-[10px] font-semibold">
          {outboxText.composeReadOnlyBadge}
        </span>
      )}
      {!isReadOnly && offline && (
        <span className="rounded-pill bg-warning/15 px-1.5 py-0.5 text-[10px] font-semibold">
          {outboxText.composeOfflineBadge}
        </span>
      )}
      <button
        type="button"
        aria-label={formatMessage(outboxText.composeRemoveTargetAria, { name: resolved })}
        onClick={onRemove}
        className="inline-flex size-5 shrink-0 items-center justify-center rounded-chip text-muted-foreground transition-colors hover:bg-hover hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
      >
        <X className="size-3" aria-hidden />
      </button>
    </span>
  );
}

export default function OutboxNewPage() {
  useLocale();
  const routeSearch = outboxNewRoute.useSearch();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const channelsQuery = useChannels();
  useChannelsLive();
  const channels = useMemo(() => channelsQuery.data ?? [], [channelsQuery.data]);
  const readOnly = useReadOnlyChannels(channels);

  const initialTargets = useMemo<TargetItem[]>(
    () =>
      routeSearch.channelID && routeSearch.sessionID
        ? [{ channelID: routeSearch.channelID, sessionID: routeSearch.sessionID }]
        : [],
    [routeSearch.channelID, routeSearch.sessionID],
  );

  const [baselineTargets, setBaselineTargets] = useState<TargetItem[]>(initialTargets);
  const [targets, setTargets] = useState<TargetItem[]>(initialTargets);
  const [selectedChannelID, setSelectedChannelID] = useState(() => routeSearch.channelID ?? "");
  const [sessionFilter, setSessionFilter] = useState("");
  const [manualSessionDraft, setManualSessionDraft] = useState<{ channelID: string; text: string }>({
    channelID: "",
    text: "",
  });
  const [knownNames, setKnownNames] = useState<Record<string, string>>({});
  const [attachOpenForBubbleID, setAttachOpenForBubbleID] = useState<number | null>(null);
  const [fileFilter, setFileFilter] = useState("");

  const [name, setName] = useState("");
  const [bubbles, setBubbles] = useState<BubbleDraft[]>([
    { id: 1, content: "", media: [], mentionAll: false, quoteOpen: false, replyToMessageID: "" },
  ]);
  const nextBubbleIDRef = useRef(2);
  const [timing, setTiming] = useState<TimingMode>("now");
  const [scheduledAt, setScheduledAt] = useState("");

  const [errors, setErrors] = useState<FieldErrors>({});
  const [submitError, setSubmitError] = useState<unknown>(null);
  const [createdTask, setCreatedTask] = useState<OutboxTask | null>(null);
  const [submittedSummary, setSubmittedSummary] = useState<{
    messageCount: number;
    targetNames: string[];
    scheduledAt?: string;
  } | null>(null);

  const submitErrorRef = useRef<HTMLParagraphElement>(null);

  const effectiveChannelID = useMemo(() => {
    if (selectedChannelID) return selectedChannelID;
    const preferred = channels.find((c) => c.online && !readOnly.has(c.id)) ?? channels.find((c) => !readOnly.has(c.id));
    return preferred?.id ?? "";
  }, [selectedChannelID, channels, readOnly]);

  const [lastEffectiveChannelID, setLastEffectiveChannelID] = useState(effectiveChannelID);
  if (lastEffectiveChannelID !== effectiveChannelID) {
    setLastEffectiveChannelID(effectiveChannelID);
    if (manualSessionDraft.text) {
      setManualSessionDraft({ channelID: effectiveChannelID, text: "" });
    }
  }
  const manualSessionText =
    manualSessionDraft.channelID === effectiveChannelID ? manualSessionDraft.text : "";

  const activeChannel = useMemo(
    () => channels.find((c) => c.id === effectiveChannelID),
    [channels, effectiveChannelID],
  );
  const activeChannelReadOnly = Boolean(effectiveChannelID && readOnly.has(effectiveChannelID));
  const activeChannelOffline = Boolean(activeChannel && !activeChannel.online);

  const sessionsQuery = useInfiniteQuery({
    queryKey: ["outbox-compose-sessions", effectiveChannelID],
    enabled: Boolean(effectiveChannelID && !activeChannelReadOnly),
    initialPageParam: undefined as string | undefined,
    staleTime: 30_000,
    retry: false,
    queryFn: async ({ pageParam }) => {
      const page = await unwrap<Page<Session>>(
        client.GET("/api/v1/channels/{channelID}/sessions", {
          params: { path: { channelID: effectiveChannelID }, query: { after: pageParam, limit: 50 } },
        }),
      );
      scopeLabels(queryClient).onPage((item: Session) => [
        sessionKey(effectiveChannelID, item.id),
        item.name ?? "",
      ])(page.items);
      return page;
    },
    getNextPageParam: (last) => (last.pagination.has_more_after ? last.pagination.after_cursor : undefined),
  });

  const channelSessions = useMemo(() => {
    const pages = sessionsQuery.data?.pages ?? [];
    const seen = new Set<string>();
    const list: Session[] = [];
    for (const page of pages) {
      for (const item of page.items ?? []) {
        if (!seen.has(item.id)) {
          seen.add(item.id);
          list.push(item);
        }
      }
    }
    return list;
  }, [sessionsQuery.data]);

  const trimmedFileFilter = fileFilter.trim();
  const filesQuery = useNewestList<ManagedFile>(
    ["outbox-compose-files", trimmedFileFilter],
    (before) =>
      unwrap<Page<ManagedFile>>(
        client.GET("/api/v1/files", {
          params: {
            query: compact({
              before,
              limit: 100,
              keyword: trimmedFileFilter || undefined,
            }),
          },
        }),
      ),
    { enabled: attachOpenForBubbleID !== null, refetchInterval: false },
  );

  const availableFiles = useMemo(() => {
    const seen = new Set<string>();
    const list: ManagedFile[] = [];
    for (const file of filesQuery.items) {
      if (file.status === "success" && file.ref?.startsWith("media://") && !seen.has(file.ref)) {
        seen.add(file.ref);
        list.push(file);
      }
    }
    return list;
  }, [filesQuery.items]);

  const resolvedKnownNames = useMemo(() => {
    if (!effectiveChannelID || channelSessions.length === 0) return knownNames;
    const merged: Record<string, string> = { ...knownNames };
    for (const item of channelSessions) {
      const label = item.name?.trim();
      if (label) merged[`${effectiveChannelID}:${item.id}`] = label;
    }
    return merged;
  }, [knownNames, effectiveChannelID, channelSessions]);

  const filteredSessions = useMemo(() => {
    const q = sessionFilter.trim().toLowerCase();
    if (!q) return channelSessions;
    return channelSessions.filter(
      (s) => s.name?.toLowerCase().includes(q) || s.id.toLowerCase().includes(q),
    );
  }, [channelSessions, sessionFilter]);

  const channelsByID = useMemo(() => new Map(channels.map((c) => [c.id, c] as const)), [channels]);
  const isMultiTarget = targets.length > 1;
  const hasReadOnlyTarget = targets.some((t) => readOnly.has(t.channelID));
  const hasOfflineTarget = targets.some((t) => {
    const ch = channelsByID.get(t.channelID);
    return Boolean(ch && !ch.online);
  });
  const hasMentionOrQuote = bubbles.some(
    (b) => b.mentionAll || Boolean(b.replyToMessageID.trim()),
  );
  const hasMultiTargetConflict = isMultiTarget && hasMentionOrQuote;
  const hasMultiTargetAtText = isMultiTarget && bubbles.some((b) => b.content.includes("@"));

  const filledBubbles = useMemo(() => bubbles.filter(isBubbleFilled), [bubbles]);
  const allBubblesNonEmpty = bubbles.length > 0 && bubbles.every(isBubbleFilled);
  const scheduleValid = timing === "now" || (Boolean(scheduledAt) && new Date(scheduledAt).getTime() > Date.now());

  const dirty =
    !createdTask &&
    Boolean(
      name.trim() ||
        JSON.stringify(targets) !== JSON.stringify(baselineTargets) ||
        bubbles.length > 1 ||
        bubbles.some((b) => b.content.trim() || b.media.length > 0 || b.mentionAll || b.replyToMessageID.trim()) ||
        timing !== "now" ||
        scheduledAt,
    );
  const leaveGuard = useDirtyLeaveGuard(dirty);

  const quickPresets = useMemo(() => buildQuickSchedulePresets(), []);

  const resolveTargetLabel = (t: TargetItem): string => {
    const k = targetKey(t);
    if (resolvedKnownNames[k]) return resolvedKnownNames[k];
    const cached = scopeLabels(queryClient).lookup(sessionKey(t.channelID, t.sessionID));
    if (typeof cached === "string" && cached) return cached;
    return t.sessionID;
  };

  const toggleTarget = (channelID: string, sessionID: string, sessionName?: string) => {
    if (!channelID || !sessionID || readOnly.has(channelID)) return;
    if (sessionName?.trim()) {
      const key = `${channelID}:${sessionID}`;
      setKnownNames((prev) => (prev[key] === sessionName.trim() ? prev : { ...prev, [key]: sessionName.trim() }));
    }
    setTargets((prev) => {
      const exists = prev.some((t) => t.channelID === channelID && t.sessionID === sessionID);
      if (exists) return prev.filter((t) => !(t.channelID === channelID && t.sessionID === sessionID));
      return [...prev, { channelID, sessionID }];
    });
    setErrors((prev) => ({ ...prev, targets: undefined }));
  };

  const removeTarget = (target: TargetItem) => {
    setTargets((prev) =>
      prev.filter((t) => !(t.channelID === target.channelID && t.sessionID === target.sessionID)),
    );
    setErrors((prev) => ({ ...prev, targets: undefined }));
  };

  const addManualSessions = () => {
    if (!effectiveChannelID || activeChannelReadOnly) return;
    const ids = Array.from(
      new Set(
        manualSessionText
          .split(/\r?\n/)
          .map((s) => s.trim())
          .filter(Boolean),
      ),
    );
    if (!ids.length) return;
    setTargets((prev) => {
      const seen = new Set(prev.map(targetKey));
      const added: TargetItem[] = [];
      for (const sid of ids) {
        const item = { channelID: effectiveChannelID, sessionID: sid };
        if (!seen.has(targetKey(item))) {
          seen.add(targetKey(item));
          added.push(item);
        }
      }
      return [...prev, ...added];
    });
    setManualSessionDraft({ channelID: effectiveChannelID, text: "" });
    setErrors((prev) => ({ ...prev, targets: undefined }));
  };

  const updateBubble = (id: number, patch: Partial<BubbleDraft>) => {
    setBubbles((prev) => prev.map((b) => (b.id === id ? { ...b, ...patch } : b)));
    setErrors((prev) => ({ ...prev, bubbles: undefined }));
  };

  const moveBubble = (index: number, delta: -1 | 1) => {
    setBubbles((prev) => {
      const nextIndex = index + delta;
      if (nextIndex < 0 || nextIndex >= prev.length) return prev;
      const copy = [...prev];
      const temp = copy[index];
      copy[index] = copy[nextIndex];
      copy[nextIndex] = temp;
      return copy;
    });
  };

  const removeBubble = (id: number) => {
    setBubbles((prev) => (prev.length > 1 ? prev.filter((b) => b.id !== id) : prev));
  };

  const addBubble = () => {
    const id = nextBubbleIDRef.current++;
    setBubbles((prev) => [
      ...prev,
      { id, content: "", media: [], mentionAll: false, quoteOpen: false, replyToMessageID: "" },
    ]);
  };

  const toggleBubbleAttachment = (bubbleID: number, file: ManagedFile) => {
    const ref = file.ref;
    if (!ref) return;
    setBubbles((prev) =>
      prev.map((b) => {
        if (b.id !== bubbleID) return b;
        const exists = b.media.some((m) => m.url === ref);
        if (exists) {
          return { ...b, media: b.media.filter((m) => m.url !== ref) };
        }
        return {
          ...b,
          media: [
            ...b.media,
            {
              url: ref,
              type: mediaTypeFromFile(file),
              name: file.name || file.id || ref,
              ...(file.mimeType ? { mimeType: file.mimeType } : {}),
              ...(typeof file.size === "number" && file.size > 0 ? { size: file.size } : {}),
            },
          ],
        };
      }),
    );
    setErrors((prev) => ({ ...prev, bubbles: undefined }));
  };

  const removeBubbleAttachment = (bubbleID: number, url: string) => {
    setBubbles((prev) =>
      prev.map((b) => (b.id === bubbleID ? { ...b, media: b.media.filter((m) => m.url !== url) } : b)),
    );
  };

  const stripAllMentionsAndQuotes = () => {
    setBubbles((prev) =>
      prev.map((b) => ({
        ...b,
        mentionAll: false,
        quoteOpen: false,
        replyToMessageID: "",
      })),
    );
    setErrors((prev) => ({ ...prev, bubbles: undefined }));
  };

  const validate = (): FieldErrors => {
    const next: FieldErrors = {};
    if (targets.length === 0) {
      next.targets = () => outboxText.composeErrSelectTarget;
    } else if (hasReadOnlyTarget) {
      next.targets = () => outboxText.composeErrReadOnlyTarget;
    }
    if (name.trim().length > MAX_SUBJECT_LENGTH) {
      next.name = () => outboxText.composeSubjectTooLong;
    }
    if (hasMultiTargetConflict) {
      next.bubbles = () => outboxText.composeMultiTargetConflict;
    } else if (!allBubblesNonEmpty) {
      next.bubbles = () => outboxText.composeErrMessageEmpty;
    }
    if (timing === "later") {
      if (!scheduledAt) {
        next.scheduledAt = () => outboxText.composeErrScheduleRequired;
      } else if (new Date(scheduledAt).getTime() <= Date.now()) {
        next.scheduledAt = () => outboxText.composeErrSchedulePast;
      }
    }
    return next;
  };

  const create = useMutation({
    mutationFn: () => {
      const contents: Schemas["http.OutboxContentItemReq"][] = bubbles.map((b) => {
        const hasMedia = b.media.length > 0;
        const hasText = b.content.trim().length > 0;
        const type = hasMedia
          ? hasText
            ? "mixed"
            : b.media.length === 1
              ? b.media[0].type
              : "mixed"
          : "text";
        return {
          type,
          content: b.content,
          ...(hasMedia
            ? {
                media: b.media.map((m) => ({
                  url: m.url,
                  type: m.type,
                  name: m.name,
                  ...(m.mimeType ? { mimeType: m.mimeType } : {}),
                  ...(typeof m.size === "number" && m.size > 0 ? { size: m.size } : {}),
                })),
              }
            : {}),
          ...(b.mentionAll ? { mentions: [{ all: true }] } : {}),
          ...(b.replyToMessageID.trim() ? { replyToMessageID: b.replyToMessageID.trim() } : {}),
        };
      });
      const body: Schemas["http.CreateOutboxReq"] = {
        name: name.trim(),
        targets: targets.map((t) => ({ channelID: t.channelID, sessionID: t.sessionID })),
        requested: "send",
        candidates: [{ contents }],
        ...(timing === "later" && scheduledAt ? { scheduledAt: fromLocalInput(scheduledAt) } : {}),
        priority: 0,
      };
      return unwrap<OutboxTask>(client.POST("/api/v1/outbox", { body }));
    },
    onSuccess: (task) => {
      const targetNames = targets.map(resolveTargetLabel);
      setSubmittedSummary({
        messageCount: bubbles.length,
        targetNames,
        scheduledAt: task.scheduledAt || (timing === "later" && scheduledAt ? fromLocalInput(scheduledAt) : undefined),
      });
      setCreatedTask(task);
      setSubmitError(null);
      toast.success(
        liveCopy(() =>
          task.status === "scheduled" ? outboxText.broadcastScheduled : outboxText.broadcastQueued,
        ),
      );
      void queryClient.invalidateQueries({ queryKey: outboxKeys.all() });
      void queryClient.invalidateQueries({ queryKey: attentionKeys.all() });
    },
    onError: (err) => {
      setSubmitError(err);
      toast.error(liveCopy(() => errorMessage(err)));
      scheduleElementFocus(submitErrorRef);
    },
  });

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setSubmitError(null);
    const found = validate();
    setErrors(found);
    if (Object.keys(found).length > 0) {
      scheduleFirstInvalidFieldFocus(event.currentTarget, Object.keys(found));
      return;
    }
    create.mutate();
  };

  const resetForAnother = () => {
    setCreatedTask(null);
    setSubmittedSummary(null);
    setBaselineTargets([]);
    setTargets([]);
    setSessionFilter("");
    setManualSessionDraft({ channelID: "", text: "" });
    setAttachOpenForBubbleID(null);
    setFileFilter("");
    setName("");
    const id = nextBubbleIDRef.current++;
    setBubbles([{ id, content: "", media: [], mentionAll: false, quoteOpen: false, replyToMessageID: "" }]);
    setTiming("now");
    setScheduledAt("");
    setErrors({});
    setSubmitError(null);
  };

  const backToOutbox = () => {
    void navigate({ to: "/outbox", search: {} });
  };

  const viewCreatedTask = () => {
    leaveGuard.allowNextNavigation();
    if (createdTask?.id) {
      void navigate({
        to: "/outbox/$outboxID",
        params: { outboxID: createdTask.id },
        search: {},
      });
    } else {
      void navigate({ to: "/outbox", search: {} });
    }
  };

  const step1Done = targets.length > 0 && !hasReadOnlyTarget;
  const step2Done = allBubblesNonEmpty && !hasMultiTargetConflict && name.trim().length <= MAX_SUBJECT_LENGTH;
  const step3Done = step1Done && step2Done && scheduleValid;
  const [st1, st2, st3] = computeStepStatuses([step1Done, step2Done, step3Done]);

  const firstTarget = targets[0];
  const firstChannel = firstTarget ? channelsByID.get(firstTarget.channelID) : undefined;
  const firstTargetName = firstTarget ? resolveTargetLabel(firstTarget) : "";

  const footerSummary = (() => {
    if (targets.length === 0) return { text: outboxText.composeErrSelectTarget, isError: true };
    if (hasReadOnlyTarget) return { text: outboxText.composeErrReadOnlyTarget, isError: true };
    if (hasMultiTargetConflict) return { text: outboxText.composeMultiTargetConflict, isError: true };
    if (!allBubblesNonEmpty) return { text: outboxText.composeErrMessageEmpty, isError: true };
    if (timing === "later" && !scheduledAt) return { text: outboxText.composeErrScheduleRequired, isError: true };
    if (timing === "later" && !scheduleValid) return { text: outboxText.composeErrSchedulePast, isError: true };
    return {
      text: `${formatMessage(outboxText.composeCountSummary, {
        targets: targets.length,
        messages: filledBubbles.length,
      })} · ${timing === "later" ? formatDateTime(fromLocalInput(scheduledAt)) : outboxText.composeTimingNow}`,
      isError: false,
    };
  })();

  const canSubmit =
    !create.isPending &&
    targets.length > 0 &&
    !hasReadOnlyTarget &&
    !hasMultiTargetConflict &&
    allBubblesNonEmpty;

  const isScheduledResult = createdTask?.status === "scheduled";

  return (
    <>
      <AutomationWorkbenchLayout
        activeView="outbox"
        mode="create"
        headerTitle={workbenchText.outboxNewMessage}
        headerBreadcrumb={
          <DetailBackBreadcrumb
            listLabel={workbenchText.navOutbox}
            title={workbenchText.outboxNewMessage}
            onBack={backToOutbox}
          />
        }
      >
        {createdTask && submittedSummary ? (
          <GuidedSuccessPanel
            ariaLabel={outboxText.composeDoneAria}
            icon={
              <span className="flex size-11 items-center justify-center rounded-pill bg-success-soft text-success">
                <Check className="size-5" aria-hidden />
              </span>
            }
            title={
              isScheduledResult
                ? submittedSummary.scheduledAt
                  ? formatMessage(outboxText.composeDoneScheduledTitle, {
                      time: formatDateTime(submittedSummary.scheduledAt),
                    })
                  : outboxText.composeDoneScheduledNoTimeTitle
                : formatMessage(outboxText.composeDoneQueuedTitle, {
                    count: submittedSummary.messageCount,
                  })
            }
            description={formatMessage(
              isScheduledResult ? outboxText.composeDoneScheduledDesc : outboxText.composeDoneQueuedDesc,
              { targets: submittedSummary.targetNames.join("、") },
            )}
            actions={
              <>
                <Button type="button" variant="outline" size="sm" onClick={resetForAnother}>
                  {outboxText.composeDoneAgainBtn}
                </Button>
                <Button type="button" size="sm" onClick={viewCreatedTask}>
                  {outboxText.composeDoneViewBtn}
                </Button>
              </>
            }
          />
        ) : (
          <GuidedFormLayout
            ariaLabel={outboxText.composeFormAria}
            title={outboxText.composeTitle}
            description={outboxText.composeSubtitle}
            onSubmit={handleSubmit}
            submitEnabled={canSubmit}
            previewAriaLabel={outboxText.composePreviewAria}
            previewTitle={outboxText.composePreviewTitle}
            previewMeta={
              targets.length > 1
                ? formatMessage(outboxText.composePreviewMore, { count: targets.length - 1 })
                : undefined
            }
            preview={
              <div className="min-w-0 overflow-hidden rounded-dialog border border-border-subtle bg-sidebar">
                <div className="flex h-9 min-w-0 items-center gap-2 border-b border-border-subtle bg-card px-3">
                  {firstTarget ? (
                    <>
                      {firstChannel && <ChannelIcon type={firstChannel.type} icon={firstChannel.icon} size={14} tone="tinted" />}
                      <span title={firstTargetName} className="min-w-0 flex-1 truncate text-xs font-semibold text-foreground">
                        {firstTargetName}
                      </span>
                    </>
                  ) : (
                    <span className="text-xs text-faint">{outboxText.composePreviewNoTarget}</span>
                  )}
                </div>
                <div className="flex min-h-[180px] max-h-[460px] min-w-0 flex-col gap-1.5 overflow-y-auto p-3">
                  {filledBubbles.length > 0 ? (
                    filledBubbles.map((b) => (
                      <div key={b.id} className="flex min-w-0 justify-end">
                        <div className="flex min-w-0 max-w-[232px] flex-col gap-1.5 rounded-[14px] rounded-br-[4px] bg-primary px-2.5 py-2 text-xs leading-relaxed whitespace-pre-line text-primary-foreground">
                          {b.replyToMessageID.trim() && (
                            <span className="min-w-0 wrap-anywhere border-l-2 border-primary-foreground/40 pl-1.5 text-[11px] opacity-80">
                              {formatMessage(workbenchText.outboxReplyQuote, { id: b.replyToMessageID.trim() })}
                            </span>
                          )}
                          {b.content.trim() && (
                            <span className="min-w-0 wrap-anywhere">
                              {splitMentionsForPreview(b.content).map((part, idx) => (
                                <span key={idx} className={part.isMention ? "font-semibold underline" : undefined}>
                                  {part.text}
                                </span>
                              ))}
                            </span>
                          )}
                          {b.media.length > 0 && (
                            <div className="flex min-w-0 flex-col gap-1">
                              {b.media.map((m) => (
                                <span
                                  key={m.url}
                                  className="inline-flex min-w-0 max-w-full items-center gap-1.5 rounded-control bg-primary-foreground/15 px-2 py-1 text-[11px] font-medium"
                                >
                                  {m.type === "image" ? (
                                    <ImageIcon className="size-3 shrink-0" aria-hidden />
                                  ) : (
                                    <FileText className="size-3 shrink-0" aria-hidden />
                                  )}
                                  <span className="truncate">{m.name}</span>
                                </span>
                              ))}
                            </div>
                          )}
                          {b.mentionAll && (
                            <span className="inline-flex w-fit rounded-chip bg-primary-foreground/15 px-1.5 py-0.5 text-[10px] font-medium">
                              {outboxText.composeMentionAllChip}
                            </span>
                          )}
                        </div>
                      </div>
                    ))
                  ) : (
                    <span className="m-auto text-xs text-faint">{outboxText.composePreviewEmpty}</span>
                  )}
                </div>
              </div>
            }
            footer={
              <>
                <Button type="button" variant="ghost" size="sm" disabled={create.isPending} onClick={backToOutbox}>
                  {outboxText.cancel}
                </Button>
                <span
                  className={cn(
                    "min-w-0 flex-1 truncate text-right text-xs",
                    footerSummary.isError ? "text-destructive" : "text-muted-foreground",
                  )}
                >
                  {footerSummary.text}
                </span>
                <Button
                  type="submit"
                  loading={create.isPending}
                  disabled={!canSubmit}
                >
                  <Send className="size-3.5" aria-hidden />
                  <span>{timing === "later" ? outboxText.composeSubmitLater : outboxText.composeSubmitNow}</span>
                  <kbd aria-hidden="true" className="ml-0.5 rounded bg-primary-foreground/15 px-1 py-0.5 font-mono text-[10px] opacity-85">
                    {modShortcut("↵")}
                  </kbd>
                </Button>
              </>
            }
          >
            <GuidedStep
              step={1}
              title={outboxText.composeStep1Title}
              description={outboxText.composeStep1Desc}
              status={st1}
            >
              <Field
                label={outboxText.sendTargets}
                fieldKey="targets"
                required
                error={errors.targets?.()}
                hint={outboxText.composeChannelSenderNote}
              >
                {(p) => (
                  <div className="grid min-w-0 gap-3">
                    <div
                      className={cn(
                        "flex min-h-10 flex-wrap items-center gap-1.5 rounded-card border bg-background px-2 py-1.5",
                        errors.targets ? "border-destructive" : "border-input",
                      )}
                    >
                      {targets.map((t) => (
                        <SelectedTargetChip
                          key={targetKey(t)}
                          target={t}
                          channel={channelsByID.get(t.channelID)}
                          knownNames={resolvedKnownNames}
                          isReadOnly={readOnly.has(t.channelID)}
                          onRemove={() => removeTarget(t)}
                        />
                      ))}
                      <input
                        id={p.id}
                        aria-describedby={p["aria-describedby"]}
                        aria-invalid={p["aria-invalid"]}
                        type="search"
                        value={sessionFilter}
                        onChange={(e) => setSessionFilter(e.target.value)}
                        placeholder={outboxText.composeTargetSearchPlaceholder}
                        autoCapitalize="none"
                        autoCorrect="off"
                        spellCheck={false}
                        autoComplete="off"
                        className="h-7 min-w-[140px] flex-1 border-0 bg-transparent px-1 text-xs text-foreground outline-none placeholder:text-muted-foreground"
                      />
                    </div>

                    <div className="flex flex-wrap items-center gap-2">
                      {activeChannel && <ChannelIcon type={activeChannel.type} icon={activeChannel.icon} size={15} tone="tinted" />}
                      <NativeSelect
                        aria-label={outboxText.channel}
                        value={effectiveChannelID}
                        onChange={(e) => {
                          setSelectedChannelID(e.target.value);
                          setSessionFilter("");
                          setManualSessionDraft({ channelID: e.target.value, text: "" });
                        }}
                        className="min-w-0 flex-1"
                      >
                        <option value="">{outboxText.chooseAChannel}</option>
                        {channels.map((c) => (
                          <option key={c.id} value={c.id} disabled={readOnly.has(c.id)}>
                            {channelLabel(c)}
                            {readOnly.has(c.id) ? ` — ${chatText.sourceReadOnly}` : ""}
                            {c.online ? "" : ` ${outboxText.offline}`}
                          </option>
                        ))}
                      </NativeSelect>
                    </div>

                    {activeChannelReadOnly && (
                      <p role="alert" className="flex items-center gap-1.5 rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive">
                        <AlertTriangle className="size-3.5 shrink-0" aria-hidden />
                        <span>{outboxText.composeChannelReadOnlyHint}</span>
                      </p>
                    )}

                    {!activeChannelReadOnly && (activeChannelOffline || hasOfflineTarget) && (
                      <p role="status" className="flex items-center gap-1.5 rounded-control bg-warning-soft px-3 py-2 text-xs text-warning">
                        <WifiOff className="size-3.5 shrink-0" aria-hidden />
                        <span>{outboxText.composeChannelOfflineHint}</span>
                      </p>
                    )}

                    {effectiveChannelID && !activeChannelReadOnly && (filteredSessions.length > 0 || sessionsQuery.hasNextPage) && (
                      <div className="grid gap-1.5">
                        <span className="text-xs font-medium text-muted-foreground">
                          {outboxText.composeRecentSessions}
                        </span>
                        {filteredSessions.length > 0 && (
                          <div className="flex flex-wrap gap-1.5">
                            {filteredSessions.map((sess) => {
                              const selected = targets.some(
                                (t) => t.channelID === effectiveChannelID && t.sessionID === sess.id,
                              );
                              const label = sess.name?.trim() || sess.id;
                              return (
                                <button
                                  key={sess.id}
                                  type="button"
                                  aria-pressed={selected}
                                  onClick={() => toggleTarget(effectiveChannelID, sess.id, sess.name ?? undefined)}
                                  className={cn(
                                    "inline-flex h-7 max-w-full items-center gap-1.5 rounded-card border px-2.5 text-xs whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                                    selected
                                      ? "border-primary bg-sidebar font-medium text-foreground"
                                      : "border-border bg-background text-foreground hover:border-ring",
                                  )}
                                >
                                  {activeChannel && <ChannelIcon type={activeChannel.type} icon={activeChannel.icon} size={13} tone="tinted" />}
                                  <span className="truncate">{label}</span>
                                  {selected && <Check className="size-3 shrink-0 text-primary" aria-hidden />}
                                </button>
                              );
                            })}
                          </div>
                        )}
                        {sessionsQuery.hasNextPage && (
                          <div>
                            <Button
                              type="button"
                              variant="ghost"
                              size="sm"
                              disabled={sessionsQuery.isFetchingNextPage}
                              onClick={() => void sessionsQuery.fetchNextPage()}
                              className="h-7 px-2 text-xs"
                            >
                              {formatMessage(automationsText.loadMoreSessions, { count: channelSessions.length })}
                            </Button>
                          </div>
                        )}
                      </div>
                    )}

                    {effectiveChannelID && !activeChannelReadOnly && (
                      <details className="text-xs">
                        <summary className="w-fit cursor-pointer text-muted-foreground hover:text-foreground">
                          {automationsText.manualSessionIds}
                        </summary>
                        <div className="mt-2 grid gap-2">
                          <Textarea
                            aria-label={outboxText.sessionIds}
                            rows={2}
                            className="font-mono text-xs"
                            placeholder={outboxText.fullSessionIdsWithinThe}
                            value={manualSessionText}
                            onChange={(e) =>
                              setManualSessionDraft({ channelID: effectiveChannelID, text: e.target.value })
                            }
                          />
                          <div>
                            <Button
                              type="button"
                              size="sm"
                              variant="outline"
                              disabled={!manualSessionText.trim()}
                              onClick={addManualSessions}
                            >
                              <Plus className="size-3.5" aria-hidden />
                              {automationsText.add}
                            </Button>
                          </div>
                        </div>
                      </details>
                    )}
                  </div>
                )}
              </Field>
            </GuidedStep>

            <GuidedStep
              step={2}
              title={outboxText.composeStep2Title}
              description={outboxText.composeStep2Desc}
              status={st2}
            >
              <Field
                label={
                  <span>
                    {outboxText.composeSubjectLabel}{" "}
                    <span className="font-normal text-faint">{outboxText.composeSubjectOptional}</span>
                  </span>
                }
                fieldKey="name"
                error={errors.name?.()}
                hint={outboxText.composeSubjectHint}
              >
                {(p) => (
                  <Input
                    {...p}
                    maxLength={MAX_SUBJECT_LENGTH}
                    value={name}
                    onChange={(e) => {
                      setName(e.target.value);
                      setErrors((prev) => ({ ...prev, name: undefined }));
                    }}
                    placeholder={outboxText.composeSubjectPlaceholder}
                  />
                )}
              </Field>

              {hasMultiTargetConflict && (
                <div
                  role="alert"
                  data-multi-target-conflict=""
                  className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-warning/40 bg-warning-soft px-3 py-2.5 text-xs text-warning"
                >
                  <div className="flex min-w-0 flex-1 items-start gap-2">
                    <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                    <span>{outboxText.composeMultiTargetConflict}</span>
                  </div>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={stripAllMentionsAndQuotes}
                  >
                    {outboxText.composeMultiTargetStripBtn}
                  </Button>
                </div>
              )}

              {hasMultiTargetAtText && (
                <div
                  role="status"
                  data-multi-target-at-hint=""
                  className="flex items-start gap-2 rounded-control border border-border bg-muted/60 px-3 py-2 text-xs text-muted-foreground"
                >
                  <Info className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                  <span>{outboxText.composeMultiTargetAtHint}</span>
                </div>
              )}

              <Field
                label={outboxText.composeMessagesLabel}
                fieldKey="bubbles"
                required
                error={errors.bubbles?.()}
                hint={outboxText.composeBubbleOrderHint}
              >
                {(p) => (
                  <div className="grid min-w-0 gap-2.5">
                    {bubbles.map((bubble, idx) => {
                      const isEmpty = !isBubbleFilled(bubble);
                      const attachOpen = attachOpenForBubbleID === bubble.id;
                      return (
                        <div
                          key={bubble.id}
                          data-bubble-card={idx + 1}
                          className={cn(
                            "overflow-hidden rounded-card border bg-card",
                            errors.bubbles && isEmpty ? "border-destructive" : "border-border",
                          )}
                        >
                          <div className="flex h-8 items-center gap-1 border-b border-border-subtle bg-sidebar/60 px-2 pl-3">
                            <span className="flex-1 text-xs font-medium text-sidebar-foreground">
                              {formatMessage(outboxText.composeBubbleTitle, { index: idx + 1 })}
                            </span>
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              disabled={idx === 0}
                              aria-label={formatMessage(workbenchText.outboxMoveBubbleUpAria, { index: idx + 1 })}
                              onClick={() => moveBubble(idx, -1)}
                            >
                              <ArrowUp className="size-3.5" aria-hidden />
                            </Button>
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              disabled={idx === bubbles.length - 1}
                              aria-label={formatMessage(workbenchText.outboxMoveBubbleDownAria, { index: idx + 1 })}
                              onClick={() => moveBubble(idx, 1)}
                            >
                              <ArrowDown className="size-3.5" aria-hidden />
                            </Button>
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              disabled={bubbles.length === 1}
                              aria-label={formatMessage(workbenchText.outboxDeleteBubbleAria, { index: idx + 1 })}
                              onClick={() => removeBubble(bubble.id)}
                            >
                              <Trash2 className="size-3.5" aria-hidden />
                            </Button>
                          </div>

                          {(bubble.quoteOpen || bubble.replyToMessageID.trim()) && (
                            <div className="mx-3 mt-2.5 flex items-center gap-2 rounded-control border border-border-subtle bg-sidebar px-2.5 py-1.5">
                              <Quote className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                              <Input
                                aria-label={outboxText.composeQuoteInputLabel}
                                value={bubble.replyToMessageID}
                                disabled={isMultiTarget}
                                readOnly={isMultiTarget}
                                onChange={(e) => updateBubble(bubble.id, { replyToMessageID: e.target.value })}
                                placeholder={outboxText.composeQuoteInputPlaceholder}
                                className="h-7 flex-1 font-mono text-xs"
                              />
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                aria-label={outboxText.composeQuoteRemoveAria}
                                onClick={() => updateBubble(bubble.id, { quoteOpen: false, replyToMessageID: "" })}
                              >
                                <X className="size-3.5" aria-hidden />
                              </Button>
                            </div>
                          )}

                          <textarea
                            id={idx === 0 ? p.id : undefined}
                            aria-label={formatMessage(outboxText.composeBubbleAria, { index: idx + 1 })}
                            aria-describedby={idx === 0 ? p["aria-describedby"] : undefined}
                            aria-invalid={errors.bubbles && isEmpty ? true : undefined}
                            rows={Math.max(3, Math.min(8, Math.ceil((bubble.content.length || 1) / 48)))}
                            value={bubble.content}
                            onChange={(e) => updateBubble(bubble.id, { content: e.target.value })}
                            placeholder={outboxText.composeBubblePlaceholder}
                            className="block w-full resize-y border-0 bg-transparent px-3 py-2.5 text-sm leading-relaxed text-foreground outline-none placeholder:text-muted-foreground"
                          />

                          {bubble.media.length > 0 && (
                            <div className="mx-3 mb-2 flex flex-wrap gap-1.5">
                              {bubble.media.map((m) => (
                                <span
                                  key={m.url}
                                  className="inline-flex max-w-full items-center gap-1.5 rounded-chip border border-border bg-sidebar px-2 py-0.5 text-xs text-foreground"
                                >
                                  {m.type === "image" ? (
                                    <ImageIcon className="size-3 shrink-0 text-muted-foreground" aria-hidden />
                                  ) : (
                                    <FileText className="size-3 shrink-0 text-muted-foreground" aria-hidden />
                                  )}
                                  <span className="max-w-[200px] truncate">{m.name}</span>
                                  <button
                                    type="button"
                                    aria-label={formatMessage(outboxText.composeAttachRemoveAria, { name: m.name })}
                                    onClick={() => removeBubbleAttachment(bubble.id, m.url)}
                                    className="rounded p-0.5 text-muted-foreground hover:text-foreground"
                                  >
                                    <X className="size-3" aria-hidden />
                                  </button>
                                </span>
                              ))}
                            </div>
                          )}

                          {bubble.mentionAll && (
                            <div className="mx-3 mb-1 flex flex-wrap gap-1.5">
                              <span className="inline-flex items-center gap-1 rounded-chip border border-border bg-muted px-2 py-0.5 text-xs text-foreground">
                                <span>{outboxText.composeMentionAllChip}</span>
                                <button
                                  type="button"
                                  aria-label={formatMessage(workbenchText.outboxRemoveMentionAria, {
                                    name: workbenchText.outboxMentionAll,
                                  })}
                                  onClick={() => updateBubble(bubble.id, { mentionAll: false })}
                                  className="rounded p-0.5 text-muted-foreground hover:text-foreground"
                                >
                                  <X className="size-3" aria-hidden />
                                </button>
                              </span>
                            </div>
                          )}

                          {attachOpen && (
                            <div className="mx-3 mb-2 grid gap-2 rounded-card border border-border bg-sidebar/70 p-2.5">
                              <div className="flex items-center justify-between gap-2">
                                <span className="text-xs font-semibold text-foreground">
                                  {outboxText.composeAttachPickerTitle}
                                </span>
                                <Button
                                  type="button"
                                  variant="ghost"
                                  size="sm"
                                  onClick={() => {
                                    setAttachOpenForBubbleID(null);
                                    setFileFilter("");
                                  }}
                                >
                                  {outboxText.composeAttachDone}
                                </Button>
                              </div>
                              <Input
                                type="search"
                                aria-label={outboxText.composeAttachSearchPlaceholder}
                                value={fileFilter}
                                onChange={(e) => setFileFilter(e.target.value)}
                                placeholder={outboxText.composeAttachSearchPlaceholder}
                                autoCapitalize="none"
                                autoCorrect="off"
                                spellCheck={false}
                                autoComplete="off"
                              />
                              {filesQuery.isPending ? (
                                <p className="text-xs text-muted-foreground">{outboxText.composeAttachLoading}</p>
                              ) : availableFiles.length === 0 ? (
                                <p className="text-xs text-muted-foreground">{outboxText.composeAttachEmpty}</p>
                              ) : (
                                <div className="flex max-h-40 flex-col gap-1 overflow-y-auto">
                                  {availableFiles.map((file) => {
                                    const attached = bubble.media.some((m) => m.url === file.ref);
                                    return (
                                      <button
                                        key={file.id}
                                        type="button"
                                        aria-pressed={attached}
                                        onClick={() => toggleBubbleAttachment(bubble.id, file)}
                                        className={cn(
                                          "flex h-8 items-center justify-between gap-2 rounded-control border px-2.5 text-left text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                                          attached
                                            ? "border-primary bg-card font-medium text-foreground"
                                            : "border-transparent bg-transparent text-foreground hover:bg-hover",
                                        )}
                                      >
                                        <span className="flex min-w-0 items-center gap-1.5">
                                          {mediaTypeFromFile(file) === "image" ? (
                                            <ImageIcon className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                                          ) : (
                                            <FileText className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                                          )}
                                          <span className="truncate">{file.name || file.id}</span>
                                        </span>
                                        {attached && <Check className="size-3.5 shrink-0 text-primary" aria-hidden />}
                                      </button>
                                    );
                                  })}
                                </div>
                              )}
                              {filesQuery.hasNextPage && (
                                <div>
                                  <Button
                                    type="button"
                                    variant="ghost"
                                    size="sm"
                                    disabled={filesQuery.isFetchingNextPage}
                                    onClick={() => void filesQuery.fetchNextPage()}
                                    className="h-7 px-2 text-xs"
                                  >
                                    {shared.loadMore}
                                  </Button>
                                </div>
                              )}
                            </div>
                          )}

                          <div className="flex items-center gap-1 border-t border-border-subtle px-2 py-1.5">
                            <Button
                              type="button"
                              variant={attachOpen || bubble.media.length > 0 ? "secondary" : "ghost"}
                              size="sm"
                              aria-expanded={attachOpen}
                              onClick={() => {
                                setAttachOpenForBubbleID((prev) => (prev === bubble.id ? null : bubble.id));
                                setFileFilter("");
                              }}
                            >
                              <Paperclip className="size-3.5" aria-hidden />
                              <span>{outboxText.composeAttachBtn}</span>
                            </Button>
                            <Button
                              type="button"
                              variant={bubble.mentionAll ? "secondary" : "ghost"}
                              size="sm"
                              disabled={isMultiTarget}
                              title={isMultiTarget ? outboxText.composeMultiTargetDisabledTitle : undefined}
                              aria-pressed={bubble.mentionAll}
                              onClick={() => updateBubble(bubble.id, { mentionAll: !bubble.mentionAll })}
                            >
                              <AtSign className="size-3.5" aria-hidden />
                              <span>{outboxText.composeMentionAllBtn}</span>
                            </Button>
                            <Button
                              type="button"
                              variant={bubble.quoteOpen || bubble.replyToMessageID ? "secondary" : "ghost"}
                              size="sm"
                              disabled={isMultiTarget}
                              title={isMultiTarget ? outboxText.composeMultiTargetDisabledTitle : undefined}
                              aria-pressed={bubble.quoteOpen || Boolean(bubble.replyToMessageID)}
                              onClick={() =>
                                updateBubble(bubble.id, {
                                  quoteOpen: !bubble.quoteOpen,
                                  ...(bubble.quoteOpen ? { replyToMessageID: "" } : {}),
                                })
                              }
                            >
                              <Quote className="size-3.5" aria-hidden />
                              <span>{outboxText.composeQuoteBtn}</span>
                            </Button>
                            <span className="flex-1" />
                            <span className="pr-1 text-[11px] text-faint tabular-nums">
                              {formatMessage(outboxText.composeBubbleChars, { count: bubble.content.length })}
                            </span>
                          </div>
                        </div>
                      );
                    })}

                    <button
                      type="button"
                      onClick={addBubble}
                      className="flex h-9 w-full items-center justify-center gap-1.5 rounded-card border border-dashed border-input bg-transparent text-xs font-medium text-sidebar-foreground transition-colors hover:border-ring hover:bg-sidebar/60 hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    >
                      <Plus className="size-3.5" aria-hidden />
                      <span>{outboxText.composeAddBubble}</span>
                    </button>
                  </div>
                )}
              </Field>
            </GuidedStep>

            <GuidedStep
              step={3}
              title={outboxText.composeStep3Title}
              description={outboxText.composeStep3Desc}
              status={st3}
              isLast
            >
              <Field label={outboxText.composeTimingAria} fieldKey="timing">
                {() => (
                  <SegmentedControl<TimingMode>
                    ariaLabel={outboxText.composeTimingAria}
                    value={timing}
                    onChange={(next) => {
                      setTiming(next);
                      if (next === "later" && !scheduledAt && quickPresets[0]) {
                        setScheduledAt(quickPresets[0].value);
                      }
                      setErrors((prev) => ({ ...prev, scheduledAt: undefined }));
                    }}
                    options={[
                      { value: "now", label: outboxText.composeTimingNow },
                      { value: "later", label: outboxText.composeTimingLater },
                    ]}
                  />
                )}
              </Field>

              {timing === "later" && (
                <Field
                  label={outboxText.composeScheduledTimeLabel}
                  fieldKey="scheduledAt"
                  required
                  error={errors.scheduledAt?.()}
                >
                  {(p) => (
                    <div className="grid gap-2">
                      <Input
                        {...p}
                        type="datetime-local"
                        value={scheduledAt}
                        onChange={(e) => {
                          setScheduledAt(e.target.value);
                          setErrors((prev) => ({ ...prev, scheduledAt: undefined }));
                        }}
                        className="w-full max-w-[240px] tabular-nums"
                      />
                      <div className="flex flex-wrap gap-1.5">
                        {quickPresets.map((preset) => {
                          const active = scheduledAt === preset.value;
                          return (
                            <button
                              key={preset.key}
                              type="button"
                              onClick={() => {
                                setScheduledAt(preset.value);
                                setErrors((prev) => ({ ...prev, scheduledAt: undefined }));
                              }}
                              className={cn(
                                "inline-flex h-7 items-center rounded-pill border px-2.5 text-xs transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                                active
                                  ? "border-primary bg-sidebar font-medium text-foreground"
                                  : "border-border bg-background text-muted-foreground hover:border-ring hover:text-foreground",
                              )}
                            >
                              {preset.label()}
                            </button>
                          );
                        })}
                      </div>
                    </div>
                  )}
                </Field>
              )}

              <div className="flex items-center gap-2 rounded-card bg-sidebar px-3 py-2.5 text-xs">
                <Send className="size-3.5 shrink-0 text-sidebar-foreground" aria-hidden />
                <span className="min-w-0 flex-1">
                  <strong className="font-semibold text-foreground">
                    {formatMessage(outboxText.composeCountSummary, {
                      targets: targets.length,
                      messages: filledBubbles.length,
                    })}
                  </strong>
                  <span className="text-sidebar-foreground">
                    {" · "}
                    {timing === "later" && scheduledAt
                      ? formatMessage(outboxText.composeSummaryLater, {
                          time: formatDateTime(fromLocalInput(scheduledAt)),
                        })
                      : outboxText.composeSummaryNow}
                  </span>
                </span>
              </div>

              {submitError != null && (
                <p
                  ref={submitErrorRef}
                  tabIndex={-1}
                  role="alert"
                  className="rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive"
                >
                  {errorMessage(submitError)}
                </p>
              )}
            </GuidedStep>
          </GuidedFormLayout>
        )}
      </AutomationWorkbenchLayout>

      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={outboxText.discardBroadcastTitle}
        description={outboxText.discardBroadcastDesc}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </>
  );
}
