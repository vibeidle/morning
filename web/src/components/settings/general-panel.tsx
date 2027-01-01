import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Copy, ExternalLink, Lock } from "lucide-react";
import { useState, type ReactNode } from "react";
import { toast } from "sonner";
import { CopyButton, TechInfo } from "@/components/common";
import { useLocaleChoice } from "@/components/layout/language-menu";
import { Link } from "@tanstack/react-router";
import { Button } from "@/components/ui/button";
import { Badge, ErrorState, LoadError, Skeleton } from "@/components/ui/display";
import { Input, NativeSelect, Switch } from "@/components/ui/form";
import { adminKeys, adminLANSharingQuery, adminSettingsQuery } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { browserAddress, copyBrowserAddress, hasLocalAdministrator, openBrowserAddress } from "@/lib/bridge";
import { instanceKeys, morningQuery } from "@/lib/instance";
import { useTheme, type ThemePreference } from "@/lib/theme";
import { cn } from "@/lib/utils";
import { adminSystemChinese, adminSystemEnglish } from "@/locales/admin-system";
import { formatMessage } from "@/locales/format-message";
import { type WebLocale } from "@/locales/locale-state";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/library";
import { MCPGatewaySection } from "./mcp-gateway-section";

const serverFixedListenerReason = "MORNING_HTTP_ADDR fixes the HTTP listener; change the environment and restart to use the sharing switch.";
const ipv4LoopbackPattern = /^127(?:\.(?:25[0-5]|2[0-4]\d|1?\d?\d)){3}$/;
const maxCollapsedAddresses = 3;

export function trimOrigin(url?: string): string {
  return (url ?? "").trim().replace(/\/+$/, "");
}

export function isLoopbackHostname(hostname: string): boolean {
  const normalized = hostname.trim().toLowerCase();
  return (
    normalized === "" ||
    normalized === "localhost" ||
    normalized === "::1" ||
    normalized === "[::1]" ||
    ipv4LoopbackPattern.test(normalized)
  );
}

export function isLoopbackOrigin(origin: string): boolean {
  try {
    return isLoopbackHostname(new URL(origin).hostname);
  } catch {
    return false;
  }
}

export function dedupeOrigins(values: (string | undefined)[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of values) {
    const normalized = trimOrigin(raw);
    if (!normalized || seen.has(normalized)) continue;
    seen.add(normalized);
    out.push(normalized);
  }
  return out;
}

export function SettingsGroup({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <div className={cn("divide-y divide-border-subtle rounded-card border bg-card", className)}>
      {children}
    </div>
  );
}

export function SettingsRow({ title, description, control, children }: {
  title: string;
  description?: string;
  control: ReactNode;
  children?: ReactNode;
}) {
  return (
    <section className="@container px-4 py-3.5">
      <div className="flex flex-col gap-3 @lg:flex-row @lg:items-center @lg:justify-between">
        <div className="min-w-0 flex-1">
          <h2 className="text-sm font-semibold text-foreground">{title}</h2>
          {description && <p className="mt-0.5 text-xs text-muted-foreground">{description}</p>}
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-2">{control}</div>
      </div>
      {children && <div className="mt-2 grid gap-2">{children}</div>}
    </section>
  );
}

export function useSystemText() {
  return useLocale() === "zh-Hans" ? adminSystemChinese : adminSystemEnglish;
}

