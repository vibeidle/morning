import { chatSearch, chatTime } from "@/lib/chat-link";
import type { QueryClient } from "@tanstack/react-query";
import { createRootRouteWithContext, createRoute, createRouter, lazyRouteComponent, Outlet, redirect, type ErrorComponentProps, type RouterHistory } from "@tanstack/react-router";
import { AppLayout } from "@/components/layout/app-layout";
import { ChannelWorkspace } from "@/components/channel/channel-workspace";
import { Page, PageHeader } from "@/components/layout/page";
import { LoadError, Spinner } from "@/components/ui/display";
import { LibraryShell } from "@/components/library/library-shell";
import { SettingsShell } from "@/components/settings/settings-surface";
import { client, unwrap, type Principal } from "@/lib/api";
import { canReadAnyChannel, canReadChannel, canViewLibraryPlugins, meKey, meQuery } from "@/lib/auth";
import { parseIdentityReference } from "@/lib/library";
import { hasLocalAdministrator } from "@/lib/bridge";
import { channelKeys, hasCustomChannelView, readChannel } from "@/lib/channels";
import { isLocalAgentChannelType } from "@/lib/local-agents";
import { shellText } from "@/locales/library";
import LoginPage from "@/pages/login";

type RouterContext = { queryClient: QueryClient };

function extraRouteParams(
  s: Record<string, unknown>,
  knownKeys: ReadonlySet<string>,
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(s)) {
    if (knownKeys.has(k) || !/^[A-Za-z0-9_.-]{1,64}$/.test(k)) continue;
    if (typeof v === "string" && v !== "" && v.length <= 512) out[k] = v;
    else if (typeof v === "number" || typeof v === "boolean") out[k] = String(v);
  }
  return out;
}

const CHANNEL_SEARCH_KEYS = new Set(["tab", "dir", "contact", "group", "session", "message", "at", "view", "subpath", "defaultView"]);
const PLUGIN_VIEW_SEARCH_KEYS = new Set(["reference", "session", "message", "at", "view", "subpath", "action", "channelID"]);
const ENTITIES_SEARCH_KEYS = new Set(["uri", "scope", "tab", "session", "message", "at", "view", "subpath", "defaultView", "channelID", "morningID", "archiveReason", "sort", "q"]);

/** str keeps only non-empty string search values so filters stay omitted when unset. */
function str(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

/** resolveCustomChannelView reports whether channelID uses a custom Channel UI, or null on read failure. */
async function resolveCustomChannelView(queryClient: QueryClient, channelID: string): Promise<boolean | null> {
  try {
    const channel = await queryClient.ensureQueryData({
      queryKey: channelKeys.detail(channelID),
      queryFn: () => readChannel(queryClient, channelID),
    });
    return !isLocalAgentChannelType(channel.type) && hasCustomChannelView(channel);
  } catch {
    return null;
  }
}

function PageFallback() {
  return (
    <div className="flex h-full min-h-60 items-center justify-center text-muted-foreground">
      <Spinner />
    </div>
  );
}

function PageError({ error, reset }: ErrorComponentProps) {
  return <Page><PageHeader title={shellText("PageOpenError")} /><LoadError resource="page" error={error} onRetry={reset} /></Page>;
}

const rootRoute = createRootRouteWithContext<RouterContext>()({ component: Outlet });

/** Login accepts only same-app redirect paths. Browsers can interpret a backslash as a slash in the host prefix. */
const loginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/login",
  beforeLoad: () => { if (hasLocalAdministrator()) throw redirect({ to: "/", replace: true }); },
  validateSearch: (s: Record<string, unknown>): { redirect?: string } => {
    const target = str(s.redirect);
    return { redirect: target?.startsWith("/") && !target.startsWith("//") && !target.includes("\\") ? target : undefined };
  },
  component: LoginPage,
});

/** appRoute guards every console page with GET /me; the server still authorizes each call.
 * Removing a login key from history must not trigger a second, unauthenticated /me request during sign-in.
 */
