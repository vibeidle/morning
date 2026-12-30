import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { KeyRound, LockKeyhole, Plus } from "lucide-react";
import { useCallback, useState, type MouseEvent } from "react";
import { toast } from "sonner";
import { CopyButton, LoadMore, Table, TableSkeleton, Td, Th } from "@/components/common";
import { ConfirmRowAction, MenuRow, RowMenu } from "@/components/object-list";
import { ReplaceKeyDialog, SecretDialog, summarizeKeyGrants, useAPIKeyCopy } from "@/components/settings/api-key-dialogs";
import { Button } from "@/components/ui/button";
import { Badge, EmptyState, LoadError, Timestamp } from "@/components/ui/display";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/ui/menu";
import { adminAPIKeysSummaryQuery, adminKeys, adminSettingsQuery } from "@/lib/admin-queries";
import { client, errorMessage, unwrap, type APIKey, type Page as ListPage } from "@/lib/api";
import { useSession } from "@/lib/auth";
import { channelLabel, useChannels } from "@/lib/channels";
import { useEvents } from "@/lib/events";
import { compact, useCursorList } from "@/lib/query";
import { gatewayCheckState, gatewayReachableAddresses } from "@/lib/remotes";
import { adminSystemChinese, adminSystemEnglish } from "@/locales/admin-system";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

function KeyStatusBadge({ status }: { status?: number }) {
  const copy = useAPIKeyCopy();
  if (status === undefined) return null;
  const active = status === 1;
  return <Badge tone={active ? "success" : "outline"}>{active ? copy.active : copy.disabled}</Badge>;
}

function maskKey(key?: string) {
  if (!key) return "";
  return key.length <= 12 ? "••••••" : `${key.slice(0, 6)}…${key.slice(-4)}`;
}

