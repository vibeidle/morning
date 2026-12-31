import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { toast } from "sonner";
import { CopyButton } from "@/components/common";
import { Button } from "@/components/ui/button";
import { ErrorState, LoadError, Skeleton } from "@/components/ui/display";
import { Field, FormRow, NativeSelect } from "@/components/ui/form";
import {
  adminAPIKeysSummaryQuery,
  adminKeys,
  adminLANSharingQuery,
  adminMCPSkillQuery,
} from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type APIKey, type Schemas } from "@/lib/api";
import { copyTextToClipboard } from "@/lib/clipboard";
import { cn } from "@/lib/utils";
import { adminSystemChinese, adminSystemEnglish } from "@/locales/admin-system";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { SettingsRow } from "./general-panel";

type MCPMode = "full" | "compact";

function trimOrigin(url?: string): string {
  return (url ?? "").trim().replace(/\/+$/, "");
}

function isLoopbackHostname(hostname: string): boolean {
  const normalized = hostname.trim().toLowerCase();
  return (
    normalized === "" ||
    normalized === "127.0.0.1" ||
    normalized === "localhost" ||
    normalized === "::1" ||
    normalized === "[::1]"
  );
}

function isLoopbackOrigin(origin: string): boolean {
  try {
    return isLoopbackHostname(new URL(origin).hostname);
  } catch {
    return false;
  }
}

function collectMCPBaseURLs(sharing: Schemas["http.LANSharingResp"]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  const push = (raw?: string) => {
    const value = trimOrigin(raw);
    if (!value || seen.has(value)) return;
    seen.add(value);
    out.push(value);
  };
  push(sharing.localURL);
  push(sharing.publicURL);
  for (const lan of sharing.lanURLs ?? []) {
    push(lan);
  }
  return out;
}

function defaultMCPBaseURL(
  sharing: Schemas["http.LANSharingResp"],
  candidates: string[],
  hostname: string,
): string {
  if (candidates.length === 0) return "";
  const local = trimOrigin(sharing.localURL);
  const pub = trimOrigin(sharing.publicURL);
  const lanFirst = (sharing.lanURLs ?? []).map(trimOrigin).find(Boolean) ?? "";
  if (!isLoopbackHostname(hostname)) {
    if (pub && candidates.includes(pub) && !isLoopbackOrigin(pub)) return pub;
    if (lanFirst && candidates.includes(lanFirst)) return lanFirst;
    if (pub && candidates.includes(pub)) return pub;
    return candidates[0];
  }
  if (local && candidates.includes(local)) return local;
  if (pub && candidates.includes(pub)) return pub;
  if (lanFirst && candidates.includes(lanFirst)) return lanFirst;
  return candidates[0];
}

function buildSetupPrompt(
  copy: typeof adminSystemEnglish,
  baseURL: string,
  mode: MCPMode,
  apiKey: string,
): string {
  const endpoint = `${baseURL}${mode === "compact" ? "/mcp/compact" : "/mcp"}`;
  const alternate = `${baseURL}${mode === "compact" ? "/mcp" : "/mcp/compact"}`;
  const alternateNote = mode === "compact" ? copy.mcpPromptAlternateFull : copy.mcpPromptAlternateCompact;
  return [
    copy.mcpPromptIntro,
    formatMessage(copy.mcpPromptEndpointLine, { endpoint }),
    formatMessage(copy.mcpPromptAlternateLine, { alternate, alternateNote }),
    formatMessage(copy.mcpPromptAuthLine, { key: apiKey }),
    copy.mcpPromptProxyLine,
    copy.mcpPromptSkillLine,
  ].join("\n");
}

