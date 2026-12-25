import { useEffect, useRef, useSyncExternalStore } from "react";
import { canViewWorkspacePlugins, notifyUnauthorized } from "./api";
import { useSession } from "./auth";
import { bridgeEvents, showDownloadedItem } from "./bridge";
import { toast } from "sonner";

/** CloudEvent is the WebSocket frame format published by /api/v1/events. */
export type CloudEvent = {
  id: string;
  source: string;
  type: string;
  time?: string;
  data: unknown;
};

export type ConnectionState = "connecting" | "open" | "closed";
export type ConnectionBannerState = "hidden" | "offline" | "recovered";

/** EVENTS_GAP is the server's notice that events for this connection were dropped while it read slowly. */
export const EVENTS_GAP = "morning.events.gap";
const OFFLINE_DEBOUNCE_MS = 1500;
const RECOVERED_HOLD_MS = 2000;

/** channelOf extracts the channel ID from a "/channels/<id>" source. */
export function channelOf(event: CloudEvent): string {
  return event.source.startsWith("/channels/") ? event.source.slice("/channels/".length) : "";
}

/** droppedCountOf extracts the positive dropped event count from a morning.events.gap payload. */
export function droppedCountOf(event: CloudEvent): number {
  const value = (event.data as { dropped?: unknown } | null | undefined)?.dropped;
  return typeof value === "number" && Number.isFinite(value) && value > 0 ? Math.floor(value) : 1;
}

type Listener = (event: CloudEvent) => void;

/**
 * EventStream keeps one shared same-origin WebSocket for the whole app. The browser
 * sends the session Cookie on the handshake; no credential goes into the URL. The server
 * keeps no replay, so subscribers refetch their queries after every socket open and after a
 * gap notice: the first open races their initial query, a reconnect skips the events sent while
 * it was down, and a gap reports events the server dropped for a slow connection.
 */
class EventStream {
  private disconnect?: () => void;
  private reconnectNow?: () => void;
  private listeners = new Set<Listener>();
  private stateListeners = new Set<(s: ConnectionState) => void>();
  private bannerListeners = new Set<(s: ConnectionBannerState) => void>();
  private resyncListeners = new Set<() => void>();
  private gapListeners = new Set<Listener>();
  private offlineTimer?: ReturnType<typeof setTimeout>;
  private recoveredTimer?: ReturnType<typeof setTimeout>;
  state: ConnectionState = "closed";
  offline = false;
  bannerState: ConnectionBannerState = "hidden";

  private clearBannerTimers() {
    if (this.offlineTimer !== undefined) {
      clearTimeout(this.offlineTimer);
      this.offlineTimer = undefined;
    }
    if (this.recoveredTimer !== undefined) {
      clearTimeout(this.recoveredTimer);
      this.recoveredTimer = undefined;
    }
  }

  private setBannerState(next: ConnectionBannerState) {
    if (this.bannerState === next) return;
    this.bannerState = next;
    this.bannerListeners.forEach((fn) => fn(next));
  }

  setState(state: ConnectionState, offline?: boolean) {
    this.state = state;
    if (offline !== undefined) {
      this.offline = offline;
      if (!offline && state === "closed") {
        this.clearBannerTimers();
        this.setBannerState("hidden");
      }
    }
    this.stateListeners.forEach((fn) => fn(state));
  }

  opened() {
    this.clearBannerTimers();
    const wasOfflineBanner = this.bannerState === "offline";
    this.setState("open", false);
    if (wasOfflineBanner) {
      this.setBannerState("recovered");
      this.recoveredTimer = setTimeout(() => {
        this.recoveredTimer = undefined;
        this.setBannerState("hidden");
      }, RECOVERED_HOLD_MS);
    } else {
      this.setBannerState("hidden");
    }
    this.resync();
  }

  private resync() {
    this.resyncListeners.forEach(fn => fn());
  }

  lost() {
    this.setState("closed", true);
    if (this.bannerState === "recovered") {
      this.clearBannerTimers();
      this.setBannerState("offline");
      return;
    }
    if (this.bannerState === "hidden" && this.offlineTimer === undefined) {
      this.offlineTimer = setTimeout(() => {
        this.offlineTimer = undefined;
        if (this.offline) this.setBannerState("offline");
      }, OFFLINE_DEBOUNCE_MS);
    }
  }

  retryNow() {
    this.reconnectNow?.();
  }

  publish(event: CloudEvent) {
    if (event.type === EVENTS_GAP) {
      this.resync();
      this.gapListeners.forEach((fn) => fn(event));
      return;
    }
    this.listeners.forEach(fn => fn(event));
  }

  subscribe(listener: Listener, connect: () => { disconnect: () => void; retryNow?: () => void }): () => void {
    this.listeners.add(listener);
    if (!this.disconnect) {
      const handle = connect();
      this.disconnect = handle.disconnect;
      this.reconnectNow = handle.retryNow;
    }
    return () => {
      this.listeners.delete(listener);
      if (this.listeners.size) return;
      this.disconnect?.();
      this.disconnect = undefined;
      this.reconnectNow = undefined;
      this.clearBannerTimers();
      this.setBannerState("hidden");
    };
  }

  onState(fn: (s: ConnectionState) => void): () => void {
    this.stateListeners.add(fn);
    return () => this.stateListeners.delete(fn);
  }

  onBannerState(fn: (s: ConnectionBannerState) => void): () => void {
    this.bannerListeners.add(fn);
    return () => this.bannerListeners.delete(fn);
  }

  /** onResync runs on every socket open, the first one included, and after every gap notice. */
  onResync(fn: () => void): () => void {
    this.resyncListeners.add(fn);
    return () => this.resyncListeners.delete(fn);
  }