/** APIKeysPanel lists API keys with linked devices/channels, last-used timestamps, and a gateway connectivity summary. */
export function APIKeysPanel() {
  const copy = useAPIKeyCopy();
  const sysCopy = useLocale() === "zh-Hans" ? adminSystemChinese : adminSystemEnglish;
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { user } = useSession();
  const channels = useChannels();
  const settings = useQuery(adminSettingsQuery());
  const [replacing, setReplacing] = useState<APIKey | undefined>();
  const [viewingSecret, setViewingSecret] = useState<APIKey | undefined>();

  const list = useCursorList<APIKey>(adminKeys.apiKeys(), (after) =>
    unwrap<ListPage<APIKey>>(client.GET("/api/v1/apikeys", { params: { query: compact({ after, limit: 100 }) as never } })),
  );
  const keysSummaryQuery = useQuery(adminAPIKeysSummaryQuery());

  const refreshLiveKeys = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
    void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
    void queryClient.invalidateQueries({ queryKey: ["admin", "apikey"] });
  }, [queryClient]);

  useEvents(
    (event) => {
      if (event.type === "remote.updated") {
        refreshLiveKeys();
      }
    },
    refreshLiveKeys,
  );

  const resolveChannelName = (id: string) => {
    const found = channels.data?.find((item) => item.id === id);
    return found ? channelLabel(found) : id;
  };

  const updateStatus = async (k: APIKey, status: 1 | 2) => {
    await unwrap<APIKey>(client.PUT("/api/v1/apikeys/{apiKeyID}", { params: { path: { apiKeyID: k.id! } }, body: { status } }));
    toast.success(copy.updated);
    void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
    void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
    if (k.id) {
      void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeyDetail(k.id) });
    }
  };

  const toggleStatus = useMutation({
    mutationFn: ({ k, status }: { k: APIKey; status: 1 | 2 }) => updateStatus(k, status),
    onError: (err) => toast.error(errorMessage(err)),
  });

  const remove = async (k: APIKey) => {
    await unwrap(client.DELETE("/api/v1/apikeys/{apiKeyID}", { params: { path: { apiKeyID: k.id! } } }));
    toast.success(copy.deleted);
    void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeys() });
    void queryClient.invalidateQueries({ queryKey: adminKeys.apiKeysSummary() });
    if (k.id) {
      queryClient.removeQueries({ queryKey: adminKeys.apiKeyDetail(k.id) });
    }
  };

  const summaryKeys = keysSummaryQuery.data ?? list.items;
  const deviceKeys = summaryKeys.filter(
    (item) => item.status === 1 && !item.readOnly && (item.morningAccess || (item.linkedDevices?.length ?? 0) > 0),
  );
  const unusedDeviceKeys = deviceKeys.filter((item) => (item.linkedDevices?.length ?? 0) === 0).length;
  const sharing = settings.data?.lanSharing;
  const reachable = gatewayReachableAddresses(sharing);
  const gwState = gatewayCheckState(sharing);

  return (
    <div className="grid gap-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <p className="text-sm text-muted-foreground">{copy.subtitle}</p>
        {list.isSuccess && list.items.length > 0 && (
          <Button size="sm" asChild>
            <Link to="/admin/apikeys/new" search={{}}>
              <Plus aria-hidden /> {copy.createKey}
            </Link>
          </Button>
        )}
      </div>

      {list.error ? (
        <LoadError resource="keys" error={list.error} onRetry={list.retry} />
      ) : (
        <Table>
          <thead>
            <tr>
              <Th>{copy.name}</Th>
              <Th>{copy.key}</Th>
              <Th>{copy.access}</Th>
              <Th>{copy.linked}</Th>
              <Th>{copy.lastUsed}</Th>
              <Th>{copy.status}</Th>
              <Th className="w-10" />
            </tr>
          </thead>
          <tbody>
            {list.isPending ? (
              <TableSkeleton cols={7} />
            ) : list.items.length === 0 ? (
              <tr>
                <Td colSpan={7}>
                  <EmptyState
                    icon={<KeyRound />}
                    title={copy.noKeys}
                    description={copy.noKeysHint}
                    action={
                      <Button size="sm" asChild>
                        <Link to="/admin/apikeys/new" search={{}}>
                          {copy.createKey}
                        </Link>
                      </Button>
                    }
                  />
                </Td>
              </tr>
            ) : (
              list.items.map((k) => {
                const isCurrent = !!k.id && user?.apiKeyID === k.id;
                const isActive = k.status === 1;
                const linkedDevices = k.linkedDevices ?? [];
                const registeredChannels = k.registeredChannels ?? [];
                const canEdit = !k.readOnly && Boolean(k.id);
                const handleRowClick = (event: MouseEvent<HTMLTableRowElement>) => {
                  if (!canEdit || !k.id) return;
                  const target = event.target as HTMLElement | null;
                  if (!target || !event.currentTarget.contains(target)) return;
                  if (target.closest("button, a, input, select, textarea, [role='switch'], [role='menuitem'], [role='checkbox']")) return;
                  if (window.getSelection()?.toString()) return;
                  void navigate({ to: "/admin/apikeys/$apiKeyID", params: { apiKeyID: k.id }, search: {} });
                };
                return (
                  <MenuRow key={k.id} menu={!k.readOnly} onClick={handleRowClick} className={canEdit ? "cursor-pointer" : undefined}>
                    <Td>
                      <div className="flex items-center gap-2 font-medium">
                        {k.readOnly ? (
                          <LockKeyhole className="size-4 shrink-0 text-muted-foreground" role="img" aria-label={copy.environmentManaged} />
                        ) : (
                          <KeyRound className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                        )}
                        {canEdit ? (
                          <span data-row-title className="min-w-0 truncate">
                            <Link
                              to="/admin/apikeys/$apiKeyID"
                              params={{ apiKeyID: k.id! }}
                              search={{}}
                              className="truncate text-foreground underline-offset-2 hover:underline"
                            >
                              {k.name || copy.unnamed}
                            </Link>
                          </span>
                        ) : (
                          <span>{k.name || copy.unnamed}</span>
                        )}
                        {isCurrent && <Badge tone="primary">{copy.currentSession}</Badge>}
                      </div>
                    </Td>
                    <Td className="whitespace-nowrap">
                      <span className="inline-flex items-center gap-1 text-muted-foreground">
                        <code className="font-mono text-xs whitespace-nowrap">{maskKey(k.key)}</code>
                        {k.key && <CopyButton value={k.key} label={copy.copied} className="size-6" />}
                      </span>
                    </Td>
                    <Td className="text-xs text-muted-foreground">{summarizeKeyGrants(k, copy, resolveChannelName)}</Td>
                    <Td>
                      <div className="grid gap-1 text-xs">
                        {linkedDevices.map((dev) => (
                          <div key={dev.id} className="flex flex-wrap items-center gap-1.5">
                            <Link
                              to="/admin/remotes/$remoteID"
                              params={{ remoteID: dev.id ?? "" }}
                              className="font-medium text-foreground underline-offset-2 hover:underline"
                            >
                              {dev.name || dev.id}
                            </Link>
                            <span className="text-muted-foreground">{copy.linkedDeviceTag}</span>
                          </div>
                        ))}
                        {registeredChannels.map((ch) => (
                          <div key={ch.id} className="flex flex-wrap items-center gap-1.5">
                            <Link
                              to="/channels/$channelID/info"
                              params={{ channelID: ch.id ?? "" }}
                              className="font-medium text-foreground underline-offset-2 hover:underline"
                            >
                              {ch.name || ch.id}
                            </Link>
                            <span className="text-muted-foreground">{copy.linkedChannelTag}</span>
                          </div>
                        ))}
                        {linkedDevices.length === 0 && registeredChannels.length === 0 && (
                          <span className="text-muted-foreground">
                            {k.morningAccess && isActive ? copy.noLinkedDeviceYet : "—"}
                          </span>
                        )}
                      </div>
                    </Td>
                    <Td className="whitespace-nowrap text-xs text-muted-foreground">
                      {k.lastUsedAt ? <Timestamp value={k.lastUsedAt} /> : copy.neverUsed}
                    </Td>
                    <Td className="whitespace-nowrap">
                      <KeyStatusBadge status={k.status} />
                    </Td>
                    <Td className="sticky right-0 bg-card text-right whitespace-nowrap">
                      {!k.readOnly && (
                        <RowMenu name={k.name || copy.unnamed}>
                          <DropdownMenuItem
                            onSelect={() => {
                              if (k.id) {
                                void navigate({
                                  to: "/admin/apikeys/$apiKeyID",
                                  params: { apiKeyID: k.id },
                                  search: {},
                                });
                              }
                            }}
                          >
                            {copy.edit}
                          </DropdownMenuItem>
                          {k.key && (
                            <DropdownMenuItem onSelect={() => setViewingSecret(k)}>
                              {copy.viewKeyAction}
                            </DropdownMenuItem>
                          )}
                          <DropdownMenuItem onSelect={() => setReplacing(k)}>{copy.replaceAction}</DropdownMenuItem>
                          {isActive ? (
                            isCurrent ? (
                              <ConfirmRowAction
                                title={formatMessage(copy.disableCurrentTitle, { name: k.name || k.id || "" })}
                                description={copy.disableCurrentHint}
                                confirmLabel={copy.disable}
                                onConfirm={() => updateStatus(k, 2)}
                              >
                                {copy.disable}
                              </ConfirmRowAction>
                            ) : (
                              <DropdownMenuItem onSelect={() => toggleStatus.mutate({ k, status: 2 })}>{copy.disable}</DropdownMenuItem>
                            )
                          ) : (
                            <DropdownMenuItem onSelect={() => toggleStatus.mutate({ k, status: 1 })}>{copy.enable}</DropdownMenuItem>
                          )}
                          <DropdownMenuSeparator />
                          <ConfirmRowAction
                            title={formatMessage(copy.deleteTitle, { name: k.name || k.id || "" })}
                            description={isCurrent ? copy.deleteCurrentHint : copy.deleteHint}
                            confirmLabel={copy.delete}
                            onConfirm={() => remove(k)}
                          >
                            {copy.deleteMore}
                          </ConfirmRowAction>
                        </RowMenu>
                      )}
                    </Td>
                  </MenuRow>
                );
              })
            )}
          </tbody>
        </Table>
      )}

      <LoadMore {...list} count={list.items.length} total={list.total} />

      {sharing && (
        <div className="flex flex-wrap items-center justify-between gap-4 rounded-card border bg-card px-4 py-3">
          <div className="flex flex-wrap items-center gap-6">
            <div className="grid gap-1">
              <div className="flex items-center gap-2">
                <h2 className="text-xs font-semibold text-muted-foreground">{copy.summaryAddressTitle}</h2>
                <Badge tone={gwState === "ready" ? "success" : gwState === "missing_external_url" ? "warning" : "neutral"}>
                  {gwState === "ready"
                    ? sysCopy.gatewayReadyBadge
                    : gwState === "missing_external_url"
                      ? copy.summaryAddressMissingBadge
                      : gwState === "locked_local"
                        ? sysCopy.sharingLocked
                        : gwState === "disabled"
                          ? sysCopy.httpGatewayTurnedOff
                          : sysCopy.listenScopeLocal}
                </Badge>
              </div>
              {gwState === "ready" && reachable[0] ? (
                <div className="inline-flex items-center gap-1">
                  <code className="font-mono text-xs text-foreground break-all">{reachable[0]}</code>
                  <CopyButton value={reachable[0]} label={copy.copyAddress} className="size-6" />
                </div>
              ) : (
                <span className="text-xs text-muted-foreground">
                  {gwState === "missing_external_url" ? copy.summaryAddressMissingHint : sysCopy.noLANAddress}
                </span>
              )}
            </div>
            <div className="grid gap-1">
              <h2 className="text-xs font-semibold text-muted-foreground">{copy.summaryKeysTitle}</h2>
              <p className="text-xs text-foreground">
                {unusedDeviceKeys > 0
                  ? formatMessage(copy.summaryKeysUnused, { total: deviceKeys.length, unused: unusedDeviceKeys })
                  : formatMessage(copy.summaryKeysTotal, { total: deviceKeys.length })}
              </p>
            </div>
          </div>
          <div className="flex items-center gap-2">
            <Button variant="outline" size="sm" asChild>
              <Link to="/admin/network">{copy.summaryGatewayLink}</Link>
            </Button>
            <Button variant="outline" size="sm" asChild>
              <Link to="/admin/remotes">{copy.summaryRemotesLink}</Link>
            </Button>
          </div>
        </div>
      )}

      <ReplaceKeyDialog apiKey={replacing} onClose={() => setReplacing(undefined)} />
      <SecretDialog
        title={viewingSecret?.name || copy.viewKeyTitle}
        description={copy.viewKeyDesc}
        secret={viewingSecret?.key}
        onClose={() => setViewingSecret(undefined)}
      />
    </div>
  );
}