const appRoute = createRoute({
  getParentRoute: () => rootRoute,
  id: "app",
  beforeLoad: async ({ context, location }) => {
    const url = new URL(location.href, window.location.origin);
    const key = url.searchParams.get("k");
    if (key !== null) {
      url.searchParams.delete("k");
      const clean = url.pathname + url.search + url.hash;
      window.History.prototype.replaceState.call(window.history, window.history.state, "", clean);
      if (hasLocalAdministrator()) throw redirect({ href: clean, replace: true });
      try {
        const principal = await unwrap<Principal>(client.POST("/api/v1/login", { body: { key } }));
        context.queryClient.setQueryData(meKey, principal);
      } catch {
        context.queryClient.setQueryData(meKey, null);
        throw redirect({ to: "/login", search: { redirect: clean }, replace: true });
      }
      throw redirect({ href: clean, replace: true });
    }
    const user = await context.queryClient.fetchQuery(meQuery);
    if (!user) throw redirect({ to: "/login", search: { redirect: location.href }, replace: true });
    if (user.kind === "apikey" && !user.admin) {
      const allowLibrary = Boolean(user.libraryRead) && /^\/library(\/|$)/.test(location.pathname);
      const allowEntities = canReadAnyChannel(user) && /^\/entities(\/|$)/.test(location.pathname);
      const allowPlugins =
        canViewLibraryPlugins(user) &&
        (/^\/plugins\/?$/.test(location.pathname) || /^\/plugins\/[^/]+\/[^/]+(\/|$)/.test(location.pathname));
      const channelToolDetailMatch = /^\/ai\/tools\/channel\/([^/]+)\/[^/]+$/.exec(location.pathname);
      const isChannelToolsList = /^\/ai\/tools\/?$/.test(location.pathname) && Boolean(url.searchParams.get("channel")?.trim());
      const allowChannelTools = Boolean(channelToolDetailMatch) || isChannelToolsList;
      const allowed = /^\/(channels|chat)(\/|$)/.test(location.pathname) || allowLibrary || allowEntities || allowPlugins || allowChannelTools;
      if (!allowed) throw redirect({ to: "/channels", replace: true });
      const match = /^\/(?:channels|chat)\/([^/]+)/.exec(location.pathname);
      if (match && !canReadChannel(user, decodeURIComponent(match[1]))) throw redirect({ to: "/channels", replace: true });
      if (channelToolDetailMatch && !canReadChannel(user, decodeURIComponent(channelToolDetailMatch[1]))) {
        throw redirect({ to: "/channels", replace: true });
      }
      if (isChannelToolsList) {
        const chID = url.searchParams.get("channel")?.trim() ?? "";
        if (!chID || !canReadChannel(user, chID)) throw redirect({ to: "/channels", replace: true });
      }
      if (allowEntities) {
        const uri = url.searchParams.get("uri")?.trim();
        if (uri) {
          const parsed = parseIdentityReference(uri);
          if (parsed && !canReadChannel(user, parsed.channelID)) {
            throw redirect({ to: "/channels", replace: true });
          }
        }
      }
    }
    return { user };
  },
  pendingComponent: () => (
    <div className="flex min-h-dvh items-center justify-center text-muted-foreground">
      <Spinner />
    </div>
  ),
  component: AppLayout,
});

const settingsLayoutRoute = createRoute({
  getParentRoute: () => appRoute,
  id: "settings",
  component: SettingsShell,
});

function requireAdmin({ context }: { context: { user: Principal } }) {
  if (!context.user.admin) throw redirect({ to: "/channels", replace: true });
}

const settingsAdminRoute = createRoute({ getParentRoute: () => settingsLayoutRoute, id: "admin", beforeLoad: requireAdmin });

const libraryLayoutRoute = createRoute({
  getParentRoute: () => appRoute,
  id: "library",
  component: LibraryShell,
});

const channelLibraryRoute = createRoute({
  getParentRoute: () => appRoute,
  id: "channel-workspace",
  component: ChannelWorkspace,
});

// Generic so each path stays a literal type; typed links and params depend on it.
const child = <P extends string>(path: P) => ({ getParentRoute: () => appRoute, path });

