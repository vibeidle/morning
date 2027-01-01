import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { KeyRound } from "lucide-react";
import { useRef, useState } from "react";
import { toast } from "sonner";
import { CopyButton } from "@/components/common";
import { Button } from "@/components/ui/button";
import { ErrorState, LoadError, Skeleton } from "@/components/ui/display";
import {
  adminAPIKeysSummaryQuery,
  adminKeys,
  adminLANSharingQuery,
} from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type APIKey, type Schemas } from "@/lib/api";
import { copyTextToClipboard } from "@/lib/clipboard";
import { cn } from "@/lib/utils";
import { adminSystemChinese, adminSystemEnglish } from "@/locales/admin-system";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import {
  dedupeOrigins,
  isLoopbackHostname,
  isLoopbackOrigin,
  SettingsRow,
  trimOrigin,
} from "./general-panel";

type MCPMode = "full" | "on-demand";

function mcpPathSuffix(mode: MCPMode): string {
  return mode === "on-demand" ? "/mcp?tools=on-demand" : "/mcp";
}

function defaultMCPBaseURL(
  sharing: Schemas["http.LANSharingResp"],
  hostname: string,
): string {
  const candidates = dedupeOrigins([sharing.localURL, sharing.publicURL, ...(sharing.lanURLs ?? [])]);
  if (candidates.length === 0) return "";
  const local = trimOrigin(sharing.localURL);
  const pub = trimOrigin(sharing.publicURL);
  const lanFirst = dedupeOrigins(sharing.lanURLs ?? [])[0] ?? "";
  if (!isLoopbackHostname(hostname)) {
    const remoteCandidates = dedupeOrigins([sharing.publicURL, ...(sharing.lanURLs ?? [])]).filter(
      (origin) => !isLoopbackOrigin(origin),
    );
    return remoteCandidates[0] ?? "";
  }
  if (local && candidates.includes(local)) return local;
  if (pub && candidates.includes(pub)) return pub;
  if (lanFirst && candidates.includes(lanFirst)) return lanFirst;
  return candidates[0];
}

function buildSetupPrompt(
  copy: typeof adminSystemEnglish,
  sharing: Schemas["http.LANSharingResp"],
  baseURL: string,
  mode: MCPMode,
  apiKey: string,
): string {
  const suffix = mcpPathSuffix(mode);
  const alternateSuffix = mcpPathSuffix(mode === "on-demand" ? "full" : "on-demand");
  const endpoint = `${baseURL}${suffix}`;
  const alternate = `${baseURL}${alternateSuffix}`;
  const alternateNote = mode === "on-demand" ? copy.mcpPromptAlternateFull : copy.mcpPromptAlternateOnDemand;
  const skillURL = `${baseURL}/SKILL.md`;

  const lines = [
    copy.mcpPromptIntro,
    formatMessage(copy.mcpPromptEndpointLine, { endpoint }),
    formatMessage(copy.mcpPromptAlternateLine, { alternate, alternateNote }),
  ];

  if (sharing.enabled) {
    const remoteOrigins = dedupeOrigins([sharing.publicURL, ...(sharing.lanURLs ?? [])]).filter(
      (origin) => !isLoopbackOrigin(origin) && origin !== baseURL,
    );
    if (remoteOrigins.length > 0) {
      const remoteEndpoints = remoteOrigins.map((origin) => `${origin}${suffix}`).join(", ");
      lines.push(formatMessage(copy.mcpPromptRemoteEndpointsLine, { endpoints: remoteEndpoints }));
    }
  }

  lines.push(
    formatMessage(copy.mcpPromptAuthLine, { key: apiKey }),
    formatMessage(copy.mcpPromptSkillLine, { skillURL }),
    copy.mcpPromptProxyLine,
  );
  return lines.join("\n");
}

