import { useMutation } from "@tanstack/react-query";
import {
  CheckCircle2,
  FlaskConical,
  Info,
  Play,
  Send,
  XCircle,
} from "lucide-react";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { MessageFilterBadges } from "@/components/automations/message-filter-utils";
import { Dialog, DialogContent, DialogHeader } from "@/components/ui/dialog";
import { Badge, Code } from "@/components/ui/display";
import { Button } from "@/components/ui/button";
import { Field, Input, NativeSelect, Switch, Textarea } from "@/components/ui/form";
import {
  client,
  errorMessage,
  jsonObject,
  parseJSONObject,
  unwrap,
  type Automation,
  type Schemas,
} from "@/lib/api";
import { useChannels } from "@/lib/channels";
import { cn } from "@/lib/utils";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { useLocale } from "@/locales/runtime";
import { workbenchText } from "@/locales/workbench";

type TrialResp = Schemas["http.AutomationTrialResp"];
type TrialReq = Schemas["http.AutomationTrialReq"];
type TrialFormError =
  | { key: "trialErrChannelRequired" | "trialErrEventNameRequired" | "trialErrSessionRequired" }
  | { message: string };

function trialReplyModeLabel(mode: string): string {
  if (mode === "draft") return workbenchText.trialDeliveryDraft;
  if (mode === "send") return workbenchText.trialDeliverySend;
  return mode;
}

function defaultChannelID(task: Automation, channels: { id: string }[]): string {
  return task.sessionRules?.[0]?.channelID || channels[0]?.id || "";
}

function defaultSessionID(task: Automation): string {
  return task.sessionRules?.[0]?.sessionIDs?.[0] || "session_trial_1";
}