const indexRoute = createRoute({
  ...child("/"),
  beforeLoad: ({ context }) => {
    throw redirect({ to: context.user.admin ? "/assistant" : "/channels", replace: true });
  },
});
const chatRoute = createRoute({ ...child("/chat"), component: lazyRouteComponent(() => import("@/pages/chat")) });
const chatChannelRoute = createRoute({
  ...child("/chat/$channelID"),
  beforeLoad: ({ params }) => {
    throw redirect({ to: "/channels/$channelID", params, replace: true });
  },
});
const chatSessionRoute = createRoute({
  getParentRoute: () => channelLibraryRoute,
  path: "/chat/$channelID/$sessionID",
  staticData: { channelSubnav: "view" as const },
  validateSearch: chatSearch,
  beforeLoad: async ({ context, params, search }) => {
    if ((await resolveCustomChannelView(context.queryClient, params.channelID)) === true) {
      throw redirect({
        to: "/channels/$channelID",
        params: { channelID: params.channelID },
        search: { session: params.sessionID, message: search.message, at: search.at },
        replace: true,
      });
    }
  },
  component: lazyRouteComponent(() => import("@/pages/chat")),
});
// The page is the parent so opening a session keeps it mounted: the first reply streams while
// the URL moves from /assistant to the new session, and a remount would abort that stream.
const assistantRoute = createRoute({
  ...child("/assistant"),
  validateSearch: (s: Record<string, unknown>): { prompt?: string; botID?: string } => ({
    prompt: str(s.prompt),
    botID: str(s.botID),
  }),
  component: lazyRouteComponent(() => import("@/pages/assistant")),
});
const assistantIndexRoute = createRoute({ getParentRoute: () => assistantRoute, path: "/" });
const assistantSessionRoute = createRoute({ getParentRoute: () => assistantRoute, path: "$sessionID" });
const channelRoute = createRoute({
  getParentRoute: () => channelLibraryRoute,
  path: "/channels/$channelID",
  staticData: { channelSubnav: "view" as const },
  validateSearch: (s: Record<string, unknown>): {
    tab?: string;
    dir?: "contacts" | "groups";
    contact?: string;
    group?: string;
    session?: string;
    message?: string;
    at?: string;
    view?: string;
    subpath?: string;
    defaultView?: string;
    [key: string]: string | undefined;
  } => ({
    ...extraRouteParams(s, CHANNEL_SEARCH_KEYS),
    tab: str(s.tab),
    dir: s.dir === "contacts" || s.dir === "groups" ? s.dir : undefined,
    contact: str(s.contact),
    group: str(s.group),
    session: str(s.session),
    message: str(s.message),
    at: chatTime(s.at),
    view: str(s.view),
    subpath: str(s.subpath),
    defaultView: s.defaultView === 1 || str(s.defaultView) === "1" ? "1" : undefined,
  }),
  beforeLoad: async ({ context, params, search }) => {
    if (search.tab === "tools") throw redirect({ to: "/channels/$channelID/tools", params, search: {}, replace: true });
    if (search.tab === "events") throw redirect({ to: "/events", search: { channelID: params.channelID }, replace: true });
    if (search.tab === "overview") throw redirect({ to: "/channels/$channelID", params, search: {}, replace: true });
    if (search.group && search.contact) {
      throw redirect({ to: "/channels/$channelID", params, search: { ...search, contact: undefined }, replace: true });
    }
    if (search.session && (await resolveCustomChannelView(context.queryClient, params.channelID)) === false) {
      throw redirect({
        to: "/chat/$channelID/$sessionID",
        params: { channelID: params.channelID, sessionID: search.session },
        search: { message: search.message, at: search.at },
        replace: true,
      });
    }
  },
  component: lazyRouteComponent(() => import("@/pages/channel-detail")),
});
const channelInfoRoute = createRoute({
  getParentRoute: () => settingsLayoutRoute,
  path: "/channels/$channelID/info",
  component: lazyRouteComponent(() => import("@/pages/channel-info")),
});
const channelToolsRoute = createRoute({
  getParentRoute: () => channelLibraryRoute,
  path: "/channels/$channelID/tools",
  validateSearch: (s: Record<string, unknown>): { tool?: string } => ({ tool: str(s.tool) }),
  beforeLoad: ({ params, search }) => {
    if (search.tool) {
      throw redirect({
        to: "/ai/tools/channel/$channelID/$toolName",
        params: { channelID: params.channelID, toolName: search.tool },
        replace: true,
      });
    }
    throw redirect({
      to: "/ai/tools",
      search: { channel: params.channelID },
      replace: true,
    });
  },
});
const channelEventsRoute = createRoute({
  getParentRoute: () => channelLibraryRoute,
  path: "/channels/$channelID/events",
  beforeLoad: ({ params }) => {
    throw redirect({ to: "/events", search: { channelID: params.channelID }, replace: true });
  },
});
const channelSessionRedirectRoute = createRoute({
  ...child("/channels/$channelID/sessions/$sessionID"),
  beforeLoad: ({ params, search }) => {
    throw redirect({ to: "/chat/$channelID/$sessionID", params, search: chatSearch(search as Record<string, unknown>), replace: true });
  },
});
const entitiesRoute = createRoute({
  ...child("/entities"),
  validateSearch: (s: Record<string, unknown>): {
    uri?: string;
    scope?: "all" | "account";
    tab?: "overview" | "messages" | "relations" | "content";
    session?: string;
    message?: string;
    at?: string;
    view?: string;
    channelID?: string;
    morningID?: string;
    archiveReason?: "source_missing" | "channel_disabled" | "channel_removed";
    sort?: "default" | "activity" | "refs" | "name";
    q?: string;
    subpath?: string;
    defaultView?: string;
    [key: string]: string | undefined;
  } => ({
    ...extraRouteParams(s, ENTITIES_SEARCH_KEYS),
    uri: str(s.uri),
    scope: s.scope === "all" || s.scope === "account" ? s.scope : undefined,
    tab:
      s.tab === "overview" || s.tab === "messages" || s.tab === "relations" || s.tab === "content"
        ? s.tab
        : undefined,
    session: str(s.session),
    message: str(s.message),
    at: str(s.at),
    view: str(s.view),
    channelID: str(s.channelID),
    morningID: str(s.morningID),
    archiveReason:
      s.archiveReason === "source_missing" || s.archiveReason === "channel_disabled" || s.archiveReason === "channel_removed"
        ? s.archiveReason
        : undefined,
    sort:
      s.sort === "default" || s.sort === "activity" || s.sort === "refs" || s.sort === "name"
        ? s.sort
        : undefined,
    q: str(s.q),
    subpath: str(s.subpath),
    defaultView: str(s.defaultView),
  }),
  component: lazyRouteComponent(() => import("@/pages/entities"), "EntitiesPage"),
});
function automationsListSearch(s: Record<string, unknown>): {
  filter?: string;
  source?: string;
  perm?: string;
  botID?: string;
  q?: string;
} {
  return {
    filter: str(s.filter),
    source: str(s.source),
    perm: str(s.perm),
    botID: str(s.botID),
    q: str(s.q),
  };
}

function botsListSearch(s: Record<string, unknown>): {
  filter?: string;
  q?: string;
} {
  return {
    filter: str(s.filter),
    q: str(s.q),
  };
}

function runsListSearch(s: Record<string, unknown>): {
  view?: string;
  botID?: string;
  q?: string;
  hideQuiet?: boolean;
  automationID?: string;
  originKind?: string;
  status?: string;
  source?: string;
} {
  return {
    view: str(s.view),
    botID: str(s.botID),
    q: str(s.q),
    hideQuiet:
      s.hideQuiet === false || s.hideQuiet === "false" || s.hideQuiet === "0"
        ? false
        : s.hideQuiet === true || s.hideQuiet === "true" || s.hideQuiet === "1"
          ? true
          : undefined,
    automationID: str(s.automationID),
    originKind: str(s.originKind),
    status: str(s.status),
    source: str(s.source),
  };
}

