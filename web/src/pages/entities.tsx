import { useQuery } from "@tanstack/react-query";
import { useLocation, useNavigate } from "@tanstack/react-router";
import { useCallback, useState } from "react";
import {
  createInitialWorkbenchState,
  EntitiesWorkbench,
  type EntitiesWorkbenchState,
} from "@/components/entities/directory-list";
import { EntityDetailPage } from "@/components/entities/entity-detail-page";
import {
  DefaultViewBypassBanner,
  ReplacedPageView,
} from "@/components/plugins/replaced-page-view";
import { Spinner } from "@/components/ui/display";
import { useSession } from "@/lib/auth";
import { useChannels, useDirectoryLive } from "@/lib/channels";
import type { ArchiveReason, DirectorySort, DirectoryView, EntityDetailTab, EntityScope } from "@/lib/entities";
import { listReplacementCandidates, resolveReplacement, useServerReplacementOrder } from "@/lib/plugin-replacements";
import { pluginListQuery } from "@/lib/plugins";
import { entitiesText } from "@/locales/entities";
import { useLocale } from "@/locales/runtime";

function parseScope(raw: string | null): EntityScope {
  return raw === "account" ? "account" : "all";
}

function parseTab(raw: string | null): EntityDetailTab {
  if (raw === "messages" || raw === "relations" || raw === "content") return raw;
  return "overview";
}

function parseView(raw: string | null): DirectoryView {
  if (
    raw === "recorded" ||
    raw === "friends" ||
    raw === "contact" ||
    raw === "group" ||
    raw === "merge" ||
    raw === "archived"
  ) {
    return raw;
  }
  return "all";
}

function parseArchiveReason(raw: string | null): ArchiveReason | "" {
  if (raw === "source_missing" || raw === "channel_disabled" || raw === "channel_removed") {
    return raw;
  }
  return "";
}

function parseSort(raw: string | null): DirectorySort {
  if (raw === "default" || raw === "activity" || raw === "refs" || raw === "name") {
    return raw;
  }
  return "activity";
}

function readFiltersFromSearch(searchStr: string): Pick<
  EntitiesWorkbenchState,
  "view" | "channelFilter" | "morningFilter" | "archiveReason" | "sort"
> {
  const params = new URLSearchParams(searchStr);
  const archiveReason = parseArchiveReason(params.get("archiveReason"));
  const rawView = parseView(params.get("view"));
  return {
    view: archiveReason && rawView === "all" ? "archived" : rawView,
    channelFilter: params.get("channelID")?.trim() || "",
    morningFilter: params.get("morningID")?.trim() || "",
    archiveReason,
    sort: parseSort(params.get("sort")),
  };
}

function buildListSearchParams(
  state: Pick<EntitiesWorkbenchState, "view" | "channelFilter" | "morningFilter" | "archiveReason" | "sort">,
  defaultViewBypassed: boolean,
): URLSearchParams {
  const next = new URLSearchParams();
  if (state.view !== "all") next.set("view", state.view);
  if (state.channelFilter) next.set("channelID", state.channelFilter);
  if (state.morningFilter) next.set("morningID", state.morningFilter);
  if (state.view === "archived" && state.archiveReason) next.set("archiveReason", state.archiveReason);
  if (state.sort !== "activity") next.set("sort", state.sort);
  if (defaultViewBypassed) next.set("defaultView", "1");
  return next;
}

