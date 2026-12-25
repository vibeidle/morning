import type { AnyRouter } from "@tanstack/react-router";
import type { Receipt } from "./workspace";
import type { Table } from "./workspace-rows";

declare module "@tanstack/react-router" {
  interface HistoryState {
    workspaceViewMount?: string;
  }
}

type Pin = { table: string; view: string; source: string; tag: string };
const historyPins = new WeakMap<AnyRouter, Map<string, Pin>>();

export function workspaceViewPin(router: AnyRouter | undefined, table: string, view?: string, tag?: string) {
  const key = router?.state.location.state.__TSR_key;
  if (!router || !key || !view || !tag) return;
  const pins = historyPins.get(router) ?? new Map<string, Pin>();
  historyPins.set(router, pins);
  let pin = pins.get(key);
  if (!pin || pin.table !== table || pin.view !== view || pin.source !== tag) {
    pin = { table, view, source: tag, tag };
    pins.set(key, pin);
  }
  return pin;
}

export function advanceViewPins(
  router: AnyRouter | undefined,
  before: Table,
  item: NonNullable<Receipt["items"]>[number],
  latest?: Table,
) {
  const changed = new Map<string, { from: string; to: string }>();
  if (item.status !== "applied" || item.nodeID !== before.id) return changed;
  const next = new Map<string, string>();
  if (item.action === "updateView" && item.viewID && item.viewETag) next.set(item.viewID, item.viewETag);
  else if (item.action === "deleteView" && item.defaultViewID && item.defaultViewETag)
    next.set(item.defaultViewID, item.defaultViewETag);
  else if (item.definitionETag && latest?.id === before.id && latest.definitionETag === item.definitionETag)
    for (const view of latest.views) next.set(view.id, view.viewETag);
  for (const old of before.views) {
    const tag = next.get(old.id);
    if (tag && old.viewETag && tag !== old.viewETag) changed.set(old.id, { from: old.viewETag, to: tag });
  }
  if (router) {
    for (const pin of historyPins.get(router)?.values() ?? []) {
      const change = changed.get(pin.view);
      if (pin.table === before.id && change?.from === pin.tag) pin.tag = change.to;
    }
  }
  return changed;
}

export async function replaceViewPin(
  router: AnyRouter,
  entry: string | undefined,
  table: Pick<Table, "id" | "path">,
  view: string,
  tag: string,
) {
  const current = router.state.location;
  if (!entry || current.state.__TSR_key !== entry || current.pathname !== "/workspace") return;
  const query = new URLSearchParams(current.searchStr);
  const oldView = query.get("view"), oldTag = query.get("viewETag");
  const sameTable = query.has("nodeID") ? query.get("nodeID") === table.id : query.get("path") === table.path;
  if (!sameTable || (oldView && oldView !== view) || (oldView === view && oldTag === tag)) return;
  query.set("view", view);
  query.set("viewETag", tag);
  await router.navigate({
    href: current.pathname + "?" + query + (current.hash ? "#" + current.hash : ""),
    state: { ...current.state, workspaceViewMount: current.state.workspaceViewMount ?? JSON.stringify([table.id, oldView, oldTag]) },
    replace: true,
    ignoreBlocker: true,
  });
  historyPins.get(router)?.delete(entry);
}