function attentionListSearch(s: Record<string, unknown>): {
  bucket?: string;
  botID?: string;
  q?: string;
} {
  return {
    bucket: str(s.bucket),
    botID: str(s.botID),
    q: str(s.q),
  };
}

function outboxListSearch(s: Record<string, unknown>): {
  status?: string;
  channelID?: string;
  botID?: string;
  authorKind?: string;
  requested?: "send" | "draft";
  q?: string;
} {
  return {
    status: str(s.status),
    channelID: str(s.channelID),
    botID: str(s.botID),
    authorKind: str(s.authorKind),
    requested: s.requested === "send" || s.requested === "draft" ? s.requested : undefined,
    q: str(s.q),
  };
}

const automationsRoute = createRoute({
  ...child("/automations"),
  validateSearch: (s: Record<string, unknown>): ReturnType<typeof automationsListSearch> & { automationID?: string } => ({
    ...automationsListSearch(s),
    automationID: str(s.automationID),
  }),
  beforeLoad: ({ search }) => {
    if (search.automationID) {
      throw redirect({
        to: "/automations/$automationID",
        params: { automationID: search.automationID },
        search: {
          filter: search.filter,
          perm: search.perm,
          botID: search.botID,
          q: search.q,
        },
        replace: true,
      });
    }
  },
  component: lazyRouteComponent(() => import("@/pages/automations")),
});
const automationNewRoute = createRoute({
  ...child("/automations/new"),
  validateSearch: (s: Record<string, unknown>): { botID?: string; template?: string } => ({
    botID: str(s.botID),
    template: str(s.template),
  }),
  component: lazyRouteComponent(() => import("@/pages/automation-new")),
});
const automationRoute = createRoute({
  ...child("/automations/$automationID"),
  validateSearch: automationsListSearch,
  component: lazyRouteComponent(() => import("@/pages/automation-detail")),
});
const automationEditRoute = createRoute({ ...child("/automations/$automationID/edit"), component: lazyRouteComponent(() => import("@/pages/automation-edit")) });
const botsRoute = createRoute({
  ...child("/bots"),
  validateSearch: (s: Record<string, unknown>): ReturnType<typeof botsListSearch> & { botID?: string } => ({
    ...botsListSearch(s),
    botID: str(s.botID),
  }),
  beforeLoad: ({ search }) => {
    if (search.botID) {
      throw redirect({
        to: "/bots/$botID",
        params: { botID: search.botID },
        search: {
          filter: search.filter,
          q: search.q,
        },
        replace: true,
      });
    }
  },
  component: lazyRouteComponent(() => import("@/pages/bots")),
});
const botNewRoute = createRoute({
  ...child("/bots/new"),
  component: lazyRouteComponent(() => import("@/pages/bot-new")),
});
const botDetailRoute = createRoute({
  ...child("/bots/$botID"),
  validateSearch: botsListSearch,
  component: lazyRouteComponent(() => import("@/pages/bot-detail")),
});
const botMCPRoute = createRoute({
  ...child("/bots/$botID/mcp"),
  component: lazyRouteComponent(() => import("@/pages/bot-mcp")),
});
function eventsListSearch(s: Record<string, unknown>): {
  view?: "acted" | "any" | "live";
  channelID?: string;
  type?: string;
  outcome?: string;
  sessionID?: string;
  messageID?: string;
  automationID?: string;
  range?: string;
  from?: string;
  to?: string;
  eventID?: string;
  layout?: "list" | "session";
  q?: string;
} {
  const rawType = Array.isArray(s.type)
    ? s.type.filter((item): item is string => typeof item === "string" && item.trim() !== "").join(",")
    : str(s.type);
  return {
    view: s.view === "acted" || s.view === "any" || s.view === "live" ? s.view : undefined,
    channelID: str(s.channelID),
    type: rawType || undefined,
    outcome: str(s.outcome),
    sessionID: str(s.sessionID),
    messageID: str(s.messageID),
    automationID: str(s.automationID),
    range: str(s.range),
    from: str(s.from),
    to: str(s.to),
    eventID: str(s.eventID),
    layout: s.layout === "list" || s.layout === "session" ? s.layout : undefined,
    q: str(s.q),
  };
}