export function AutomationTrialDrawer({
  task,
  open,
  onOpenChange,
}: {
  task: Automation | undefined;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  useLocale();
  const channels = useChannels();
  const channelList = channels.data ?? [];

  const [channelID, setChannelID] = useState("");
  const [sessionID, setSessionID] = useState("session_trial_1");
  const [senderName, setSenderName] = useState<string | undefined>(undefined);
  const [senderID, setSenderID] = useState("contact_trial_1");
  const [content, setContent] = useState<string | undefined>(undefined);
  const [isMentionSelf, setIsMentionSelf] = useState(false);
  const [isSelf, setIsSelf] = useState(false);

  const [eventType, setEventType] = useState("");
  const [eventDataText, setEventDataText] = useState("{}");
  const [formError, setFormError] = useState<TrialFormError>();
  const [result, setResult] = useState<TrialResp>();

  const effectiveSenderName = senderName ?? workbenchText.trialDefaultSender;
  const effectiveContent = content ?? workbenchText.trialDefaultContent;
  const resolvedFormError = formError
    ? "key" in formError
      ? workbenchText[formError.key]
      : formError.message
    : undefined;

  const requestSeqRef = useRef(0);
  const activeTaskIDRef = useRef<string | undefined>(undefined);
  const openRef = useRef(open);
  openRef.current = open;
  activeTaskIDRef.current = open ? task?.id : undefined;

  const trialMutation = useMutation({
    mutationFn: async (vars: { body: TrialReq; taskID: string; seq: number }) =>
      unwrap<TrialResp>(
        client.POST("/api/v1/automations/{automationID}/trial", {
          params: { path: { automationID: vars.taskID } },
          body: vars.body,
        }),
      ),
    onSuccess: (resp, vars) => {
      if (!openRef.current || vars.seq !== requestSeqRef.current || vars.taskID !== activeTaskIDRef.current) {
        return;
      }
      setResult(resp);
      setFormError(undefined);
    },
    onError: (error, vars) => {
      if (!openRef.current || vars.seq !== requestSeqRef.current || vars.taskID !== activeTaskIDRef.current) {
        return;
      }
      setResult(undefined);
      setFormError({ message: errorMessage(error) });
    },
  });

  useEffect(() => {
    requestSeqRef.current += 1;
    setFormError(undefined);
    setResult(undefined);
    if (!open || !task) return;
    setChannelID(defaultChannelID(task, channelList));
    setSessionID(defaultSessionID(task));
    setSenderName(undefined);
    setSenderID("contact_trial_1");
    setContent(undefined);
    setIsMentionSelf(Boolean(task.messageFilters?.some((f) => f.mentionSelf)));
    setIsSelf(false);
    setEventType(task.events?.[0] ?? "");
    setEventDataText("{}");
  }, [open, task?.id, channelList.length]);

  if (!task) return null;

  const isEvent = task.trigger === "event";
  const isCurrentPending =
    trialMutation.isPending &&
    trialMutation.variables?.seq === requestSeqRef.current &&
    trialMutation.variables?.taskID === task.id;

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    setFormError(undefined);
    setResult(undefined);

    const trimmedChannel = channelID.trim();
    if (!trimmedChannel) {
      setFormError({ key: "trialErrChannelRequired" });
      return;
    }

    if (isEvent) {
      const trimmedType = eventType.trim();
      if (!trimmedType) {
        setFormError({ key: "trialErrEventNameRequired" });
        return;
      }
      let parsedData: Record<string, unknown> = {};
      try {
        parsedData = parseJSONObject(eventDataText, () => workbenchText.trialErrEventDataLabel);
      } catch (err) {
        setFormError({ message: errorMessage(err) });
        return;
      }
      const seq = ++requestSeqRef.current;
      trialMutation.mutate({
        taskID: task.id,
        seq,
        body: {
          event: {
            channelID: trimmedChannel,
            ...(sessionID.trim() ? { sessionID: sessionID.trim() } : {}),
            type: trimmedType,
            data: jsonObject(parsedData),
          },
        },
      });
      return;
    }

    const trimmedSession = sessionID.trim();
    if (!trimmedSession) {
      setFormError({ key: "trialErrSessionRequired" });
      return;
    }

    const seq = ++requestSeqRef.current;
    trialMutation.mutate({
      taskID: task.id,
      seq,
      body: {
        message: {
          channelID: trimmedChannel,
          sessionID: trimmedSession,
          senderName: effectiveSenderName.trim() || undefined,
          senderID: senderID.trim() || undefined,
          content: effectiveContent,
          isMentionSelf,
          isSelf,
        },
      },
    });
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent wide className="grid-rows-[auto_minmax(0,1fr)] overflow-hidden">
        <DialogHeader
          title={formatMessage(workbenchText.trialTitle, { name: task.name })}
          description={workbenchText.trialDesc}
        />
        <div className="grid min-h-0 gap-5 overflow-y-auto pr-1 min-[860px]:grid-cols-[minmax(0,0.95fr)_minmax(0,1.05fr)]">
          <form onSubmit={handleSubmit} className="grid content-start gap-3.5" noValidate>
            <div className="flex items-start gap-2 rounded-control border border-border bg-muted/60 px-3 py-2 text-xs text-foreground">
              <Info className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
              <div className="grid gap-1">
                <span>{workbenchText.trialNoSideEffects}</span>
                <span className="text-muted-foreground" data-trial-mcp-notice="">
                  {mcpText.trialMCPNotice}
                </span>
              </div>
            </div>

            <Field label={workbenchText.trialFieldChannel} required>
              {(p) =>
                channelList.length > 0 ? (
                  <NativeSelect
                    {...p}
                    value={channelID}
                    onChange={(e) => setChannelID(e.target.value)}
                  >
                    <option value="">{workbenchText.trialSelectChannel}</option>
                    {channelList.map((ch) => (
                      <option key={ch.id} value={ch.id}>
                        {ch.name || ch.id} ({ch.type})
                      </option>
                    ))}
                    {channelID && !channelList.some((ch) => ch.id === channelID) && (
                      <option value={channelID}>{channelID}</option>
                    )}
                  </NativeSelect>
                ) : (
                  <Input
                    {...p}
                    value={channelID}
                    onChange={(e) => setChannelID(e.target.value)}
                    placeholder="ch_..."
                    className="font-mono"
                  />
                )
              }
            </Field>

            <Field label={isEvent ? workbenchText.trialFieldSessionOptional : workbenchText.trialFieldSession} required={!isEvent}>
              {(p) => (
                <Input
                  {...p}
                  value={sessionID}
                  onChange={(e) => setSessionID(e.target.value)}
                  placeholder="session_trial_1"
                  className="font-mono"
                />
              )}
            </Field>

            {isEvent ? (
              <>
                <Field label={workbenchText.trialFieldEventName} required>
                  {(p) => (
                    <Input
                      {...p}
                      value={eventType}
                      onChange={(e) => setEventType(e.target.value)}
                      placeholder="slack.channel.archived"
                      className="font-mono"
                    />
                  )}
                </Field>
                <Field label={workbenchText.trialFieldEventPayload}>
                  {(p) => (
                    <Textarea
                      {...p}
                      rows={4}
                      value={eventDataText}
                      onChange={(e) => setEventDataText(e.target.value)}
                      className="font-mono text-xs"
                    />
                  )}
                </Field>
              </>
            ) : (
              <>
                <div className="grid items-start gap-3 sm:grid-cols-2">
                  <Field label={workbenchText.trialFieldSenderName}>
                    {(p) => (
                      <Input
                        {...p}
                        value={effectiveSenderName}
                        onChange={(e) => setSenderName(e.target.value)}
                        placeholder={workbenchText.trialDefaultSender}
                      />
                    )}
                  </Field>
                  <Field label={workbenchText.trialFieldSenderID}>
                    {(p) => (
                      <Input
                        {...p}
                        value={senderID}
                        onChange={(e) => setSenderID(e.target.value)}
                        placeholder="contact_trial_1"
                        className="font-mono"
                      />
                    )}
                  </Field>
                </div>

                <Field label={workbenchText.trialFieldContent}>
                  {(p) => (
                    <Textarea
                      {...p}
                      rows={4}
                      value={effectiveContent}
                      onChange={(e) => setContent(e.target.value)}
                      placeholder={workbenchText.trialContentPlaceholder}
                    />
                  )}
                </Field>

                <div className="flex flex-wrap gap-4">
                  <label className="flex items-center gap-2 text-xs text-foreground">
                    <Switch checked={isMentionSelf} onCheckedChange={setIsMentionSelf} />
                    <span>{workbenchText.trialContainsMention}</span>
                  </label>
                  <label className="flex items-center gap-2 text-xs text-foreground">
                    <Switch checked={isSelf} onCheckedChange={setIsSelf} />
                    <span>{workbenchText.trialFromSelf}</span>
                  </label>
                </div>

                {(task.messageFilters?.length ?? 0) > 0 && (
                  <div
                    data-trial-active-filters=""
                    className="grid gap-1.5 rounded-control border border-border-subtle bg-muted/40 px-3 py-2 text-xs"
                  >
                    <span className="font-medium text-muted-foreground">
                      {workbenchText.trialActiveFiltersLabel}
                    </span>
                    <div className="grid gap-1">
                      <MessageFilterBadges filters={task.messageFilters} />
                    </div>
                    {task.messageFilters?.some((f) => f.directOnly) && (
                      <p className="text-[11px] leading-relaxed text-muted-foreground">
                        {workbenchText.trialDirectOnlyHint}
                      </p>
                    )}
                  </div>
                )}
              </>
            )}

            {resolvedFormError && (
              <p role="alert" className="rounded-control border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive">
                {resolvedFormError}
              </p>
            )}

            <div className="flex items-center justify-end gap-2 pt-1">
              <Button type="button" variant="outline" size="sm" onClick={() => onOpenChange(false)}>
                {workbenchText.trialClose}
              </Button>
              <Button type="submit" size="sm" loading={isCurrentPending}>
                <Play className="size-3.5" aria-hidden />
                {workbenchText.trialRunBtn}
              </Button>
            </div>
          </form>

          <section
            aria-label={workbenchText.trialResultAria}
            className="grid content-start gap-4 rounded-card border border-border-subtle bg-muted/20 p-4"
          >
            {!result ? (
              <div className="flex min-h-48 flex-col items-center justify-center gap-2 text-center text-muted-foreground">
                <FlaskConical className="size-6 opacity-50" aria-hidden />
                <p className="text-sm font-medium text-foreground">{workbenchText.trialWaitingTitle}</p>
                <p className="max-w-xs text-xs">{workbenchText.trialWaitingDesc}</p>
              </div>
            ) : (
              <>
                <div className="flex flex-wrap items-center gap-2">
                  <Badge tone={result.matched ? "success" : "warning"}>
                    {result.matched ? workbenchText.trialMatched : workbenchText.trialNotMatched}
                  </Badge>
                  <Badge tone={result.executed ? "primary" : "neutral"}>
                    {result.executed ? workbenchText.trialExecuted : workbenchText.trialEvaluatedOnly}
                  </Badge>
                  <Badge tone="neutral">{result.actionKind}</Badge>
                </div>

                {result.summary && (
                  <p className="rounded-control border border-border-subtle bg-card px-3 py-2 text-xs text-foreground">
                    {result.summary}
                  </p>
                )}

                <div className="grid gap-2">
                  <h3 className="text-xs font-semibold text-foreground">{workbenchText.trialDecisionChain}</h3>
                  {result.steps && result.steps.length > 0 ? (
                    <ol className="grid gap-1.5">
                      {result.steps.map((step, index) => (
                        <li
                          key={`${step.step}-${index}`}
                          className="flex items-start gap-2 rounded-control border border-border-subtle bg-card px-2.5 py-2 text-xs"
                        >
                          {step.passed ? (
                            <CheckCircle2 className="mt-0.5 size-3.5 shrink-0 text-success" aria-hidden />
                          ) : (
                            <XCircle className="mt-0.5 size-3.5 shrink-0 text-destructive" aria-hidden />
                          )}
                          <div className="min-w-0 flex-1">
                            <div className="font-medium text-foreground">{step.step}</div>
                            {step.detail && (
                              <p className="mt-0.5 text-muted-foreground wrap-anywhere">{step.detail}</p>
                            )}
                          </div>
                        </li>
                      ))}
                    </ol>
                  ) : (
                    <p className="text-xs text-muted-foreground">{workbenchText.trialNoSteps}</p>
                  )}
                </div>

                <div className="grid gap-2">
                  <h3 className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
                    <Send className="size-3.5 text-muted-foreground" aria-hidden />
                    <span>{formatMessage(workbenchText.trialProposedReplies, { count: result.proposedReplies?.length ?? 0 })}</span>
                  </h3>
                  {result.proposedReplies && result.proposedReplies.length > 0 ? (
                    <div className="grid gap-2.5">
                      {result.proposedReplies.map((reply, idx) => (
                        <div
                          key={`${reply.tool}-${idx}`}
                          className="grid gap-2 rounded-control border border-border-subtle bg-card p-3"
                        >
                          <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                            <Badge tone={reply.mode === "send" ? "success" : "primary"}>
                              {trialReplyModeLabel(reply.mode)}
                            </Badge>
                            <span className="font-mono text-muted-foreground">{reply.tool}</span>
                            {reply.holdReason && (
                              <span className="text-warning">· {reply.holdReason}</span>
                            )}
                          </div>
                          {reply.targets && reply.targets.length > 0 && (
                            <div className="flex flex-wrap gap-1 text-[11px] text-muted-foreground">
                              {reply.targets.map((target, tIdx) => (
                                <span
                                  key={`${target.channelID}-${target.sessionID}-${tIdx}`}
                                  className="rounded bg-muted px-1.5 py-0.5 font-mono"
                                >
                                  {target.channelID} / {target.sessionID}
                                </span>
                              ))}
                            </div>
                          )}
                          {reply.contents && reply.contents.length > 0 && (
                            <div className="grid gap-1.5">
                              {reply.contents.map((bubble, bIdx) => (
                                <div
                                  key={bIdx}
                                  className={cn(
                                    "rounded-lg border border-primary/20 bg-primary/5 px-3 py-2 text-xs text-foreground",
                                  )}
                                >
                                  {bubble.replyToMessageID && (
                                    <div className="mb-1 border-l-2 border-primary/40 pl-2 text-[11px] text-muted-foreground">
                                      {formatMessage(workbenchText.outboxReplyQuote, { id: bubble.replyToMessageID })}
                                    </div>
                                  )}
                                  {bubble.content && <p className="whitespace-pre-wrap wrap-anywhere">{bubble.content}</p>}
                                  {bubble.mentions && bubble.mentions.length > 0 && (
                                    <div className="mt-1 flex flex-wrap gap-1">
                                      {bubble.mentions.map((m, mIdx) => (
                                        <Badge key={mIdx} tone="neutral" className="text-[10px]">
                                          @{m.all ? workbenchText.outboxMentionAll : m.name || m.contactID}
                                        </Badge>
                                      ))}
                                    </div>
                                  )}
                                  {bubble.media && bubble.media.length > 0 && (
                                    <div className="mt-1 flex flex-wrap gap-1.5 font-mono text-[11px] text-muted-foreground">
                                      {bubble.media.map((att, aIdx) => (
                                        <span key={aIdx}>
                                          {formatMessage(workbenchText.trialAttachmentPrefix, {
                                            name: att.name || att.url || att.type || workbenchText.outboxMediaFallback,
                                          })}
                                        </span>
                                      ))}
                                    </div>
                                  )}
                                </div>
                              ))}
                            </div>
                          )}
                          {reply.reason && (
                            <p className="text-[11px] text-muted-foreground">{reply.reason}</p>
                          )}
                        </div>
                      ))}
                    </div>
                  ) : (
                    <p className="text-xs text-muted-foreground">{workbenchText.trialNoProposedReplies}</p>
                  )}
                </div>

                {result.proposedActions && result.proposedActions.length > 0 && (
                  <div className="grid gap-2">
                    <h3 className="text-xs font-semibold text-foreground">
                      {formatMessage(workbenchText.trialProposedActions, { count: result.proposedActions.length })}
                    </h3>
                    <div className="grid gap-2">
                      {result.proposedActions.map((act, idx) => (
                        <div
                          key={`${act.tool}-${idx}`}
                          className="grid gap-1.5 rounded-control border border-border-subtle bg-card p-2.5"
                        >
                          <div className="flex items-center justify-between gap-2 text-xs">
                            <span className="font-mono font-medium text-foreground">{act.tool}</span>
                            {act.argsDigest && (
                              <span className="font-mono text-[10px] text-muted-foreground">
                                {act.argsDigest.slice(0, 12)}
                              </span>
                            )}
                          </div>
                          {act.args && (
                            <Code className="max-h-28 border-0 bg-muted text-[11px]">
                              {JSON.stringify(act.args, null, 2)}
                            </Code>
                          )}
                        </div>
                      ))}
                    </div>
                  </div>
                )}
              </>
            )}
          </section>
        </div>
      </DialogContent>
    </Dialog>
  );
}
