type ActivePlayback = {
  owner: string;
  token: number;
  pause: () => void;
};

let active: ActivePlayback | null = null;
let nextToken = 0;

/**
 * Claim exclusive audio/video playback across voice players, circular video notes, and lightbox videos.
 * Pauses any previous holder before returning a monotonic ownership token.
 */
export function claimPlayback(owner: string, pause: () => void): number {
  const prev = active;
  const token = ++nextToken;
  active = { owner, token, pause };
  if (prev && (prev.owner !== owner || prev.token !== token)) {
    try {
      prev.pause();
    } catch {
      return token;
    }
  }
  return token;
}

/** Release playback ownership only when owner and token still match the active holder. */
export function releasePlayback(owner: string, token: number): void {
  if (active && active.owner === owner && active.token === token) {
    active = null;
  }
}

/** Check whether owner and token still represent the current active playback holder. */
export function isActivePlayback(owner: string, token: number): boolean {
  return Boolean(active && active.owner === owner && active.token === token);
}

/** Pause and clear whichever media element currently holds playback. */
export function stopAllPlayback(): void {
  const prev = active;
  active = null;
  if (!prev) return;
  try {
    prev.pause();
  } catch {
    return;
  }
}

/** Report whether a media play() rejection is an AbortError caused by pause or preemption. */
export function isPlaybackAbortError(error: unknown): boolean {
  if (!error || typeof error !== "object") return false;
  return (error as { name?: unknown }).name === "AbortError";
}