const runsRoute = createRoute({
  ...child("/runs"),
  validateSearch: runsListSearch,
  component: lazyRouteComponent(() => import("@/pages/runs")),
});
const runRoute = createRoute({
  ...child("/runs/$runID"),
  validateSearch: runsListSearch,
  component: lazyRouteComponent(() => import("@/pages/run-detail")),
});
const eventsRoute = createRoute({
  ...child("/events"),
  validateSearch: eventsListSearch,
  component: lazyRouteComponent(() => import("@/pages/events")),
});
const agentSessionsRoute = createRoute({ ...child("/agent-sessions"), component: lazyRouteComponent(() => import("@/pages/agent-session"), "AgentSessionsPage") });
const agentSessionRoute = createRoute({
  ...child("/agent-sessions/$agentSessionID"),
  validateSearch: (s: Record<string, unknown>): { inputEntryID?: string } => ({ inputEntryID: str(s.inputEntryID) }),
  component: lazyRouteComponent(() => import("@/pages/agent-session")),
});
const attentionRoute = createRoute({
  ...child("/attention"),
  validateSearch: (s: Record<string, unknown>): ReturnType<typeof attentionListSearch> & {
    itemID?: string;
    outboxID?: string;
  } => ({
    ...attentionListSearch(s),
    itemID: str(s.itemID),
    outboxID: str(s.outboxID),
  }),
  beforeLoad: ({ search }) => {
    if (search.itemID) {
      throw redirect({
        to: "/attention/$itemID",
        params: { itemID: search.itemID },
        search: {
          bucket: search.bucket,
          botID: search.botID,
          q: search.q,
        },
        replace: true,
      });
    }
    if (search.outboxID) {
      throw redirect({
        to: "/outbox/$outboxID",
        params: { outboxID: search.outboxID },
        search: {},
        replace: true,
      });
    }
  },
  component: lazyRouteComponent(() => import("@/pages/attention")),
});
const attentionDetailRoute = createRoute({
  ...child("/attention/$itemID"),
  validateSearch: attentionListSearch,
  component: lazyRouteComponent(() => import("@/pages/attention-detail")),
});
const outboxRoute = createRoute({
  ...child("/outbox"),
  validateSearch: (s: Record<string, unknown>): ReturnType<typeof outboxListSearch> & {
    bucket?: string;
    view?: string;
    itemID?: string;
    outboxID?: string;
  } => ({
    ...outboxListSearch(s),
    bucket: str(s.bucket),
    view: str(s.view),
    itemID: str(s.itemID),
    outboxID: str(s.outboxID),
  }),
  beforeLoad: ({ search }) => {
    if (
      search.bucket ||
      search.itemID ||
      search.status === "__actions__" ||
      search.status === "__attention__"
    ) {
      const mappedBucket =
        search.bucket ??
        (search.status === "__actions__"
          ? "action"
          : search.status === "__attention__"
            ? "attention"
            : undefined);
      if (search.itemID) {
        throw redirect({
          to: "/attention/$itemID",
          params: { itemID: search.itemID },
          search: {
            bucket: mappedBucket,
            botID: search.botID,
            q: search.q,
          },
          replace: true,
        });
      }
      if (search.outboxID) {
        throw redirect({
          to: "/outbox/$outboxID",
          params: { outboxID: search.outboxID },
          search: {},
          replace: true,
        });
      }
      throw redirect({
        to: "/attention",
        search: {
          bucket: mappedBucket,
          botID: search.botID,
          q: search.q,
        },
        replace: true,
      });
    }
    if (search.outboxID) {
      throw redirect({
        to: "/outbox/$outboxID",
        params: { outboxID: search.outboxID },
        search: {
          status: search.status,
          channelID: search.channelID,
          botID: search.botID,
          authorKind: search.authorKind,
          requested: search.requested,
          q: search.q,
        },
        replace: true,
      });
    }
    if (search.view === "sending") {
      throw redirect({
        to: "/outbox",
        search: {
          status: search.status ?? "scheduled,pending,running",
          channelID: search.channelID,
          botID: search.botID,
          authorKind: search.authorKind,
          requested: search.requested,
          q: search.q,
        },
        replace: true,
      });
    }
  },
  component: lazyRouteComponent(() => import("@/pages/outbox")),
});
const outboxNewRoute = createRoute({
  ...child("/outbox/new"),
  validateSearch: (s: Record<string, unknown>): { channelID?: string; sessionID?: string } => ({
    channelID: str(s.channelID),
    sessionID: str(s.sessionID),
  }),
  component: lazyRouteComponent(() => import("@/pages/outbox-new")),
});
const outboxDetailRoute = createRoute({
  ...child("/outbox/$outboxID"),
  validateSearch: outboxListSearch,
  component: lazyRouteComponent(() => import("@/pages/outbox-detail")),
});
const webhooksRoute = createRoute({ getParentRoute: () => settingsLayoutRoute, path: "/webhooks", component: lazyRouteComponent(() => import("@/pages/webhooks")) });
const webhookNewRoute = createRoute({ getParentRoute: () => settingsLayoutRoute, path: "/webhooks/new", component: lazyRouteComponent(() => import("@/pages/webhook-new")) });
const webhookRoute = createRoute({ getParentRoute: () => settingsLayoutRoute, path: "/webhooks/$webhookID", component: lazyRouteComponent(() => import("@/pages/webhook-detail")) });
const webhookEditRoute = createRoute({ getParentRoute: () => settingsLayoutRoute, path: "/webhooks/$webhookID/edit", component: lazyRouteComponent(() => import("@/pages/webhook-edit")) });
const filesRoute = createRoute({ getParentRoute: () => libraryLayoutRoute, path: "/uploads", component: lazyRouteComponent(() => import("@/pages/files")) });
const modelsRoute = createRoute({ getParentRoute: () => settingsLayoutRoute, path: "/ai/models", component: lazyRouteComponent(() => import("@/pages/models")) });
const modelNewPickRoute = createRoute({ getParentRoute: () => settingsLayoutRoute, path: "/ai/models/new", component: lazyRouteComponent(() => import("@/pages/model-provider-pick")) });
const modelNewFormRoute = createRoute({
  getParentRoute: () => settingsLayoutRoute,
  path: "/ai/models/new/$preset",
  validateSearch: (s: Record<string, unknown>): { baseURL?: string } => ({
    baseURL: str(s.baseURL),
  }),
  component: lazyRouteComponent(() => import("@/pages/model-provider-new")),
});
const modelProviderEditRoute = createRoute({
  getParentRoute: () => settingsLayoutRoute,
  path: "/ai/models/$providerID",
  validateSearch: (s: Record<string, unknown>): { manualAdd?: string; expandModel?: string } => ({
    manualAdd: str(s.manualAdd),
    expandModel: str(s.expandModel),
  }),
  component: lazyRouteComponent(() => import("@/pages/model-provider-edit")),
});
const skillsRoute = createRoute({
  getParentRoute: () => settingsLayoutRoute,
  path: "/ai/skills",
  validateSearch: (s: Record<string, unknown>): { edit?: string; channel?: string } => ({
    edit: str(s.edit),
    channel: str(s.channel),
  }),
  beforeLoad: ({ search }) => {
    if (search.edit) {
      throw redirect({
        to: "/ai/skills/$skillID",
        params: { skillID: search.edit },
        search: { edit: "1" },
        replace: true,
      });
    }
  },
  component: lazyRouteComponent(() => import("@/pages/skills")),
});
const skillNewRoute = createRoute({
  getParentRoute: () => settingsLayoutRoute,
  path: "/ai/skills/new",
  component: lazyRouteComponent(() => import("@/pages/skill-detail"), "SkillNewPage"),
});
const skillDetailRoute = createRoute({
  getParentRoute: () => settingsLayoutRoute,
  path: "/ai/skills/$skillID",
  validateSearch: (s: Record<string, unknown>): { edit?: string } => ({
    edit: s.edit === 1 || str(s.edit) === "1" ? "1" : undefined,
  }),
  component: lazyRouteComponent(() => import("@/pages/skill-detail"), "SkillDetailPage"),
});
const skillEditRedirectRoute = createRoute({
  getParentRoute: () => settingsLayoutRoute,
  path: "/ai/skills/$skillID/edit",
  beforeLoad: ({ params }) => {
    throw redirect({
      to: "/ai/skills/$skillID",
      params: { skillID: params.skillID },
      search: { edit: "1" },
      replace: true,
    });
  },
});
const libraryRoute = createRoute({ getParentRoute: () => libraryLayoutRoute, path: "/library", component: lazyRouteComponent(() => import("@/pages/library")) });
const pluginsRoute = createRoute({
  getParentRoute: () => settingsLayoutRoute,
  path: "/plugins",
  beforeLoad: ({ context, location }) => {
    if (!context.user.admin) return;
    const params = new URLSearchParams(location.searchStr);
    const pkg = params.get("package")?.trim();
    const doc = params.get("document")?.trim();
    if (params.get("install") === "1") {
      throw redirect({ to: "/settings/plugins/discover", replace: true });
    }
    if (pkg) {
      throw redirect({
        to: "/settings/plugins/installed/$name",
        params: { name: pkg },
        search: { ...(doc ? { tab: "intro", doc } : {}) },
        replace: true,
      });
    }
    throw redirect({ to: "/settings/plugins", replace: true });
  },
  component: lazyRouteComponent(() => import("@/pages/plugins")),
});
const pluginsInstalledRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/settings/plugins",
  component: lazyRouteComponent(() => import("@/pages/plugins-installed")),
});
const pluginsDiscoverRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/settings/plugins/discover",
  component: lazyRouteComponent(() => import("@/pages/plugins-discover")),
});
const pluginsReviewRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/settings/plugins/review",
  validateSearch: (s: Record<string, unknown>): { source?: string; name?: string } => ({
    source: str(s.source),
    name: str(s.name),
  }),
  component: lazyRouteComponent(() => import("@/pages/plugins-review")),
});
const pluginsGlobalSettingsRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/settings/plugins/settings",
  component: lazyRouteComponent(() => import("@/pages/plugins-global-settings")),
});
const pluginDetailRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/settings/plugins/installed/$name",
  validateSearch: (s: Record<string, unknown>): { tab?: string; view?: string; doc?: string; at?: string; tool?: string } => ({
    tab: str(s.tab),
    view: str(s.view),
    doc: str(s.doc),
    at: str(s.at),
    tool: str(s.tool),
  }),
  component: lazyRouteComponent(() => import("@/pages/plugin-detail")),
});
const pluginViewRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/plugins/$pluginName/$pageID",
  validateSearch: (s: Record<string, unknown>): {
    reference?: string;
    session?: string;
    message?: string;
    at?: string;
    view?: string;
    subpath?: string;
    action?: string;
    channelID?: string;
    [key: string]: string | undefined;
  } => ({
    ...extraRouteParams(s, PLUGIN_VIEW_SEARCH_KEYS),
    reference: str(s.reference),
    session: str(s.session),
    message: str(s.message),
    at: str(s.at),
    view: str(s.view),
    subpath: str(s.subpath),
    action: str(s.action),
    channelID: str(s.channelID),
  }),
  component: lazyRouteComponent(() => import("@/pages/plugins"), "PluginViewPage"),
  remountDeps: ({ params }) => `${params.pluginName}/${params.pageID}`,
});
const toolsRoute = createRoute({
  getParentRoute: () => settingsLayoutRoute,
  path: "/ai/tools",
  validateSearch: (s: Record<string, unknown>): { channel?: string } => ({
    channel: str(s.channel),
  }),
  component: lazyRouteComponent(() => import("@/pages/tools")),
});
const toolNewRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/ai/tools/new",
  component: lazyRouteComponent(() => import("@/pages/tool-form"), "ToolNewPage"),
});
const toolChannelDetailRoute = createRoute({
  getParentRoute: () => settingsLayoutRoute,
  path: "/ai/tools/channel/$channelID/$toolName",
  component: lazyRouteComponent(() => import("@/pages/tool-detail"), "ChannelToolDetailPage"),
});
const toolBuiltinDetailRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/ai/tools/builtin/$toolID",
  component: lazyRouteComponent(() => import("@/pages/tool-detail"), "BuiltinToolDetailPage"),
});
const toolCustomDetailRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/ai/tools/custom/$toolID",
  component: lazyRouteComponent(() => import("@/pages/tool-detail"), "CustomToolDetailPage"),
});
const toolCustomEditRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/ai/tools/custom/$toolID/edit",
  component: lazyRouteComponent(() => import("@/pages/tool-form"), "ToolEditPage"),
});
const toolPluginDetailRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/ai/tools/plugin/$pluginName/$toolName",
  component: lazyRouteComponent(() => import("@/pages/tool-detail"), "PluginToolDetailPage"),
});
const toolMCPDetailRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/ai/tools/mcp/$serverID/$toolName",
  component: lazyRouteComponent(() => import("@/pages/tool-detail"), "MCPToolDetailPage"),
});
const mcpServersRoute = createRoute({ getParentRoute: () => settingsAdminRoute, path: "/ai/mcp", component: lazyRouteComponent(() => import("@/pages/mcp-servers")) });
const mcpServerNewRoute = createRoute({ getParentRoute: () => settingsAdminRoute, path: "/ai/mcp/new", component: lazyRouteComponent(() => import("@/pages/mcp-server-form"), "MCPServerNewPage") });
const mcpImportRoute = createRoute({ getParentRoute: () => settingsAdminRoute, path: "/ai/mcp/import", component: lazyRouteComponent(() => import("@/pages/mcp-import")) });
const mcpServerDetailRoute = createRoute({ getParentRoute: () => settingsAdminRoute, path: "/ai/mcp/$serverID", component: lazyRouteComponent(() => import("@/pages/mcp-server-detail")) });
const mcpServerToolsRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/ai/mcp/$serverID/tools",
  validateSearch: (s: Record<string, unknown>): { tool?: string } => ({ tool: str(s.tool) }),
  component: lazyRouteComponent(() => import("@/pages/mcp-server-detail"), "MCPServerToolsPage"),
});
const mcpServerResourcesRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/ai/mcp/$serverID/resources",
  component: lazyRouteComponent(() => import("@/pages/mcp-server-detail"), "MCPServerResourcesPage"),
});
const mcpServerEditRoute = createRoute({ getParentRoute: () => settingsAdminRoute, path: "/ai/mcp/$serverID/edit", component: lazyRouteComponent(() => import("@/pages/mcp-server-form"), "MCPServerEditPage") });
const channelsSettingsRoute = createRoute({ getParentRoute: () => settingsLayoutRoute, path: "/channels", component: lazyRouteComponent(() => import("@/pages/channels")) });
const remotesRoute = createRoute({ getParentRoute: () => settingsAdminRoute, path: "/admin/remotes", component: lazyRouteComponent(() => import("@/pages/remotes")) });
const remoteNewRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/admin/remotes/new",
  validateSearch: (s: Record<string, unknown>): { url?: string } => ({
    url: str(s.url),
  }),
  component: lazyRouteComponent(() => import("@/pages/remote-connect"), "RemoteNewPage"),
});
const remoteDetailRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/admin/remotes/$remoteID",
  validateSearch: (s: Record<string, unknown>): { tab?: "offered" | "shared" } => ({
    tab: s.tab === "offered" || s.tab === "shared" ? s.tab : undefined,
  }),
  component: lazyRouteComponent(() => import("@/pages/remote-detail")),
});
const remoteConnectRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/admin/remotes/$remoteID/connect",
  validateSearch: (s: Record<string, unknown>): { mode?: "update-key" | "replace" } => ({
    mode: s.mode === "update-key" || s.mode === "replace" ? s.mode : undefined,
  }),
  component: lazyRouteComponent(() => import("@/pages/remote-connect"), "RemoteConnectPage"),
});
const adminKeysRoute = createRoute({ getParentRoute: () => settingsAdminRoute, path: "/admin/apikeys", component: lazyRouteComponent(() => import("@/pages/admin-apikeys")) });
const adminKeyNewRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/admin/apikeys/new",
  validateSearch: (s: Record<string, unknown>): {
    preset?: "device_link" | "channel_register" | "custom";
    from?: "network" | "remotes" | "apikeys" | "remote-detail";
    remoteID?: string;
  } => ({
    preset:
      s.preset === "device_link" || s.preset === "channel_register" || s.preset === "custom"
        ? s.preset
        : undefined,
    from:
      s.from === "network" || s.from === "remotes" || s.from === "apikeys" || s.from === "remote-detail"
        ? s.from
        : undefined,
    remoteID: str(s.remoteID),
  }),
  component: lazyRouteComponent(() => import("@/pages/admin-apikey-form"), "AdminAPIKeyNewPage"),
});
const adminKeyEditRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/admin/apikeys/$apiKeyID",
  validateSearch: (s: Record<string, unknown>): {
    from?: "remotes" | "remote-detail" | "apikeys";
    remoteID?: string;
  } => ({
    from: s.from === "remotes" || s.from === "remote-detail" || s.from === "apikeys" ? s.from : undefined,
    remoteID: str(s.remoteID),
  }),
  component: lazyRouteComponent(() => import("@/pages/admin-apikey-form"), "AdminAPIKeyEditPage"),
});
const adminNetworkRoute = createRoute({ getParentRoute: () => settingsAdminRoute, path: "/admin/network", component: lazyRouteComponent(() => import("@/pages/admin-network")) });
const adminAboutRoute = createRoute({ getParentRoute: () => settingsAdminRoute, path: "/admin/about", component: lazyRouteComponent(() => import("@/pages/admin-about")) });
const adminSystemRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/admin/system",
  component: lazyRouteComponent(() => import("@/pages/admin-system")),
});
const adminAlertsRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/admin/alerts",
  component: lazyRouteComponent(() => import("@/pages/admin-alerts")),
});
const adminNotificationsRoute = createRoute({
  getParentRoute: () => settingsAdminRoute,
  path: "/admin/notifications",
  component: lazyRouteComponent(() => import("@/pages/admin-notifications")),
});
const adminStorageRoute = createRoute({ getParentRoute: () => settingsAdminRoute, path: "/admin/storage", component: lazyRouteComponent(() => import("@/pages/admin-storage")) });
const adminStorageNewRoute = createRoute({ getParentRoute: () => settingsAdminRoute, path: "/admin/storage/new", component: lazyRouteComponent(() => import("@/pages/admin-storage-form"), "AdminStorageNewPage") });
const adminStorageEditRoute = createRoute({ getParentRoute: () => settingsAdminRoute, path: "/admin/storage/$storageID", component: lazyRouteComponent(() => import("@/pages/admin-storage-form"), "AdminStorageEditPage") });
const notFoundRoute = createRoute({ ...child("$"), component: lazyRouteComponent(() => import("@/pages/not-found")) });

