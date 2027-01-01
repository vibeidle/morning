import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { Check, FileText, Folder, Plus, Sparkles, Zap } from "lucide-react";
import { useMemo, useRef, useState, type FormEvent } from "react";
import { toast } from "sonner";
import { AutomationWorkbenchLayout } from "@/components/automations/automation-shell";
import {
  GuidedFormLayout,
  GuidedStep,
  GuidedSuccessPanel,
  computeStepStatuses,
  scheduleElementFocus,
  scheduleFirstInvalidFieldFocus,
} from "@/components/automations/guided-form";
import { DetailBackBreadcrumb } from "@/components/automations/workbench-ui";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { BotAvatarPicker } from "@/components/bots/bot-avatar-picker";
import { MCPBindingEditor } from "@/components/mcp/binding-editor";
import { PromptInput } from "@/components/prompt-input";
import { Button } from "@/components/ui/button";
import { DirtyLeaveDialog, useDirtyLeaveGuard } from "@/components/ui/dirty-leave-guard";
import { Field, FormAdvancedSection, Input } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Bot, type MCPBinding } from "@/lib/api";
import {
  MAX_BOT_NAME_RUNES,
  botKeys,
  botSoulPath,
  formatBotSoulDisplayPath,
} from "@/lib/bots";
import { formatBotAvatarPreset, randomBotAvatarPreset } from "@/lib/bot-avatar";
import { isBindableMCPServer, mcpKeys, mcpServersQuery } from "@/lib/mcp";
import { formatPromptPlainText } from "@/lib/prompt-mentions";
import { modShortcut } from "@/lib/platform";
import { cn } from "@/lib/utils";
import { botsText } from "@/locales/bots";
import { formatMessage } from "@/locales/format-message";
import { mcpText } from "@/locales/mcp";
import { liveCopy } from "@/locales/operations-copy";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

type FieldKey = "name" | "intro";
type FieldErrors = Partial<Record<FieldKey, () => string>>;

interface RoleStarter {
  key: "minutes" | "customer" | "patrol";
  label: () => string;
  intro: () => string;
  rules: () => [string, string, string];
}

const ROLE_STARTERS: readonly RoleStarter[] = [
  {
    key: "minutes",
    label: () => botsText.roleMinutesLabel,
    intro: () => botsText.roleMinutesIntro,
    rules: () => [botsText.roleMinutesRule1, botsText.roleMinutesRule2, botsText.roleMinutesRule3],
  },
  {
    key: "customer",
    label: () => botsText.roleCustomerLabel,
    intro: () => botsText.roleCustomerIntro,
    rules: () => [botsText.roleCustomerRule1, botsText.roleCustomerRule2, botsText.roleCustomerRule3],
  },
  {
    key: "patrol",
    label: () => botsText.rolePatrolLabel,
    intro: () => botsText.rolePatrolIntro,
    rules: () => [botsText.rolePatrolRule1, botsText.rolePatrolRule2, botsText.rolePatrolRule3],
  },
];

function buildSoulMarkdown(name: string, intro: string, rules: readonly string[]): string {
  const heading = name.trim() || botsText.previewUnnamed;
  const body = intro.trim();
  const bulletLines = rules.map((r) => `- ${r}`).join("\n");
  return `# ${heading}\n\n${body}\n\n## ${botsText.soulWorkingStyleHeading}\n${bulletLines}\n`;
}

