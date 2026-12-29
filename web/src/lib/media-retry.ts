import { useEffect, useRef, useState } from "react";

/**
 * Delays before each automatic reload. Channel media may not be downloadable the moment a
 * message arrives, so a failed load is retried a bounded number of times, then left to the user.
 */
export const MEDIA_RETRY_DELAYS = [1000, 3000, 8000];

/** Concurrent media loads per source. Channels may rate-limit (429) a burst of requests. */
export const MEDIA_CONCURRENCY = 4;

type Waiter = { state: "waiting" | "granted" | "done"; grant: () => void };
const pools = new Map<string, { active: number; queue: Waiter[] }>();

function poolOf(href: string): string {
  if (/^https?:\/\//i.test(href)) return new URL(href).host;
  return "files";
}

function acquire(key: string, grant: () => void): () => void {
  let pool = pools.get(key);
  if (!pool) pools.set(key, (pool = { active: 0, queue: [] }));
  const p = pool;
  const waiter: Waiter = { state: "waiting", grant };
  const start = (w: Waiter) => {
    p.active++;
    w.state = "granted";
    w.grant();
  };
  if (p.active < MEDIA_CONCURRENCY) start(waiter);
  else p.queue.push(waiter);
  return () => {
    const was = waiter.state;
    waiter.state = "done";
    if (was === "waiting") p.queue.splice(p.queue.indexOf(waiter), 1);
    if (was !== "granted") return;
    p.active--;
    const next = p.queue.shift();
    if (next) start(next);
  };
}

type RetryState = { href?: string; attempt: number; nonce: number; status: "loading" | "loaded" | "failed" | "offline" };

async function probeOffline(href: string): Promise<boolean> {
  if (!href.startsWith("/files/")) return false;
  try {
    return (await fetch(href, { method: "HEAD", cache: "no-store" })).status === 503;
  } catch {
    return false;
  }
}

/**
 * Drive one media element with viewport gating, per-origin concurrency limiting, bounded backoff retries,
 * and offline 503 detection.
 */
export function useMediaRetry(href?: string) {
  const [state, setState] = useState<RetryState>({ href, attempt: 0, nonce: 0, status: "loading" });
  const [node, setNode] = useState<Element | null>(null);
  const [visible, setVisible] = useState(typeof IntersectionObserver === "undefined");
  const [granted, setGranted] = useState(false);
  const slot = useRef<(() => void) | undefined>(undefined);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  if (state.href !== href) setState({ href, attempt: 0, nonce: 0, status: "loading" });

  useEffect(() => {
    if (!node || visible) return;
    const observer = new IntersectionObserver((entries) => entries.some((e) => e.isIntersecting) && setVisible(true), {
      rootMargin: "400px",
    });
    observer.observe(node);
    return () => observer.disconnect();
  }, [node, visible]);

  const waiting = !!href && visible && state.status === "loading";
  useEffect(() => {
    if (!waiting) return;
    const end = acquire(poolOf(href!), () => setGranted(true));
    slot.current = end;
    return () => {
      end();
      slot.current = undefined;
      setGranted(false);
    };
  }, [waiting, href, state.nonce]);

  useEffect(
    () => () => {
      clearTimeout(timer.current);
      timer.current = undefined;
    },
    [href],
  );

  const done = () => {
    slot.current?.();
    slot.current = undefined;
  };
  const ready = waiting ? granted : state.status === "loaded";
  const src = href && ready ? (state.nonce ? `${href}${href.includes("?") ? "&" : "?"}r=${state.nonce}` : href) : undefined;
  const onLoad = () => {
    done();
    setState((s) => (s.href === href ? { ...s, status: "loaded" } : s));
  };
  const onError = () => {
    if (timer.current) return;
    done();
    void probeOffline(href!).then((offline) => {
      if (!offline) return;
      clearTimeout(timer.current);
      timer.current = undefined;
      setState((s) => (s.href === href ? { ...s, status: "offline" } : s));
    });
    if (state.attempt >= MEDIA_RETRY_DELAYS.length) {
      setState((s) => (s.href === href ? { ...s, status: "failed" } : s));
      return;
    }
    setGranted(false);
    const delay = MEDIA_RETRY_DELAYS[state.attempt] * (0.75 + Math.random() * 0.5);
    timer.current = setTimeout(() => {
      timer.current = undefined;
      setState((s) => (s.href === href ? { ...s, attempt: s.attempt + 1, nonce: s.nonce + 1 } : s));
    }, delay);
  };
  const retry = () => {
    clearTimeout(timer.current);
    timer.current = undefined;
    setState((s) => ({ ...s, attempt: 0, nonce: s.nonce + 1, status: "loading" }));
  };
  return { ref: setNode, src, status: state.status, onLoad, onError, retry };
}