/** EntitiesPage hosts the People & Groups directory workbench and full-width independent entity detail view. */
export function EntitiesPage() {
  const locale = useLocale();
  const { isAdmin } = useSession();
  const navigate = useNavigate();
  const location = useLocation();

  const searchParams = new URLSearchParams(location.searchStr);
  const activeURI = searchParams.get("uri")?.trim() || undefined;
  const activeScope = parseScope(searchParams.get("scope"));
  const activeTab = parseTab(searchParams.get("tab"));
  const defaultViewBypassed = searchParams.get("defaultView") === "1";

  const [workbenchState, setWorkbenchState] = useState<EntitiesWorkbenchState>(() => ({
    ...createInitialWorkbenchState(),
    ...readFiltersFromSearch(location.searchStr),
  }));
  const [syncedSearchStr, setSyncedSearchStr] = useState(location.searchStr);
  const [listURIs, setListURIs] = useState<string[]>([]);

  if (!activeURI && location.searchStr !== syncedSearchStr) {
    setSyncedSearchStr(location.searchStr);
    const fromURL = readFiltersFromSearch(location.searchStr);
    setWorkbenchState((prev) => ({ ...prev, ...fromURL }));
  }

  const updateWorkbenchState = useCallback(
    (updater: (prev: EntitiesWorkbenchState) => EntitiesWorkbenchState) => {
      setWorkbenchState((prev) => {
        const next = updater(prev);
        if (!activeURI) {
          const nextParams = buildListSearchParams(next, defaultViewBypassed);
          const nextQs = nextParams.toString();
          const nextSearchStr = nextQs ? `?${nextQs}` : "";
          const prevParams = buildListSearchParams(prev, defaultViewBypassed);
          const prevQs = prevParams.toString();
          if (nextQs !== prevQs) {
            setSyncedSearchStr(nextSearchStr);
            void navigate({ href: nextQs ? `/entities?${nextQs}` : "/entities", replace: true });
          }
        }
        return next;
      });
    },
    [activeURI, defaultViewBypassed, navigate],
  );
  const pluginCatalog = useQuery({ ...pluginListQuery(true), enabled: isAdmin && !activeURI });
  const hasEntitiesReplacer =
    isAdmin && !activeURI && listReplacementCandidates(pluginCatalog.data, "entities", locale, isAdmin).length > 0;
  const { orderMap: replacementOrder, isReady: replacementReady } = useServerReplacementOrder(hasEntitiesReplacer);
  const entitiesCandidates =
    isAdmin && !activeURI
      ? listReplacementCandidates(pluginCatalog.data, "entities", locale, isAdmin, replacementOrder)
      : [];
  const entitiesReplacement =
    isAdmin && !activeURI
      ? resolveReplacement(pluginCatalog.data, "entities", locale, isAdmin, replacementOrder)
      : null;

  const channels = useChannels();
  useDirectoryLive();

  const navigateDetail = useCallback(
    (uri: string, scope: EntityScope = "all", tab: EntityDetailTab = "overview") => {
      const next = new URLSearchParams();
      next.set("uri", uri);
      if (scope !== "all") next.set("scope", scope);
      if (tab !== "overview") next.set("tab", tab);
      if (defaultViewBypassed) next.set("defaultView", "1");
      void navigate({ href: `/entities?${next.toString()}` });
    },
    [navigate, defaultViewBypassed],
  );

  const navigateList = useCallback(() => {
    const next = buildListSearchParams(workbenchState, defaultViewBypassed);
    const qs = next.toString();
    setSyncedSearchStr(qs ? `?${qs}` : "");
    void navigate({ href: qs ? `/entities?${qs}` : "/entities" });
  }, [navigate, workbenchState, defaultViewBypassed]);

  const openEntityFromList = useCallback(
    (uri: string, visibleURIs: string[]) => {
      setListURIs(visibleURIs);
      navigateDetail(uri, "all", "overview");
    },
    [navigateDetail],
  );

  const jumpPeerEntity = useCallback(
    (targetURI: string, nextScope: EntityScope = "all") => {
      if (!targetURI) return;
      navigateDetail(targetURI, nextScope, "overview");
    },
    [navigateDetail],
  );

  if (entitiesCandidates.length > 0 && !replacementReady && !defaultViewBypassed) {
    return (
      <div className="flex h-full min-h-60 items-center justify-center text-muted-foreground">
        <Spinner />
      </div>
    );
  }

  if (entitiesReplacement && !defaultViewBypassed) {
    return (
      <ReplacedPageView
        candidate={entitiesReplacement}
        fallbackTitle={entitiesText.peopleGroups}
        routeHost={{ kind: "entities" }}
        onSwitchToDefaultView={() => {
          const next = new URLSearchParams(location.searchStr);
          next.set("defaultView", "1");
          void navigate({ href: `/entities?${next.toString()}` });
        }}
        onReloadCatalog={() => {
          void pluginCatalog.refetch();
        }}
      />
    );
  }

  const listIndex = activeURI ? listURIs.indexOf(activeURI) : -1;
  const positionInfo =
    listIndex >= 0 && listURIs.length > 1 ? { index: listIndex, total: listURIs.length } : null;

  return (
    <div data-page-content="" className="flex h-full min-h-0 flex-1 flex-col overflow-hidden">
      {entitiesReplacement && defaultViewBypassed && (
        <DefaultViewBypassBanner
          pluginName={entitiesReplacement.pluginName}
          onSwitchBack={() => {
            const next = new URLSearchParams(location.searchStr);
            next.delete("defaultView");
            const qs = next.toString();
            void navigate({ href: qs ? `/entities?${qs}` : "/entities" });
          }}
        />
      )}

      {activeURI ? (
        <EntityDetailPage
          key={activeURI}
          identityURI={activeURI}
          scope={activeScope}
          tab={activeTab}
          isAdmin={isAdmin}
          channels={channels.data}
          positionInfo={positionInfo}
          onBackToList={navigateList}
          onPrevEntity={
            positionInfo && positionInfo.index > 0
              ? () => {
                  const target = listURIs[positionInfo.index - 1];
                  if (target) {
                    navigateDetail(target, "all", "overview");
                  }
                }
              : undefined
          }
          onNextEntity={
            positionInfo && positionInfo.index < positionInfo.total - 1
              ? () => {
                  const target = listURIs[positionInfo.index + 1];
                  if (target) {
                    navigateDetail(target, "all", "overview");
                  }
                }
              : undefined
          }
          onJumpEntity={jumpPeerEntity}
          onChangeScope={(nextScope, targetURI) =>
            navigateDetail(targetURI ?? activeURI, nextScope, activeTab)
          }
          onChangeTab={(nextTab) => navigateDetail(activeURI, activeScope, nextTab)}
        />
      ) : (
        <EntitiesWorkbench
          channels={channels.data}
          isAdmin={isAdmin}
          workbenchState={workbenchState}
          onChangeWorkbenchState={updateWorkbenchState}
          onOpenEntity={openEntityFromList}
        />
      )}
    </div>
  );
}
