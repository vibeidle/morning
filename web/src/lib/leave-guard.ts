import { useEffect, useRef } from "react";
import { useBlocker, type UseBlockerOpts } from "@tanstack/react-router";

type ReloadGuard = {
  isBlocked: () => boolean;
  shouldBlock: () => boolean | Promise<boolean>;
};

const reloadGuards = new Set<ReloadGuard>();
let reloadListenerAttached = false;
let handlingReload = false;
let suppressingUnload = false;

function handleMorningReload(event: Event) {
  const active = [...reloadGuards].filter(guard => guard.isBlocked());
  if (!active.length) return;
  event.preventDefault();
  if (handlingReload) return;
  handlingReload = true;
  void (async () => {
    try {
      for (const guard of active) {
        if (await guard.shouldBlock()) return;
      }
      suppressingUnload = true;
      window.location.reload();
    } finally {
      handlingReload = false;
    }
  })();
}

function attachReloadListener() {
  if (reloadListenerAttached || typeof window === "undefined") return;
  reloadListenerAttached = true;
  window.addEventListener("morning:reload", handleMorningReload);
}

/**
 * Registers a reload guard for the app window's morning:reload event so View -> Reload and Cmd+R
 * run the same leave confirmation as in-app navigation.
 */
export function useReloadGuard(
  isBlocked: boolean | (() => boolean),
  shouldBlock: () => boolean | Promise<boolean>,
) {
  const blockedRef = useRef(isBlocked);
  const guardRef = useRef(shouldBlock);
  blockedRef.current = isBlocked;
  guardRef.current = shouldBlock;
  useEffect(() => {
    attachReloadListener();
    const entry: ReloadGuard = {
      isBlocked: () => typeof blockedRef.current === "function" ? blockedRef.current() : blockedRef.current,
      shouldBlock: () => guardRef.current(),
    };
    reloadGuards.add(entry);
    return () => {
      reloadGuards.delete(entry);
    };
  }, []);
}

/**
 * Shared leave guard covering router navigation, Go -> Back/Forward, browser beforeunload, and
 * app-window View -> Reload / Cmd+R.
 */
export function useLeaveGuard({
  shouldBlockFn,
  shouldBlockReload,
  enableBeforeUnload,
}: {
  shouldBlockFn: UseBlockerOpts["shouldBlockFn"];
  shouldBlockReload: () => boolean | Promise<boolean>;
  enableBeforeUnload: boolean | (() => boolean);
}) {
  useReloadGuard(enableBeforeUnload, shouldBlockReload);
  useBlocker({
    shouldBlockFn,
    enableBeforeUnload: () =>
      !suppressingUnload &&
      (typeof enableBeforeUnload === "function" ? enableBeforeUnload() : enableBeforeUnload),
  });
}