export function DeviceNameSection() {
  const copy = useSystemText();
  const queryClient = useQueryClient();
  const query = useQuery(morningQuery);
  const [name, setName] = useState<string>();
  const trimmedName = (name ?? query.data?.name ?? "").trim();
  const nameUnchanged = trimmedName === (query.data?.name ?? "").trim();
  const save = useMutation({
    mutationFn: () => unwrap<Schemas["http.MorningResp"]>(client.PUT("/api/v1/morning", { body: { name: trimmedName } })),
    onSuccess: (value) => {
      queryClient.setQueryData(instanceKeys.morning(), value);
      setName(undefined);
      toast.success(copy.instanceNameSaved);
    },
  });
  return (
    <SettingsRow
      title={copy.instanceName}
      description={copy.instanceNameHint}
      control={query.error ? (
        <LoadError resource="instance" error={query.error} onRetry={() => query.refetch()} />
      ) : query.data ? (
        <form
          className="flex flex-wrap items-center gap-2"
          onSubmit={(event) => {
            event.preventDefault();
            if (!save.isPending && trimmedName && !nameUnchanged) save.mutate();
          }}
        >
          <Input aria-label={copy.instanceName} required value={name ?? query.data.name} onChange={(e) => setName(e.target.value)} className="w-48" />
          <Button type="submit" variant="outline" size="sm" disabled={save.isPending || !trimmedName || nameUnchanged}>{copy.save}</Button>
          {save.error && <ErrorState error={save.error} />}
        </form>
      ) : (
        <Skeleton className="h-8 w-48" />
      )}
    />
  );
}

export function DeviceIDSection() {
  const copy = useSystemText();
  const query = useQuery(morningQuery);
  return (
    <SettingsRow
      title={copy.instanceID}
      description={copy.deviceIDHint}
      control={query.error ? (
        <LoadError resource="instance" error={query.error} onRetry={() => query.refetch()} />
      ) : query.data ? (
        <div className="inline-flex items-center gap-1 rounded-control border bg-muted/60 px-2 py-0.5 text-xs">
          <code className="font-mono text-foreground">{query.data.id}</code>
          <CopyButton value={query.data.id} label={copy.copyInstanceID} className="size-6" />
        </div>
      ) : (
        <Skeleton className="h-6 w-48" />
      )}
    />
  );
}