export function MCPGatewaySection({ initial }: { initial: Schemas["http.LANSharingResp"] }) {
  const copy = useLocale() === "zh-Hans" ? adminSystemChinese : adminSystemEnglish;
  const queryClient = useQueryClient();
  const sharingQuery = useQuery(adminLANSharingQuery(initial));
  const sharing = sharingQuery.data;
  const httpReady = Boolean(sharing.httpEnabled && sharing.listening);

  const [mode, setMode] = useState<MCPMode>("full");
  const [selectedOrigin, setSelectedOrigin] = useState<string>("");
  const [selectedKeyID, setSelectedKeyID] = useState<string | null>(null);
  const [createdKey, setCreatedKey] = useState<APIKey | null>(null);
  const [copyingSkill, setCopyingSkill] = useState(false);

  const keysQuery = useQuery({
    ...adminAPIKeysSummaryQuery(),
    enabled: httpReady,
  });

  const createKey = useMutation({
    mutationFn: () =>
      unwrap<APIKey>(
        client.POST("/api/v1/apikeys", {
          body: { name: "MCP", admin: true },
        }),
      ),
    onSuccess: (created) => {
      setCreatedKey(created);
      if (created.id) {
        setSelectedKeyID(created.id);
      }
      queryClient.setQueryData<APIKey[]>(adminKeys.apiKeysSummary(), (current) => {
        const list = current ?? [];
        if (created.id && list.some((item) => item.id === created.id)) {
          return list.map((item) => (item.id === created.id ? created : item));
        }
        return [created, ...list];
      });
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
      toast.success(copy.mcpKeyCreated);
    },
    onError: (err) => {
      toast.error(errorMessage(err));
    },
  });

  const candidates = httpReady ? collectMCPBaseURLs(sharing) : [];
  const hostname = typeof window !== "undefined" ? window.location.hostname : "";
  const effectiveOrigin =
    selectedOrigin && candidates.includes(selectedOrigin)
      ? selectedOrigin
      : defaultMCPBaseURL(sharing, candidates, hostname);
  const endpointURL = effectiveOrigin ? `${effectiveOrigin}${mode === "compact" ? "/mcp/compact" : "/mcp"}` : "";

  const mergedKeys: APIKey[] = (() => {
    const base = keysQuery.data ?? [];
    if (!createdKey) return base;
    if (createdKey.id && base.some((item) => item.id === createdKey.id)) {
      return base;
    }
    return [createdKey, ...base];
  })();
  const activeAdminKeys = mergedKeys.filter((item) => Boolean(item.admin) && item.status === 1 && Boolean(item.key));

  const autoSelectedMCPKey = activeAdminKeys.find((item) => !item.readOnly && item.name === "MCP");
  const effectiveKey =
    selectedKeyID === null
      ? autoSelectedMCPKey
      : selectedKeyID === ""
        ? undefined
        : (activeAdminKeys.find((item) => item.id === selectedKeyID) ?? autoSelectedMCPKey);
  const effectiveKeyID = effectiveKey?.id ?? "";
  const canCopyPrompt = httpReady && Boolean(effectiveOrigin) && Boolean(effectiveKey?.key);

  const handleCopyPrompt = async () => {
    if (!canCopyPrompt || !effectiveKey?.key) return;
    try {
      const prompt = buildSetupPrompt(copy, effectiveOrigin, mode, effectiveKey.key);
      await copyTextToClipboard(prompt);
      toast.success(copy.mcpPromptCopied);
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const handleCopySkill = async () => {
    if (copyingSkill) return;
    setCopyingSkill(true);
    try {
      const resp = await queryClient.fetchQuery(adminMCPSkillQuery());
      await copyTextToClipboard(resp.content);
      toast.success(copy.mcpSkillCopied);
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setCopyingSkill(false);
    }
  };

  const modeOptions: { value: MCPMode; label: string }[] = [
    { value: "full", label: copy.mcpModeFull },
    { value: "compact", label: copy.mcpModeCompact },
  ];

  return (
    <SettingsRow
      title={copy.mcpTitle}
      description={copy.mcpHint}
      control={
        <>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={copyingSkill}
            onClick={() => { void handleCopySkill(); }}
          >
            {copy.mcpCopySkill}
          </Button>
          <Button
            type="button"
            size="sm"
            disabled={!canCopyPrompt}
            onClick={() => { void handleCopyPrompt(); }}
          >
            {copy.mcpCopyPrompt}
          </Button>
        </>
      }
    >
      {!httpReady ? (
        <p className="text-xs text-muted-foreground">{copy.mcpGatewayOffNotice}</p>
      ) : (
        <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-4 pt-1">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs font-medium text-muted-foreground">{copy.mcpModeLabel}</span>
            <div
              role="radiogroup"
              aria-label={copy.mcpModeLabel}
              className="inline-flex items-center gap-0.5 rounded-control bg-seg-track p-0.5"
            >
              {modeOptions.map((option) => {
                const active = mode === option.value;
                return (
                  <button
                    key={option.value}
                    type="button"
                    role="radio"
                    aria-checked={active}
                    onClick={() => setMode(option.value)}
                    className={cn(
                      "rounded-[4px] px-3 py-1 text-sm transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                      active ? "bg-card font-medium text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {option.label}
                  </button>
                );
              })}
            </div>
          </div>

          <FormRow cols={2}>
            <Field
              label={copy.mcpAddressLabel}
              hint={
                endpointURL ? (
                  <span className="inline-flex max-w-full items-center gap-1 rounded-control border bg-muted/60 px-2 py-0.5 text-xs">
                    <code className="break-all font-mono text-foreground">{endpointURL}</code>
                    <CopyButton value={endpointURL} label={copy.mcpEndpointLabel} className="size-6 shrink-0" />
                  </span>
                ) : (
                  copy.mcpNoReachableAddress
                )
              }
            >
              {(props) => (
                <NativeSelect
                  {...props}
                  aria-label={copy.mcpAddressLabel}
                  value={effectiveOrigin}
                  disabled={candidates.length === 0}
                  onChange={(event) => setSelectedOrigin(event.target.value)}
                >
                  {candidates.length === 0 ? (
                    <option value="">{copy.mcpNoReachableAddress}</option>
                  ) : (
                    candidates.map((origin) => (
                      <option key={origin} value={origin}>
                        {origin}
                      </option>
                    ))
                  )}
                </NativeSelect>
              )}
            </Field>

            <Field label={copy.mcpKeyLabel} hint={copy.mcpKeyHint}>
              {(props) =>
                keysQuery.isPending && activeAdminKeys.length === 0 ? (
                  <Skeleton className="h-8 w-full" />
                ) : keysQuery.error && activeAdminKeys.length === 0 ? (
                  <LoadError resource="keys" error={keysQuery.error} onRetry={() => keysQuery.refetch()} />
                ) : (
                  <div className="flex flex-wrap items-center gap-2">
                    <NativeSelect
                      {...props}
                      aria-label={copy.mcpKeyLabel}
                      value={effectiveKeyID}
                      onChange={(event) => setSelectedKeyID(event.target.value)}
                      className="min-w-40 flex-1"
                    >
                      <option value="">{copy.mcpKeyPlaceholder}</option>
                      {activeAdminKeys.map((item) => (
                        <option key={item.id ?? item.key} value={item.id ?? ""}>
                          {item.readOnly
                            ? `${item.name || item.id} (${copy.mcpReadOnlyTag})`
                            : (item.name || item.id)}
                        </option>
                      ))}
                    </NativeSelect>
                    <Button
                      type="button"
                      variant={effectiveKey ? "outline" : "default"}
                      size="sm"
                      disabled={createKey.isPending}
                      onClick={() => createKey.mutate()}
                    >
                      {createKey.isPending ? copy.mcpCreatingKey : copy.mcpCreateKey}
                    </Button>
                  </div>
                )
              }
            </Field>
          </FormRow>

          {createKey.error && <ErrorState error={createKey.error} />}
        </div>
      )}
    </SettingsRow>
  );
}