  /** onGap receives morning.events.gap frames carrying server-reported dropped counts. */
  onGap(fn: Listener): () => void {
    this.gapListeners.add(fn);
    return () => this.gapListeners.delete(fn);
  }
}

export const events = new EventStream();

const subscribeBannerState = (update: () => void) => events.onBannerState(update);
const getBannerState = (): ConnectionBannerState => events.bannerState;

/** useEventStreamBanner reports the debounced connection pill state: hidden while healthy. */
export function useEventStreamBanner(): ConnectionBannerState {
  return useSyncExternalStore(subscribeBannerState, getBannerState);
}

/**
 * useEvents subscribes for the component lifetime; the latest handler is always used. resync is
 * the refetch that closes the no-replay gap, so it runs once per socket open or gap notice, not once per render.
 * A frame that cannot be parsed as JSON is ignored without closing the socket.
 */
export function useEvents(handler: Listener, resync?: () => void, active = true) {
  const { user, isAdmin } = useSession();
  const enabled = active && (isAdmin || canViewWorkspacePlugins(user));
  const ref = useRef(handler);
  const resyncRef = useRef(resync);
  useEffect(() => {
    ref.current = handler;
    resyncRef.current = resync;
  });
  useEffect(() => {
    if (!enabled) return;
    const offResync = events.onResync(() => resyncRef.current?.());
    const off = events.subscribe(event => ref.current(event), () => {
      const bridgeDisconnect = bridgeEvents(message => {
        try {
          const event = JSON.parse(message) as CloudEvent & { message?: string; action?: string; path?: string };
          if (event.type === "mygo:download") {
            if (event.action && event.path) {
              toast.success(event.message ?? "", {
                className: "download-notice",
                action: { label: event.action, onClick: () => { void showDownloadedItem(event.path!).catch(() => {}); } },
              });
            } else {
              toast.error(event.message ?? "");
            }
            return;
          }
          if (event.type === "mygo:open") events.opened();
          else if (event.type === "mygo:close") events.lost();
          else events.publish(event);
        } catch {
        }
      });
      if (bridgeDisconnect) {
        events.setState("connecting", false);
        return {
          disconnect: () => {
            bridgeDisconnect();
            events.setState("closed", false);
          },
        };
      }
      let socket: WebSocket;
      let retry = 0;
      let consecutiveHandshakeFailures = 0;
      let disposed = false;
      let authStopped = false;
      let timer: ReturnType<typeof setTimeout> | undefined;
      let probeGen = 0;
      let probeController: AbortController | undefined;
      let probeInFlight = false;

      function cancelProbe() {
        probeGen += 1;
        probeInFlight = false;
        if (probeController) {
          probeController.abort();
          probeController = undefined;
        }
      }

      function scheduleReconnect() {
        if (disposed || authStopped) return;
        const delay = Math.min(30000, 1000 * 2 ** retry) * (0.75 + Math.random() * 0.5);
        retry = Math.min(retry + 1, 5);
        timer = setTimeout(connect, delay);
      }

      function connect() {
        clearTimeout(timer);
        timer = undefined;
        if (disposed || authStopped) return;
        let opened = false;
        const protocol = location.protocol === "https:" ? "wss:" : "ws:";
        const current = new WebSocket(`${protocol}//${location.host}/api/v1/events`);
        socket = current;
        events.setState("connecting");
        current.onopen = () => {
          if (disposed || socket !== current) return;
          opened = true;
          retry = 0;
          consecutiveHandshakeFailures = 0;
          cancelProbe();
          events.opened();
        };
        current.onmessage = message => {
          if (disposed || socket !== current) return;
          try { events.publish(JSON.parse(String(message.data)) as CloudEvent); }
          catch {}
        };
        current.onclose = () => {
          current.onopen = current.onmessage = current.onclose = null;
          if (disposed || authStopped || socket !== current) return;
          events.lost();
          if (!opened) {
            consecutiveHandshakeFailures += 1;
            if (consecutiveHandshakeFailures >= 2 && typeof fetch === "function") {
              if (probeInFlight) return;
              probeGen += 1;
              const gen = probeGen;
              const controller = typeof AbortController === "function" ? new AbortController() : undefined;
              probeController = controller;
              probeInFlight = true;
              void fetch("/api/v1/me", {
                credentials: "include",
                ...(controller ? { signal: controller.signal } : {}),
              })
                .then((res) => {
                  if (disposed || authStopped || gen !== probeGen) return;
                  probeInFlight = false;
                  if (probeController === controller) probeController = undefined;
                  if (res.status === 401) {
                    authStopped = true;
                    clearTimeout(timer);
                    timer = undefined;
                    events.setState("closed", false);
                    notifyUnauthorized();
                    return;
                  }
                  scheduleReconnect();
                })
                .catch(() => {
                  if (disposed || authStopped || gen !== probeGen) return;
                  probeInFlight = false;
                  if (probeController === controller) probeController = undefined;
                  scheduleReconnect();
                });
              return;
            }
          }
          scheduleReconnect();
        };
      }
      connect();
      return {
        retryNow: () => {
          if (events.state === "open") return;
          cancelProbe();
          authStopped = false;
          retry = 0;
          consecutiveHandshakeFailures = 0;
          clearTimeout(timer);
          timer = undefined;
          socket.onopen = socket.onmessage = socket.onclose = null;
          socket.close();
          connect();
        },
        disconnect: () => {
          disposed = true;
          cancelProbe();
          clearTimeout(timer);
          timer = undefined;
          socket.onopen = socket.onmessage = socket.onclose = null;
          socket.close();
          events.setState("closed", false);
        },
      };
    });
    return () => {
      off();
      offResync();
    };
  }, [enabled]);
}
