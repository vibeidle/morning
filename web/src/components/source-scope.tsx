import { useQueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";
import type { SessionRule } from "@/lib/api";
import { channelKey } from "@/lib/channels";
import { scopeLabels, sessionKey, type ScopeLabelLookup } from "@/lib/scope-labels";
import { shared } from "@/locales/shared";

type Scope = Pick<SessionRule, "channelID" | "sessionIDs">;

export function scopeIDs(rule: Scope): [string, string][] {
  return [[shared.channelID, rule.channelID], ...(rule.sessionIDs ?? []).map((id): [string, string] => [shared.sessionID, id])];
}

function scopeLabel(lookup: ScopeLabelLookup, { channelID, sessionIDs }: Scope) {
  const channel = lookup(channelKey(channelID));
  const missing = channel === null;
  const name = missing ? shared.unavailableChannel : channel || shared.channelCount;
  if (!sessionIDs?.length) return `${name} · ${shared.allSessions}`;
  const labels: string[] = [];
  let unnamed = 0;
  let unavailable = 0;
  for (const id of sessionIDs) {
    const session = lookup(sessionKey(channelID, id));
    if (missing || session === null) unavailable++;
    else if (session) labels.push(session);
    else unnamed++;
  }
  if (unavailable) labels.push(unavailable === 1 ? shared.unavailableSession : `${shared.unavailableSession} (${unavailable})`);
  if (unnamed) labels.push(shared.sessionsCount(unnamed));
  return [name, ...labels].join(" · ");
}

export function SourceScope(rule: Scope) {
  const labels = scopeLabels(useQueryClient());
  return useSyncExternalStore(labels.subscribe, () => scopeLabel(labels.lookup, rule));
}