export function MCPGatewaySection({ initial }: { initial: Schemas["http.LANSharingResp"] }) {
  const copy = useLocale() === "zh-Hans" ? adminSystemChinese : adminSystemEnglish;
  const queryClient = useQueryClient();
  const sharingQuery = useQuery(adminLANSharingQuery(initial));
  const sharing = sharingQuery.data;
  const httpReady = Boolean(sharing.httpEnabled && sharing.listening);

  const [mode, setMode] = useState<MCPMode>("full");
  const creatingRef = useRef(false);

  const keysQuery = useQuery({
    ...adminAPIKeysSummaryQuery(),
    enabled: httpReady,
  });

  const hostname = typeof window !== "undefined" ? window.location.hostname : "";
  const effectiveOrigin = httpReady ? defaultMCPBaseURL(sharing, hostname) : "";
  const endpointURL = effectiveOrigin ? `${effectiveOrigin}${mcpPathSuffix(mode)}` : "";

  const activeRevocableAdminKeys = (keysQuery.data ?? []).filter(
    (item) => Boolean(item.admin) && item.status === 1 && !item.readOnly && Boolean(item.key),
  );
  const activeKey =
    activeRevocableAdminKeys.find((item) => item.name === "MCP") ??
    activeRevocableAdminKeys[0];

  const createKey = useMutation({
    mutationFn: () =>
      unwrap<APIKey>(
        client.POST("/api/v1/apikeys", {
          body: { name: "MCP", admin: true },
        }),
      ),
    onSuccess: async (created) => {
      queryClient.setQueryData<APIKey[]>(adminKeys.apiKeysSummary(), (current) => {
        const list = current ?? [];
        if (created.id && list.some((item) => item.id === created.id)) {
          return list.map((item) => (item.id === created.id ? created : item));
        }
        return [created, ...list];
      });
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
      const keyName = created.name || "MCP";
      if (effectiveOrigin && created.key) {
        try {
          const prompt = buildSetupPrompt(copy, sharing, effectiveOrigin, mode, created.key);
          await copyTextToClipboard(prompt);
          toast.success(formatMessage(copy.mcpKeyCreatedAndCopied, { name: keyName }));
        } catch {
          toast.info(formatMessage(copy.mcpKeyCreatedClickToCopy, { name: keyName }));
        }
      } else {
        toast.info(formatMessage(copy.mcpKeyCreatedClickToCopy, { name: keyName }));
      }
    },
    onError: (err) => {
      toast.error(errorMessage(err));
    },
  });

  const handleCopyPrompt = async (key: APIKey) => {
    if (!effectiveOrigin || !key.key) return;
    try {
      const prompt = buildSetupPrompt(copy, sharing, effectiveOrigin, mode, key.key);
      await copyTextToClipboard(prompt);
      toast.success(formatMessage(copy.mcpPromptCopiedWithKey, { name: key.name || key.id || "MCP" }));
    } catch (err) {
      toast.error(errorMessage(err));
    }
  };

  const handleCreateAndCopy = () => {
    if (creatingRef.current || createKey.isPending || !effectiveOrigin) return;
    creatingRef.current = true;
    createKey.mutate(undefined, {
      onSettled: () => {
        creatingRef.current = false;
      },
    });
  };

  if (!httpReady) {
    return (
      <SettingsRow
        title={copy.mcpTitle}
        description={copy.mcpGatewayOffNotice}
        control={null}
      />
    );
  }

  const modeOptions: { value: MCPMode; label: string }[] = [
    { value: "full", label: copy.mcpModeFull },
    { value: "on-demand", label: copy.mcpModeOnDemand },
  ];

  const primaryControl = keysQuery.isPending ? (
    <Skeleton className="h-8 w-36" />
  ) : keysQuery.error ? (
    <LoadError resource="keys" error={keysQuery.error} onRetry={() => keysQuery.refetch()} />
  ) : activeKey ? (
    <Button
      type="button"
      size="sm"
      disabled={!effectiveOrigin}
      onClick={() => { void handleCopyPrompt(activeKey); }}
    >
      {copy.mcpCopyPrompt}
    </Button>
  ) : (
    <Button
      type="button"
      size="sm"
      disabled={!effectiveOrigin || createKey.isPending}
      onClick={handleCreateAndCopy}
    >
      {createKey.isPending ? copy.mcpCreatingKey : copy.mcpCreateAndCopyPrompt}
    </Button>
  );

  return (
    <>
      <SettingsRow
        title={copy.mcpTitle}
        description={copy.mcpHint}
        control={primaryControl}
      >
        {!keysQuery.isPending && !keysQuery.error && (
          activeKey ? (
            <p className="inline-flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
              <KeyRound className="size-3.5 shrink-0" aria-hidden />
              <span>
                {formatMessage(copy.mcpUsingKeyPrefix, { name: activeKey.name || activeKey.id || "MCP" })}
                <Link to="/admin/apikeys" className="underline underline-offset-2 hover:text-foreground">
                  {copy.mcpManageAPIKeysLink}
                </Link>
                {copy.mcpUsingKeySuffix}
              </span>
            </p>
          ) : (
            <p className="inline-flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
              <KeyRound className="size-3.5 shrink-0" aria-hidden />
              <span>{copy.mcpWillCreateKeyHint}</span>
            </p>
          )
        )}
        {createKey.error && <ErrorState error={createKey.error} />}
      </SettingsRow>

      <SettingsRow
        title={copy.mcpModeLabel}
        description={mode === "full" ? copy.mcpModeFullHint : copy.mcpModeOnDemandHint}
        control={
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
        }
      >
        {effectiveOrigin ? (
          mode === "on-demand" ? (
            <div className="min-h-6 leading-6">
              <code className="break-all font-mono text-xs text-foreground">
                {effectiveOrigin}/mcp
                <wbr />
                <span className="inline-flex items-center gap-1 whitespace-nowrap align-middle">
                  <span>?tools=on-demand</span>
                  <CopyButton value={endpointURL} label={copy.mcpEndpointLabel} className="size-6 shrink-0 text-muted-foreground hover:text-foreground" />
                </span>
              </code>
            </div>
          ) : (
            <div className="flex min-h-6 max-w-full items-center gap-1">
              <code className="break-all font-mono text-xs text-foreground">{effectiveOrigin}/mcp</code>
              <CopyButton value={endpointURL} label={copy.mcpEndpointLabel} className="size-6 shrink-0 text-muted-foreground hover:text-foreground" />
            </div>
          )
        ) : (
          <p className="text-xs text-muted-foreground">{copy.mcpNoReachableAddress}</p>
        )}
      </SettingsRow>
    </>
  );
}