export default function BotNewPage() {
  const locale = useLocale();
  const zh = locale === "zh-Hans";
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const [name, setName] = useState("");
  const [initialAvatar] = useState(() => formatBotAvatarPreset(randomBotAvatarPreset()));
  const [avatar, setAvatar] = useState(initialAvatar);
  const [intro, setIntro] = useState("");
  const [mcpBindings, setMcpBindings] = useState<MCPBinding[]>([]);
  const [mcpValidationTriggered, setMcpValidationTriggered] = useState(false);
  const [mcpSectionOpen, setMcpSectionOpen] = useState(false);
  const [errors, setErrors] = useState<FieldErrors>({});
  const [submitError, setSubmitError] = useState<unknown>(null);
  const [createdBot, setCreatedBot] = useState<Bot | null>(null);
  const submitErrorRef = useRef<HTMLParagraphElement>(null);

  const mcpServers = useQuery(mcpServersQuery());
  const servers = useMemo(() => mcpServers.data ?? [], [mcpServers.data]);
  const bindableServers = useMemo(() => servers.filter((s) => isBindableMCPServer(s)), [servers]);
  const hasBindableServers = bindableServers.length > 0;

  const trimmedName = name.trim();
  const trimmedIntro = intro.trim();
  const nameRuneCount = Array.from(trimmedName).length;

  const matchedRole = ROLE_STARTERS.find((r) => r.intro() === trimmedIntro);
  const workingRules: readonly string[] = matchedRole
    ? matchedRole.rules()
    : [botsText.soulDefaultRule1, botsText.soulDefaultRule2, botsText.soulDefaultRule3];

  const dirty = !createdBot && Boolean(trimmedName || trimmedIntro || mcpBindings.length > 0 || avatar !== initialAvatar);
  const leaveGuard = useDirtyLeaveGuard(dirty);

  const mcpErrorByServerID = useMemo(() => {
    const map = new Map<string, string>();
    for (const item of mcpBindings) {
      if (!item.allTools && (item.tools?.length ?? 0) === 0) {
        map.set(item.serverID, mcpText.bindingSelectAtLeastOneTool);
      }
    }
    return map;
  }, [mcpBindings, locale]);

  const createMutation = useMutation({
    mutationFn: () => {
      const soul = buildSoulMarkdown(trimmedName, trimmedIntro, workingRules);
      const normalizedBindings = mcpBindings.map((item) =>
        item.allTools
          ? { serverID: item.serverID, allTools: true }
          : { serverID: item.serverID, allTools: false, tools: Array.from(new Set(item.tools ?? [])) },
      );
      return unwrap<Bot>(
        client.POST("/api/v1/bots", {
          body: {
            name: trimmedName,
            avatar,
            soul,
            ...(normalizedBindings.length > 0 ? { mcpBindings: normalizedBindings } : {}),
          },
        }),
      );
    },
    onSuccess: (created) => {
      setCreatedBot(created);
      setSubmitError(null);
      void queryClient.invalidateQueries({ queryKey: botKeys.all() });
      void queryClient.invalidateQueries({ queryKey: mcpKeys.all() });
      toast.success(liveCopy(() => formatMessage(botsText.botCreatedToast, { name: created.name })));
    },
    onError: (err) => {
      setSubmitError(err);
      scheduleElementFocus(submitErrorRef);
    },
  });

  const validate = (): FieldErrors => {
    const next: FieldErrors = {};
    if (!trimmedName) {
      next.name = () => botsText.errNameRequired;
    } else if (nameRuneCount > MAX_BOT_NAME_RUNES) {
      next.name = () => botsText.errNameTooLong;
    }
    if (!trimmedIntro) {
      next.intro = () => botsText.errIntroRequired;
    }
    return next;
  };

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setSubmitError(null);
    const found = validate();
    setErrors(found);
    if (Object.keys(found).length > 0) {
      scheduleFirstInvalidFieldFocus(event.currentTarget, Object.keys(found));
      return;
    }
    if (mcpErrorByServerID.size > 0) {
      setMcpValidationTriggered(true);
      setMcpSectionOpen(true);
      return;
    }
    createMutation.mutate();
  };

  const [st1, st2] = computeStepStatuses([
    nameRuneCount >= 1 && nameRuneCount <= MAX_BOT_NAME_RUNES,
    Boolean(trimmedIntro),
  ]);

  const footerSummary = (() => {
    if (!trimmedName) return { text: botsText.footerSummaryNeedName, isError: true };
    if (nameRuneCount > MAX_BOT_NAME_RUNES) return { text: botsText.errNameTooLong, isError: true };
    if (!trimmedIntro) return { text: botsText.footerSummaryNeedIntro, isError: true };
    return {
      text: formatMessage(botsText.footerSummaryReady, { name: trimmedName }),
      isError: false,
    };
  })();

  const backToBots = () => {
    void navigate({ to: "/bots" });
  };

  const goLater = () => {
    leaveGuard.allowNextNavigation();
    void navigate({ to: "/bots" });
  };

  const goCreateRule = () => {
    leaveGuard.allowNextNavigation();
    if (createdBot) {
      void navigate({ to: "/automations/new", search: { botID: createdBot.id } });
    } else {
      void navigate({ to: "/automations/new", search: {} });
    }
  };

  return (
    <>
      <AutomationWorkbenchLayout
        activeView="bots"
        mode="create"
        headerTitle={botsText.newBotTitle}
        headerBreadcrumb={
          <DetailBackBreadcrumb
            listLabel={workbenchText.navBots}
            title={botsText.newBotTitle}
            onBack={backToBots}
          />
        }
      >
        {createdBot ? (
          <GuidedSuccessPanel
            ariaLabel={botsText.doneAria}
            icon={<BotAvatar id={createdBot.id} avatar={createdBot.avatar || avatar} name={createdBot.name} size="lg" />}
            title={formatMessage(botsText.doneTitle, { name: createdBot.name })}
            description={formatMessage(botsText.doneDesc, {
              path: formatBotSoulDisplayPath(botSoulPath(createdBot)),
            })}
            actions={
              <>
                <Button type="button" variant="outline" size="sm" onClick={goLater}>
                  {botsText.doneLaterBtn}
                </Button>
                <Button type="button" size="sm" onClick={goCreateRule}>
                  <Plus className="size-3.5" aria-hidden />
                  <span>{botsText.doneCreateRuleBtn}</span>
                </Button>
              </>
            }
          />
        ) : (
          <GuidedFormLayout
            ariaLabel={botsText.formAriaCreate}
            title={botsText.newBotTitle}
            description={botsText.newBotSubtitle}
            onSubmit={handleSubmit}
            submitEnabled={!createMutation.isPending}
            previewAriaLabel={botsText.previewAria}
            previewTitle={botsText.previewTitle}
            previewMeta={botsText.previewMeta}
            preview={
              <>
                <div className="min-w-0 overflow-hidden rounded-card border border-border-subtle bg-card">
                  <div className="flex min-w-0 items-center gap-1.5 border-b border-border-subtle bg-sidebar/70 px-3 py-2 text-[11.5px] text-muted-foreground">
                    <Folder className="size-3.5 shrink-0" aria-hidden />
                    <span className="min-w-0 truncate">
                      {botsText.previewPathPrefix}
                      {botsText.previewPathPending}
                      {" / "}
                      <span className="font-mono font-semibold text-foreground">SOUL</span>
                    </span>
                  </div>
                  <div className="grid max-h-[420px] min-w-0 grid-cols-[minmax(0,1fr)] gap-1.5 overflow-y-auto px-3.5 py-3 text-xs leading-relaxed">
                    <div className="flex min-w-0 items-center gap-2.5">
                      <BotAvatar avatar={avatar} name={trimmedName} size="md" />
                      <div
                        className={cn(
                          "min-w-0 wrap-anywhere text-sm font-bold",
                          trimmedName ? "text-foreground" : "text-faint",
                        )}
                      >
                        # {trimmedName || botsText.previewUnnamed}
                      </div>
                    </div>
                    {trimmedIntro ? (
                      <p className="min-w-0 whitespace-pre-line wrap-anywhere text-foreground/90">{formatPromptPlainText(trimmedIntro)}</p>
                    ) : (
                      <p className="min-w-0 wrap-anywhere text-faint">{botsText.previewIntroEmpty}</p>
                    )}
                    <div className="mt-1.5 min-w-0 font-semibold text-foreground">
                      ## {botsText.soulWorkingStyleHeading}
                    </div>
                    <ul className="grid min-w-0 gap-1 pl-3 text-foreground/85">
                      {workingRules.map((rule, idx) => (
                        <li key={idx} className="list-disc wrap-anywhere">
                          {rule}
                        </li>
                      ))}
                    </ul>
                  </div>
                </div>

                <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-2 rounded-card bg-sidebar p-3 text-xs leading-relaxed text-sidebar-foreground">
                  <span className="min-w-0 font-semibold text-foreground">{botsText.afterCreateTitle}</span>
                  <div className="flex min-w-0 items-start gap-2">
                    <Folder className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                    <span className="min-w-0 wrap-anywhere">{botsText.afterCreateLibrary}</span>
                  </div>
                  <div className="flex min-w-0 items-start gap-2">
                    <Zap className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                    <span className="min-w-0 wrap-anywhere">{botsText.afterCreateRules}</span>
                  </div>
                </div>
              </>
            }
            footer={
              <>
                <Button type="button" variant="ghost" size="sm" disabled={createMutation.isPending} onClick={backToBots}>
                  {shared.cancel}
                </Button>
                <span
                  className={cn(
                    "min-w-0 flex-1 truncate text-right text-xs",
                    footerSummary.isError ? "text-destructive" : "text-muted-foreground",
                  )}
                >
                  {footerSummary.text}
                </span>
                <Button type="submit" loading={createMutation.isPending} disabled={createMutation.isPending}>
                  <span>{botsText.createBot}</span>
                  <kbd aria-hidden="true" className="ml-0.5 rounded bg-primary-foreground/15 px-1 py-0.5 font-mono text-[10px] opacity-85">
                    {modShortcut("↵")}
                  </kbd>
                </Button>
              </>
            }
          >
            <GuidedStep
              step={1}
              title={botsText.stepIdentityTitle}
              description={botsText.stepIdentityDesc}
              status={st1}
            >
              <div className="flex items-start gap-4">
                <span data-bot-avatar-preview="">
                  <BotAvatarPicker name={trimmedName} value={avatar} onChange={setAvatar} />
                </span>
                <div className="grid min-w-0 flex-1 gap-4">
                  <Field
                    label={botsText.nameLabel}
                    fieldKey="name"
                    required
                    error={errors.name?.()}
                    hint={trimmedName ? botsText.nameHintFilled : botsText.nameHintEmpty}
                  >
                    {(p) => (
                      <Input
                        {...p}
                        placeholder={botsText.namePlaceholder}
                        value={name}
                        onChange={(e) => {
                          setName(e.target.value);
                          setErrors((prev) => ({ ...prev, name: undefined }));
                        }}
                      />
                    )}
                  </Field>
                </div>
              </div>
            </GuidedStep>

            <GuidedStep
              step={2}
              title={botsText.stepIntroTitle}
              description={botsText.stepIntroDesc}
              status={st2}
              isLast
            >
              <div className="grid gap-2">
                <span className="text-xs font-medium text-foreground">{botsText.roleStarterLabel}</span>
                <div className="flex flex-wrap gap-1.5">
                  {ROLE_STARTERS.map((role) => {
                    const active = matchedRole?.key === role.key;
                    return (
                      <button
                        key={role.key}
                        type="button"
                        aria-pressed={active}
                        onClick={() => {
                          setIntro(role.intro());
                          setErrors((prev) => ({ ...prev, intro: undefined }));
                        }}
                        className={cn(
                          "inline-flex h-7 items-center gap-1.5 rounded-card border px-2.5 text-xs whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                          active
                            ? "border-primary bg-sidebar font-medium text-foreground"
                            : "border-border bg-background text-foreground hover:border-ring",
                        )}
                      >
                        {active ? (
                          <Check className="size-3.5 shrink-0" aria-hidden />
                        ) : (
                          <Sparkles className="size-3.5 shrink-0 text-faint" aria-hidden />
                        )}
                        <span>{role.label()}</span>
                      </button>
                    );
                  })}
                </div>
                <p className="text-xs text-muted-foreground">{botsText.roleStarterHint}</p>
              </div>

              <Field
                label={botsText.introLabel}
                fieldKey="intro"
                required
                error={errors.intro?.()}
                hint={
                  <span className="inline-flex items-center gap-1.5">
                    <FileText className="size-3.5 shrink-0" aria-hidden />
                    <span>{botsText.introSoulHint}</span>
                  </span>
                }
              >
                {(p) => (
                  <PromptInput
                    {...p}
                    minRows={6}
                    ariaLabel={botsText.introLabel}
                    placeholder={botsText.introPlaceholder}
                    value={intro}
                    onChange={(nextValue) => {
                      setIntro(nextValue);
                      setErrors((prev) => ({ ...prev, intro: undefined }));
                    }}
                  />
                )}
              </Field>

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

            {hasBindableServers && (
              <div className="mt-4" data-bot-new-mcp="">
                <FormAdvancedSection
                  title={zh ? "外部 MCP 工具（可选）" : "External MCP tools (optional)"}
                  summary={
                    mcpBindings.length > 0
                      ? zh
                        ? `已绑定 ${mcpBindings.length} 个服务器`
                        : `${mcpBindings.length} ${mcpBindings.length === 1 ? "server" : "servers"} bound`
                      : zh
                        ? "未配置"
                        : "Not configured"
                  }
                  open={mcpSectionOpen}
                  onOpenChange={setMcpSectionOpen}
                >
                  <MCPBindingEditor
                    value={mcpBindings}
                    onChange={(next) => {
                      setMcpBindings(next);
                      setSubmitError(null);
                    }}
                    servers={servers}
                    disabled={createMutation.isPending}
                    errorByServerID={mcpValidationTriggered ? mcpErrorByServerID : undefined}
                    onManageServersHref="/ai/mcp"
                  />
                </FormAdvancedSection>
              </div>
            )}
          </GuidedFormLayout>
        )}
      </AutomationWorkbenchLayout>

      <DirtyLeaveDialog
        open={leaveGuard.open}
        title={botsText.discardDraftTitle}
        description={botsText.discardDraftDesc}
        onConfirmLeave={leaveGuard.confirmLeave}
        onStay={leaveGuard.stay}
      />
    </>
  );
}