export function AppearanceSection() {
  const [theme, setTheme] = useTheme();
  const options: { value: ThemePreference; label: string }[] = [
    { value: "system", label: shellText("ShellFollowSystem") },
    { value: "light", label: shellText("ShellLight") },
    { value: "dark", label: shellText("ShellDark") },
  ];
  return (
    <SettingsRow title={shellText("ShellAppearance")} control={
      <div
        role="radiogroup"
        aria-label={shellText("ShellAppearance")}
        className="inline-flex items-center gap-0.5 rounded-control bg-seg-track p-0.5"
      >
        {options.map(option => {
          const active = theme === option.value;
          return (
            <button
              key={option.value}
              type="button"
              role="radio"
              aria-checked={active}
              onClick={() => setTheme(option.value)}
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
    } />
  );
}

export function LanguageSection() {
  const copy = useSystemText();
  const { value, selectLocale } = useLocaleChoice();
  return (
    <SettingsRow
      title={shellText("ShellLanguage")}
      control={
        <NativeSelect
          aria-label={copy.changeLanguage}
          value={value}
          onChange={(event) => selectLocale(event.target.value as "" | WebLocale)}
          className="w-40"
        >
          <option value="">{shellText("ShellFollowSystem")}</option>
          <option value="en">English</option>
          <option value="zh-Hans" data-interface-language-exempt>简体中文</option>
        </NativeSelect>
      }
    />
  );
}

export function GeneralSettingsPanel() {
  return (
    <div className="grid gap-4">
      <SettingsGroup>
        <DeviceNameSection />
        <DeviceIDSection />
      </SettingsGroup>
      <SettingsGroup>
        <AppearanceSection />
        <LanguageSection />
      </SettingsGroup>
    </div>
  );
}

export function LANSharingSection({ initial }: { initial: Schemas["http.LANSharingResp"] }) {
  const locale = useLocale();
  const copy = useSystemText();
  const queryClient = useQueryClient();
  const query = useQuery(adminLANSharingQuery(initial));
  const sharing = query.data;
  const [portDraft, setPortDraft] = useState<string>();
  const [addressesExpanded, setAddressesExpanded] = useState(false);
  const appWindow = hasLocalAdministrator();
  const browserQuery = useQuery({
    queryKey: adminKeys.desktopBrowserAddress(),
    queryFn: () => browserAddress(),
    enabled: appWindow && sharing.httpEnabled,
    retry: false,
  });

  const update = useMutation({
    mutationFn: (body: Schemas["http.UpdateLANSharingReq"]) =>
      unwrap<Schemas["http.LANSharingResp"]>(client.PUT("/api/v1/lan-sharing", { body })),
    onSuccess: (data, variables) => {
      queryClient.setQueryData(adminKeys.lanSharing(), data);
      void queryClient.invalidateQueries({ queryKey: adminKeys.settings() });
      void queryClient.invalidateQueries({ queryKey: adminKeys.lanSharing() });
      void queryClient.invalidateQueries({ queryKey: adminKeys.desktopBrowserAddress() });
      if (variables.port !== undefined) {
        setPortDraft(undefined);
        toast.success(copy.httpPortSaved);
      } else if (variables.httpEnabled !== undefined) {
        setAddressesExpanded(false);
        toast.success(data.httpEnabled ? copy.httpGatewayTurnedOn : copy.httpGatewayTurnedOff);
      } else if (variables.enabled !== undefined) {
        setAddressesExpanded(false);
        toast.success(data.enabled ? copy.listenScopeLANSaved : copy.listenScopeLocalSaved);
      }
    },
    onError: (e) => {
      toast.error(errorMessage(e));
      void query.refetch();
    },
  });

  const draftValue = portDraft ?? String(sharing.port);
  const trimmedPort = draftValue.trim();
  const parsedPort = Number(trimmedPort);
  const portValid = /^\d+$/.test(trimmedPort) && Number.isInteger(parsedPort) && parsedPort >= 1 && parsedPort <= 65535;
  const portUnchanged = portValid && parsedPort === sharing.port;
  const controlsDisabled = sharing.readOnly || update.isPending || query.isError;

  const hostname = typeof window !== "undefined" ? window.location.hostname : "";
  const loopbackClient = isLoopbackHostname(hostname);
  const lanURLs = dedupeOrigins(sharing.lanURLs ?? []);
  const browserResult = browserQuery.data;
  const desktopLocalOrigin = browserResult?.address ? trimOrigin(browserResult.address) : "";
  const webLocalOrigin = trimOrigin(sharing.localURL) || (!sharing.enabled ? trimOrigin(sharing.publicURL) : "");
  const remoteReachableURLs = dedupeOrigins([sharing.publicURL, ...(sharing.lanURLs ?? [])]).filter(
    (url) => !isLoopbackOrigin(url),
  );

  type AddressEntry =
    | { kind: "desktop-local"; url: string; rawAddress: string; group: "local" }
    | { kind: "web-local"; url: string; group: "local" }
    | { kind: "lan"; url: string; group: "lan" };

  const tagWidthClass = locale === "zh-Hans" ? "min-w-12" : "min-w-[5.75rem]";
  const foldOffsetClass = locale === "zh-Hans" ? "ml-[3.25rem]" : "ml-[6rem]";

  const addressArea = (() => {
    if (!sharing.httpEnabled) return null;
    const entries: AddressEntry[] = [];
    let desktopStatus: ReactNode = null;
    let emptyLANNotice = false;

    if (appWindow) {
      if (desktopLocalOrigin && !browserResult?.error) {
        entries.push({ kind: "desktop-local", url: desktopLocalOrigin, rawAddress: browserResult!.address, group: "local" });
      } else if (browserQuery.error || browserResult?.error) {
        desktopStatus = (
          <p role="alert" className="break-words text-sm text-destructive">
            {browserQuery.error ? errorMessage(browserQuery.error) : browserResult?.error}
          </p>
        );
      } else {
        desktopStatus = (
          <p className="text-xs text-muted-foreground">
            {browserQuery.isPending ? copy.readingAddress : copy.addressUnavailable}
          </p>
        );
      }
      if (sharing.enabled) {
        if (lanURLs.length > 0) {
          for (const url of lanURLs) {
            entries.push({ kind: "lan", url, group: "lan" });
          }
        } else {
          emptyLANNotice = true;
        }
      }
    } else if (!loopbackClient) {
      if (remoteReachableURLs.length > 0) {
        for (const url of remoteReachableURLs) {
          entries.push({ kind: "lan", url, group: "lan" });
        }
      } else {
        emptyLANNotice = true;
      }
    } else {
      if (webLocalOrigin) {
        entries.push({ kind: "web-local", url: webLocalOrigin, group: "local" });
      }
      if (sharing.enabled) {
        const extraLANURLs = lanURLs.filter((url) => url !== webLocalOrigin);
        if (extraLANURLs.length > 0) {
          for (const url of extraLANURLs) {
            entries.push({ kind: "lan", url, group: "lan" });
          }
        } else {
          emptyLANNotice = true;
        }
      }
    }

    if (entries.length === 0 && !desktopStatus && !emptyLANNotice) {
      return null;
    }

    const firstLANIndex = entries.findIndex((entry) => entry.group === "lan");
    const hasOverflow = entries.length > maxCollapsedAddresses;
    const visibleEntries = hasOverflow && !addressesExpanded ? entries.slice(0, maxCollapsedAddresses) : entries;
    const hiddenCount = entries.length - maxCollapsedAddresses;
    const expandLabel = hiddenCount === 1
      ? copy.showMoreAddressOne
      : formatMessage(copy.showMoreAddresses, { count: hiddenCount });

    return (
      <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] justify-items-start gap-0.5">
        {desktopStatus}
        {visibleEntries.map((entry, idx) => {
          const tagText = entry.group === "local"
            ? copy.listenScopeLocal
            : idx === firstLANIndex
              ? copy.listenScopeLAN
              : "";
          return (
            <div key={`${entry.kind}:${entry.url}`} className="flex min-h-6 max-w-full flex-wrap items-center gap-x-1 gap-y-0.5">
              <span
                className={cn(tagWidthClass, "shrink-0 text-xs text-muted-foreground")}
                aria-hidden={tagText === "" || undefined}
              >
                {tagText}
              </span>
              {entry.kind === "desktop-local" ? (
                <>
                  <code className="break-all font-mono text-xs text-foreground">{entry.url}</code>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon-sm"
                    className="size-6 shrink-0 text-muted-foreground hover:text-foreground"
                    aria-label={copy.copyLocalAddress}
                    title={copy.copy}
                    onClick={async () => {
                      try {
                        await copyBrowserAddress(entry.rawAddress);
                        toast.success(copy.copied);
                      } catch (err) {
                        toast.error(errorMessage(err));
                      }
                    }}
                  >
                    <Copy className="size-3.5" aria-hidden />
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="ml-1 h-6 gap-1.5 px-2 text-xs font-normal text-muted-foreground hover:text-foreground"
                    onClick={() => { void openBrowserAddress(entry.rawAddress); }}
                  >
                    <ExternalLink className="size-3.5" aria-hidden />
                    {copy.openInBrowser}
                  </Button>
                </>
              ) : entry.kind === "web-local" ? (
                <>
                  <code className="break-all font-mono text-xs text-foreground">{entry.url}</code>
                  <CopyButton value={entry.url} label={copy.copyLocalAddress} className="size-6 shrink-0 text-muted-foreground hover:text-foreground" />
                </>
              ) : (
                <>
                  <a href={entry.url} className="break-all font-mono text-xs text-foreground underline-offset-3 hover:underline">
                    {entry.url}
                  </a>
                  <CopyButton value={entry.url} label={copy.copyAddress} className="size-6 shrink-0 text-muted-foreground hover:text-foreground" />
                </>
              )}
            </div>
          );
        })}
        {hasOverflow && (
          <button
            type="button"
            aria-expanded={addressesExpanded}
            onClick={() => setAddressesExpanded((prev) => !prev)}
            className={cn(
              foldOffsetClass,
              "inline-flex min-h-6 items-center rounded-sm text-xs text-muted-foreground transition-colors outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring",
            )}
          >
            {addressesExpanded ? copy.showLessAddresses : expandLabel}
          </button>
        )}
        {emptyLANNotice && (
          <p className={cn(entries.length > 0 && foldOffsetClass, "text-xs text-muted-foreground")}>
            {copy.noLANAddress}
          </p>
        )}
      </div>
    );
  })();

  const scopeDescription = !sharing.httpEnabled
    ? copy.listenScopeOffHint
    : sharing.enabled
      ? copy.listenScopeHint
      : copy.listenScopeLocalHint;

  const scopeOptions: { value: "local" | "lan"; label: string }[] = [
    { value: "local", label: copy.listenScopeLocal },
    { value: "lan", label: copy.listenScopeLAN },
  ];

  return (
    <>
      <SettingsRow
        title={copy.httpGateway}
        description={copy.httpGatewayHint}
        control={
          sharing.canToggleHTTP ? (
            <Switch
              aria-label={copy.httpGateway}
              checked={sharing.httpEnabled}
              disabled={controlsDisabled}
              onCheckedChange={(httpEnabled) => update.mutate({ httpEnabled })}
            />
          ) : (
            <>
              <Badge tone="success">{copy.httpGatewayRunning}</Badge>
              {sharing.readOnly && (
                <Badge tone="neutral" className="gap-1">
                  <Lock className="size-3" aria-hidden />
                  {copy.sharingLocked}
                </Badge>
              )}
            </>
          )
        }
      >
        {sharing.readOnly && (
          <>
            <p className="text-xs text-muted-foreground">{copy.sharingFixed}</p>
            {sharing.reason && sharing.reason !== serverFixedListenerReason && <TechInfo items={[[copy.reason, sharing.reason]]} />}
          </>
        )}
        {update.error && <ErrorState error={update.error} />}
        {query.error && <LoadError resource="sharing" error={query.error} onRetry={() => query.refetch()} />}
      </SettingsRow>

      <SettingsRow
        title={copy.httpPort}
        control={
          <form
            className="flex items-center gap-2"
            onSubmit={(event) => {
              event.preventDefault();
              if (!controlsDisabled && portValid && !portUnchanged) {
                update.mutate({ port: parsedPort });
              }
            }}
          >
            <Input
              type="number"
              min={1}
              max={65535}
              inputMode="numeric"
              aria-label={copy.httpPort}
              value={draftValue}
              disabled={controlsDisabled}
              onChange={(event) => setPortDraft(event.target.value)}
              className="w-28 font-mono"
            />
            <Button type="submit" variant="outline" size="sm" disabled={controlsDisabled || !portValid || portUnchanged}>
              {copy.save}
            </Button>
          </form>
        }
      />

      <SettingsRow
        title={copy.listenScope}
        description={scopeDescription}
        control={
          <div
            role="radiogroup"
            aria-label={copy.listenScope}
            className="inline-flex items-center gap-0.5 rounded-control bg-seg-track p-0.5"
          >
            {scopeOptions.map((option) => {
              const active = option.value === (sharing.enabled ? "lan" : "local");
              return (
                <button
                  key={option.value}
                  type="button"
                  role="radio"
                  aria-checked={active}
                  disabled={controlsDisabled}
                  onClick={() => {
                    const nextEnabled = option.value === "lan";
                    if (nextEnabled !== sharing.enabled) {
                      update.mutate({ enabled: nextEnabled });
                    }
                  }}
                  className={cn(
                    "rounded-[4px] px-3 py-1 text-sm transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50",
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
        {addressArea}
      </SettingsRow>
    </>
  );
}

export function NetworkSettingsPanel() {
  const copy = useSystemText();
  const settings = useQuery(adminSettingsQuery());
  return (
    <div className="grid gap-4">
      {settings.error ? (
        <LoadError resource="settings" error={settings.error} onRetry={() => settings.refetch()} />
      ) : !settings.data ? (
        <Skeleton className="h-32" />
      ) : (
        <>
          <SettingsGroup>
            <LANSharingSection initial={settings.data.lanSharing} />
          </SettingsGroup>
          <SettingsGroup>
            <MCPGatewaySection initial={settings.data.lanSharing} />
          </SettingsGroup>
          <SettingsGroup>
            <SettingsRow
              title={copy.nextStepTitle}
              description={copy.nextStepHint}
              control={
                <Button size="sm" variant="outline" asChild>
                  <Link to="/admin/apikeys/new" search={{ preset: "device_link", from: "network" }}>
                    {copy.nextStepAllowDevice}
                  </Link>
                </Button>
              }
            />
          </SettingsGroup>
        </>
      )}
    </div>
  );
}