const routeTree = rootRoute.addChildren([
  loginRoute,
  appRoute.addChildren([
    indexRoute,
    chatRoute,
    chatChannelRoute,
    assistantRoute.addChildren([assistantIndexRoute, assistantSessionRoute]),
    channelLibraryRoute.addChildren([channelRoute, channelToolsRoute, channelEventsRoute, chatSessionRoute]),
    channelSessionRedirectRoute,
    entitiesRoute,
    automationsRoute,
    automationNewRoute,
    automationRoute,
    automationEditRoute,
    botsRoute,
    botNewRoute,
    botDetailRoute,
    botMCPRoute,
    runsRoute,
    runRoute,
    eventsRoute,
    agentSessionsRoute,
    agentSessionRoute,
    attentionRoute,
    attentionDetailRoute,
    outboxRoute,
    outboxNewRoute,
    outboxDetailRoute,
    settingsLayoutRoute.addChildren([
      channelsSettingsRoute, channelInfoRoute, webhooksRoute, webhookNewRoute, webhookRoute, webhookEditRoute, modelsRoute, modelNewPickRoute, modelNewFormRoute, modelProviderEditRoute, skillsRoute, skillNewRoute, skillDetailRoute, skillEditRedirectRoute, toolsRoute, toolChannelDetailRoute, pluginsRoute,
      settingsAdminRoute.addChildren([
        toolNewRoute,
        toolBuiltinDetailRoute,
        toolCustomDetailRoute,
        toolCustomEditRoute,
        toolPluginDetailRoute,
        toolMCPDetailRoute,
        mcpServersRoute,
        mcpServerNewRoute,
        mcpImportRoute,
        mcpServerDetailRoute,
        mcpServerToolsRoute,
        mcpServerResourcesRoute,
        mcpServerEditRoute,
        remotesRoute,
        remoteNewRoute,
        remoteDetailRoute,
        remoteConnectRoute,
        adminKeysRoute,
        adminKeyNewRoute,
        adminKeyEditRoute,
        adminNetworkRoute,
        adminAboutRoute,
        adminStorageRoute,
        adminStorageNewRoute,
        adminStorageEditRoute,
        adminSystemRoute,
        adminAlertsRoute,
        adminNotificationsRoute,
        pluginsInstalledRoute,
        pluginsDiscoverRoute,
        pluginsReviewRoute,
        pluginsGlobalSettingsRoute,
        pluginDetailRoute,
      ]),
    ]),
    pluginViewRoute,
    libraryLayoutRoute.addChildren([libraryRoute, filesRoute]),
    notFoundRoute,
  ]),
]);

/** The router preloads route code and runs guards. TanStack Query owns data caching. */
export function createAppRouter(queryClient: QueryClient, history?: RouterHistory) {
  return createRouter({
    routeTree,
    history,
    context: { queryClient },
    defaultPreload: "intent",
    defaultPreloadStaleTime: 0,
    defaultPendingComponent: PageFallback,
    defaultErrorComponent: PageError,
    defaultNotFoundComponent: lazyRouteComponent(() => import("@/pages/not-found")),
    scrollRestoration: true,
  });
}

declare module "@tanstack/react-router" {
  interface HistoryState { recordTitle?: string }
  interface Register {
    router: ReturnType<typeof createAppRouter>;
  }
}
