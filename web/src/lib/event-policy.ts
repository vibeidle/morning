export type EventDomain = "channel" | "automation" | "system";
export type PatternTarget = "webhook" | "automation";
export type EventVisualKind = "message" | "people" | "channel" | "run" | "outbox" | "bot" | "custom";
export type DotState = "ok" | "run" | "bad" | "warn" | "merged";

export const MAX_EVENT_NAME_BYTES = 128;
export const MAX_PLUGIN_EVENT_NAME_BYTES = 136;

export const CANONICAL_DOMAINS: readonly EventDomain[] = ["channel", "automation", "system"];

interface PrefixRule {
  prefix: string;
  domain: EventDomain;
  reserved?: boolean;
  closedStandard?: boolean;
  webhookExcluded?: boolean;
  automationExcluded?: boolean;
}

/**
 * Single authoritative prefix policy table mirroring internal/base/event/policy.go.
 */
const PREFIX_RULES: readonly PrefixRule[] = [
  // Morning-owned automation domain (webhook-eligible, automation-excluded).
  { prefix: "run.", domain: "automation", reserved: true, automationExcluded: true },
  { prefix: "outbox.", domain: "automation", reserved: true, automationExcluded: true },
  { prefix: "pending_action.", domain: "automation", reserved: true, automationExcluded: true },
  { prefix: "automation.", domain: "automation", reserved: true, automationExcluded: true },

  // Morning-owned system domain (webhook-eligible except plugin.view_event, automation-excluded).
  { prefix: "bot.", domain: "system", reserved: true, automationExcluded: true },
  { prefix: "plugin.", domain: "system", reserved: true, automationExcluded: true },
  { prefix: "system.", domain: "system", reserved: true, automationExcluded: true },

  // Morning-owned system domain (excluded from both webhooks and automations).
  { prefix: "chat.", domain: "system", reserved: true, webhookExcluded: true, automationExcluded: true },
  { prefix: "view.", domain: "system", reserved: true, webhookExcluded: true, automationExcluded: true },
  { prefix: "event.", domain: "system", reserved: true, webhookExcluded: true, automationExcluded: true },
  { prefix: "morning.", domain: "system", reserved: true, webhookExcluded: true, automationExcluded: true },
  { prefix: "webhook.", domain: "system", reserved: true, webhookExcluded: true, automationExcluded: true },
  { prefix: "remote.", domain: "system", reserved: true, webhookExcluded: true, automationExcluded: true },

  // Morning-owned channel domain (webhook-eligible, automation-excluded).
  { prefix: "directory.", domain: "channel", reserved: true, automationExcluded: true },

  // Closed standard channel prefixes.
  { prefix: "message.", domain: "channel", closedStandard: true, automationExcluded: true },
  { prefix: "subsession.", domain: "channel", closedStandard: true },
  { prefix: "channel.", domain: "channel", closedStandard: true },
  { prefix: "sync.", domain: "channel", closedStandard: true, webhookExcluded: true, automationExcluded: true },
  { prefix: "tools.", domain: "channel", closedStandard: true, webhookExcluded: true, automationExcluded: true },
  { prefix: "resources.", domain: "channel", closedStandard: true, webhookExcluded: true, automationExcluded: true },

  // Closed and currently empty standard prefixes.
  { prefix: "contact.", domain: "channel", closedStandard: true, webhookExcluded: true, automationExcluded: true },
  { prefix: "group.", domain: "channel", closedStandard: true, webhookExcluded: true, automationExcluded: true },
  { prefix: "session.", domain: "channel", closedStandard: true, webhookExcluded: true, automationExcluded: true },
  { prefix: "submessage.", domain: "channel", closedStandard: true, webhookExcluded: true, automationExcluded: true },
];

const CHANNEL_STANDARD_EVENTS = new Set([
  "message.created",
  "message.updated",
  "message.removed",
  "subsession.updated",
  "channel.updated",
  "sync.delta",
  "tools.changed",
  "resources.changed",
]);

const KNOWN_STANDARD_EVENTS = new Set([
  ...CHANNEL_STANDARD_EVENTS,
  "channel.status",
  "channel.offline",
]);

const WEBHOOK_EXCLUDED_EXACT = new Set([
  "plugin.view_event",
  "channel.directory.updated",
  "channel.removed",
  "system.notification_desktop",
  "system.notification_health",
]);

const WEBHOOK_EXCLUDED_PREFIXES = PREFIX_RULES.filter((r) => r.webhookExcluded).map((r) => r.prefix);
const AUTOMATION_EXCLUDED_PREFIXES = PREFIX_RULES.filter((r) => r.automationExcluded).map((r) => r.prefix);
const CLOSED_STANDARD_PREFIXES = PREFIX_RULES.filter((r) => r.closedStandard).map((r) => r.prefix);
const DELIVERABLE_AUTOMATION_PREFIXES = PREFIX_RULES.filter((r) => !r.webhookExcluded && r.domain === "automation").map((r) => r.prefix);
const DELIVERABLE_SYSTEM_PREFIXES = PREFIX_RULES.filter((r) => !r.webhookExcluded && r.domain === "system").map((r) => r.prefix);
const WEBHOOK_CLOSED_STANDARD_ALLOWED = [
  "message.created",
  "message.updated",
  "message.removed",
  "subsession.updated",
  "channel.updated",
  "channel.status",
  "channel.offline",
] as const;
const AUTOMATION_CLOSED_STANDARD_ALLOWED = ["subsession.updated", "channel.updated", "channel.offline"] as const;

function lookupPrefixRule(name: string): PrefixRule | undefined {
  return PREFIX_RULES.find((r) => name.startsWith(r.prefix));
}

function validSegment(seg: string): boolean {
  return /^[a-z][a-z0-9_]*$/.test(seg);
}

/** domainOf classifies an event's source domain strictly from its name prefix (mirrors Go event.DomainOf). */
export function domainOf(name: string): EventDomain {
  return lookupPrefixRule(name)?.domain ?? "channel";
}

/** hasGlobMeta reports whether pattern contains any Go path.Match wildcard metacharacters. */
export function hasGlobMeta(pattern: string): boolean {
  return /[*?[\\]/.test(pattern);
}

/** webhookExcludedName reports whether an event name is unconditionally excluded from webhooks. */
export function webhookExcludedName(name: string): boolean {
  if (WEBHOOK_EXCLUDED_EXACT.has(name)) return true;
  return Boolean(lookupPrefixRule(name)?.webhookExcluded);
}

/** isPluginEmittedEvent mirrors Go event.IsPluginEmittedEvent for plugin.<pkg>.<name> custom events. */
export function isPluginEmittedEvent(name: string): boolean {
  if (!name || utf8Encoder.encode(name).length > MAX_PLUGIN_EVENT_NAME_BYTES) return false;
  if (name === "plugin.changed" || name === "plugin.config_changed" || name === "plugin.view_event") return false;
  if (!name.startsWith("plugin.")) return false;
  const rest = name.slice("plugin.".length);
  const dot = rest.indexOf(".");
  if (dot <= 0 || dot === rest.length - 1) return false;
  const pkg = rest.slice(0, dot);
  const evName = rest.slice(dot + 1);
  return /^[a-z][a-z0-9_-]{0,63}$/.test(pkg) && /^[a-z0-9][a-z0-9._-]{0,63}$/.test(evName);
}

/** automationExcluded reports whether an event name can never trigger an event-type automation. */
export function automationExcluded(name: string): boolean {
  if (isPluginEmittedEvent(name)) return false;
  if (name === "channel.status" || webhookExcludedName(name)) return true;
  return Boolean(lookupPrefixRule(name)?.automationExcluded);
}

/** isReservedPrefix mirrors Go event.IsReservedPrefix. */
export function isReservedPrefix(name: string): boolean {
  if (
    name === "channel.status" ||
    name === "channel.offline" ||
    name === "channel.directory.updated" ||
    name === "channel.removed"
  ) {
    return true;
  }
  return Boolean(lookupPrefixRule(name)?.reserved);
}

const utf8Encoder = new TextEncoder();

function maxPatternBytes(value: string): number {
  if (value.startsWith("plugin.") && value.indexOf(".", "plugin.".length) > 0) {
    return MAX_PLUGIN_EVENT_NAME_BYTES;
  }
  return MAX_EVENT_NAME_BYTES;
}

function validPatternLength(value: string): boolean {
  if (!value || value.trim() === "" || value.includes("\0")) return false;
  return utf8Encoder.encode(value).length <= maxPatternBytes(value);
}

/** validEventName mirrors Go event.ValidEventName: 2–4 dot-separated [a-z][a-z0-9_]* segments, <= 128 bytes. */
export function validEventName(name: string): boolean {
  if (!name || utf8Encoder.encode(name).length > MAX_EVENT_NAME_BYTES) return false;
  const segments = name.split(".");
  if (segments.length < 2 || segments.length > 4) return false;
  return segments.every(validSegment);
}

/** isAllowedChannelEvent mirrors Go event.IsAllowedChannelEvent. */
export function isAllowedChannelEvent(name: string): boolean {
  if (!validEventName(name) || isReservedPrefix(name)) return false;
  const rule = lookupPrefixRule(name);
  if (rule?.closedStandard && !CHANNEL_STANDARD_EVENTS.has(name)) return false;
  return true;
}

function isReachableExactName(name: string): boolean {
  if (isPluginEmittedEvent(name)) return true;
  if (!validEventName(name)) return false;
  const rule = lookupPrefixRule(name);
  if (rule?.closedStandard) return KNOWN_STANDARD_EVENTS.has(name);
  return true;
}

/** durableEventType mirrors Go event.DurableEventType (exact types committed to event_log). */
export function durableEventType(name: string): boolean {
  if (name === "message.created" || name === "channel.offline" || isPluginEmittedEvent(name)) return true;
  return isAllowedChannelEvent(name) && !automationExcluded(name);
}

function literalPrefix(pattern: string): string {
  const idx = pattern.search(/[*?[\\]/);
  return idx < 0 ? pattern : pattern.slice(0, idx);
}

function readCodePoint(str: string, index: number): { ch: string; cp: number; next: number } {
  const cp = str.codePointAt(index)!;
  const step = cp > 0xffff ? 2 : 1;
  return { ch: str.slice(index, index + step), cp, next: index + step };
}

/**
 * compilePathMatch translates a Go path.Match pattern to a Unicode-aware JS RegExp
 * (case-sensitive, `*` and `?` do not cross `/`, `?` matches a single Unicode code point,
 * and ONLY `^` negates a `[...]` class while `!` is a literal character).
 * Returns null if the pattern has invalid path.Match syntax (e.g. unclosed `[` or trailing `\`).
 */
export function compilePathMatch(pattern: string): RegExp | null {
  let out = "^";
  for (let i = 0; i < pattern.length; ) {
    const ch = pattern[i];
    if (ch === "*") {
      out += "[^/]*";
      i += 1;
    } else if (ch === "?") {
      out += "[^/]";
      i += 1;
    } else if (ch === "\\") {
      if (i + 1 >= pattern.length) return null;
      const esc = readCodePoint(pattern, i + 1);
      out += escapeRegexChar(esc.ch);
      i = esc.next;
    } else if (ch === "[") {
      let end = i + 1;
      let negated = false;
      if (end < pattern.length && pattern[end] === "^") {
        negated = true;
        end += 1;
      }
      let cls = "";
      let count = 0;
      while (end < pattern.length) {
        if (pattern[end] === "]" && count > 0) break;
        const c1 = readClassChar(pattern, end);
        if (!c1) return null;
        end = c1.next;
        if (end < pattern.length && pattern[end] === "-" && end + 1 < pattern.length && pattern[end + 1] !== "]") {
          const c2 = readClassChar(pattern, end + 1);
          if (!c2) return null;
          if (c1.cp > c2.cp) return null;
          cls += `${escapeClassChar(c1.ch)}-${escapeClassChar(c2.ch)}`;
          end = c2.next;
        } else {
          cls += escapeClassChar(c1.ch);
        }
        count += 1;
      }
      if (end >= pattern.length || pattern[end] !== "]" || count === 0) return null;
      out += negated ? `(?!/)[${"^" + cls}]` : `[${cls}]`;
      i = end + 1;
    } else {
      const lit = readCodePoint(pattern, i);
      out += escapeRegexChar(lit.ch);
      i = lit.next;
    }
  }
  out += "$";
  try {
    return new RegExp(out, "u");
  } catch {
    return null;
  }
}

function readClassChar(pattern: string, index: number): { ch: string; cp: number; next: number } | null {
  if (index >= pattern.length) return null;
  if (pattern[index] === "\\") {
    if (index + 1 >= pattern.length) return null;
    return readCodePoint(pattern, index + 1);
  }
  return readCodePoint(pattern, index);
}

function escapeRegexChar(ch: string): string {
  return /[.*+?^${}()|[\]\\]/.test(ch) ? `\\${ch}` : ch;
}

function escapeClassChar(ch: string): string {
  return /[\\\]^-]/.test(ch) ? `\\${ch}` : ch;
}

const compiledCache = new Map<string, RegExp | null>();

/** matchPattern matches an event name against a Go path.Match pattern (case-sensitive). */
export function matchPattern(pattern: string, name: string): boolean {
  if (!hasGlobMeta(pattern)) return pattern === name;
  let re = compiledCache.get(pattern);
  if (re === undefined) {
    re = compilePathMatch(pattern);
    if (compiledCache.size > 512) compiledCache.clear();
    compiledCache.set(pattern, re);
  }
  return Boolean(re && re.test(name));
}

function expandFinitePattern(pattern: string, maxResults: number): string[] | null {
  let results = [""];
  for (let i = 0; i < pattern.length; ) {
    const ch = pattern[i];
    if (ch === "*" || ch === "?") return null;
    if (ch === "\\") {
      if (i + 1 >= pattern.length) return null;
      const esc = readCodePoint(pattern, i + 1);
      results = results.map((r) => r + esc.ch);
      i = esc.next;
      continue;
    }
    if (ch === "[") {
      let end = i + 1;
      if (end < pattern.length && (pattern[end] === "^" || pattern[end] === "!")) return null;
      if (end < pattern.length && pattern[end] === "]") end += 1;
      while (end < pattern.length && pattern[end] !== "]") {
        if (pattern[end] === "\\" && end + 1 < pattern.length) {
          end = readCodePoint(pattern, end + 1).next;
          continue;
        }
        end = readCodePoint(pattern, end).next;
      }
      if (end >= pattern.length) return null;
      const chars: string[] = [];
      for (let k = i + 1; k < end; ) {
        let c1: { ch: string; cp: number; next: number };
        if (pattern[k] === "\\" && k + 1 < end) {
          c1 = readCodePoint(pattern, k + 1);
          k = c1.next;
        } else {
          c1 = readCodePoint(pattern, k);
          k = c1.next;
        }
        if (k + 1 < end && pattern[k] === "-") {
          k += 1;
          let c2: { ch: string; cp: number; next: number };
          if (pattern[k] === "\\" && k + 1 < end) {
            c2 = readCodePoint(pattern, k + 1);
            k = c2.next;
          } else {
            c2 = readCodePoint(pattern, k);
            k = c2.next;
          }
          if (c1.cp > c2.cp || c2.cp - c1.cp + 1 > maxResults) return null;
          for (let cp = c1.cp; cp <= c2.cp; cp++) {
            chars.push(String.fromCodePoint(cp));
            if (chars.length > maxResults) return null;
          }
        } else {
          chars.push(c1.ch);
          if (chars.length > maxResults) return null;
        }
      }
      if (chars.length === 0 || results.length * chars.length > maxResults) return null;
      const next: string[] = [];
      for (const prefix of results) {
        for (const c of chars) next.push(prefix + c);
      }
      results = next;
      i = end + 1;
      continue;
    }
    const lit = readCodePoint(pattern, i);
    results = results.map((r) => r + lit.ch);
    i = lit.next;
  }
  return results;
}

function allStringsMatchPrefix(items: readonly string[], prefixes: readonly string[]): boolean {
  return items.length > 0 && items.every((s) => prefixes.some((p) => s.startsWith(p)));
}

function patternOnlyMatchesPrefix(pattern: string, prefixes: readonly string[]): boolean {
  const lit = literalPrefix(pattern);
  if (prefixes.some((p) => lit.startsWith(p))) return true;
  const atoms = parseGlobAtoms(pattern);
  if (!atoms) return false;
  const maxExpanded = 64;
  let expanded: string[] = [""];
  for (const atom of atoms) {
    if (allStringsMatchPrefix(expanded, prefixes)) return true;
    if (atom.kind === "star" || atom.kind === "any") return false;
    if (atom.kind === "literal") {
      const ch = String.fromCodePoint(atom.cp);
      expanded = expanded.map((s) => s + ch);
      continue;
    }
    if (atom.negated) return false;
    const chars: string[] = [];
    for (const [lo, hi] of atom.ranges) {
      if (lo > hi || hi - lo + 1 > maxExpanded) return false;
      for (let cp = lo; cp <= hi; cp++) {
        chars.push(String.fromCodePoint(cp));
        if (chars.length > maxExpanded) return false;
      }
    }
    if (chars.length === 0 || expanded.length * chars.length > maxExpanded) return false;
    const next: string[] = [];
    for (const prefix of expanded) {
      for (const ch of chars) next.push(prefix + ch);
    }
    expanded = next;
  }
  return allStringsMatchPrefix(expanded, prefixes);
}

export type PatternValidationError = "invalid" | "excluded" | "prefix_required" | null;

/**
 * validateEventPattern mirrors Go event.ValidatePattern exactly.
 * Returns null when valid, or an error kind ("invalid" | "excluded" | "prefix_required").
 */
export function validateEventPattern(pattern: string, target: PatternTarget): PatternValidationError {
  if (!validPatternLength(pattern) || /\s/.test(pattern) || pattern.includes("/")) return "invalid";
  if (compilePathMatch(pattern) === null) return "invalid";
  const hasMeta = hasGlobMeta(pattern);

  if (target === "webhook") {
    if (!hasMeta) {
      if (webhookExcludedName(pattern)) return "excluded";
      return isReachableExactName(pattern) ? null : "invalid";
    }
    if (patternOnlyMatchesPrefix(pattern, WEBHOOK_EXCLUDED_PREFIXES)) return "excluded";
    if (
      patternOnlyMatchesPrefix(pattern, CLOSED_STANDARD_PREFIXES) &&
      !WEBHOOK_CLOSED_STANDARD_ALLOWED.some((name) => matchPattern(pattern, name))
    ) {
      return "excluded";
    }
    const expanded = expandFinitePattern(pattern, 64);
    if (expanded && expanded.length > 0 && expanded.every((s) => !isReachableExactName(s) || webhookExcludedName(s))) {
      return "excluded";
    }
    return null;
  }

  const dotIdx = pattern.indexOf(".");
  if (dotIdx < 0) {
    return hasMeta ? "prefix_required" : "invalid";
  }
  const beforeDot = pattern.slice(0, dotIdx);
  if (!beforeDot || !validSegment(beforeDot)) {
    return hasMeta ? "prefix_required" : "invalid";
  }
  if (!hasMeta) {
    if (automationExcluded(pattern)) return "excluded";
    return isReachableExactName(pattern) ? null : "excluded";
  }
  if (patternOnlyMatchesPrefix(pattern, AUTOMATION_EXCLUDED_PREFIXES)) return "excluded";
  if (
    patternOnlyMatchesPrefix(pattern, CLOSED_STANDARD_PREFIXES) &&
    !AUTOMATION_CLOSED_STANDARD_ALLOWED.some((name) => matchPattern(pattern, name))
  ) {
    return "excluded";
  }
  const expanded = expandFinitePattern(pattern, 64);
  if (expanded && expanded.length > 0 && expanded.every((s) => !isReachableExactName(s) || automationExcluded(s))) {
    return "excluded";
  }
  return null;
}

type GlobAtom =
  | { kind: "star" }
  | { kind: "any" }
  | { kind: "literal"; cp: number }
  | { kind: "class"; negated: boolean; ranges: Array<[number, number]> };

function atomMatchesCodePoint(atom: GlobAtom, cp: number): boolean {
  if (atom.kind === "star" || atom.kind === "any") return cp !== 47;
  if (atom.kind === "literal") return atom.cp === cp;
  const hit = atom.ranges.some(([lo, hi]) => cp >= lo && cp <= hi);
  return atom.negated ? cp !== 47 && !hit : hit;
}

function parseGlobAtoms(pattern: string): GlobAtom[] | null {
  const atoms: GlobAtom[] = [];
  for (let i = 0; i < pattern.length; ) {
    const ch = pattern[i];
    if (ch === "*") {
      atoms.push({ kind: "star" });
      i += 1;
    } else if (ch === "?") {
      atoms.push({ kind: "any" });
      i += 1;
    } else if (ch === "\\") {
      if (i + 1 >= pattern.length) return null;
      const esc = readCodePoint(pattern, i + 1);
      atoms.push({ kind: "literal", cp: esc.cp });
      i = esc.next;
    } else if (ch === "[") {
      let end = i + 1;
      let negated = false;
      if (end < pattern.length && pattern[end] === "^") {
        negated = true;
        end += 1;
      }
      const ranges: Array<[number, number]> = [];
      let count = 0;
      while (end < pattern.length) {
        if (pattern[end] === "]" && count > 0) break;
        const c1 = readClassChar(pattern, end);
        if (!c1) return null;
        end = c1.next;
        if (end < pattern.length && pattern[end] === "-" && end + 1 < pattern.length && pattern[end + 1] !== "]") {
          const c2 = readClassChar(pattern, end + 1);
          if (!c2 || c1.cp > c2.cp) return null;
          ranges.push([c1.cp, c2.cp]);
          end = c2.next;
        } else {
          ranges.push([c1.cp, c1.cp]);
        }
        count += 1;
      }
      if (end >= pattern.length || pattern[end] !== "]" || count === 0) return null;
      atoms.push({ kind: "class", negated, ranges });
      i = end + 1;
    } else {
      const lit = readCodePoint(pattern, i);
      atoms.push({ kind: "literal", cp: lit.cp });
      i = lit.next;
    }
  }
  return atoms;
}

function atomMatchesAnySegStart(atom: GlobAtom): boolean {
  for (let cp = 97; cp <= 122; cp++) {
    if (atomMatchesCodePoint(atom, cp)) return true;
  }
  return false;
}

function atomMatchesAnySegBody(atom: GlobAtom): boolean {
  if (atomMatchesAnySegStart(atom) || atomMatchesCodePoint(atom, 95)) return true;
  for (let cp = 48; cp <= 57; cp++) {
    if (atomMatchesCodePoint(atom, cp)) return true;
  }
  return false;
}

function patternCanMatchPrefix(pattern: string, prefix: string): boolean {
  const atoms = parseGlobAtoms(pattern);
  if (!atoms) return false;
  const n = atoms.length;
  let dp = new Array<boolean>(n + 1).fill(false);
  dp[0] = true;
  for (let j = 0; j < n; j++) {
    if (dp[j] && atoms[j].kind === "star") dp[j + 1] = true;
  }
  for (let i = 0; i < prefix.length; i++) {
    const cp = prefix.charCodeAt(i);
    const next = new Array<boolean>(n + 1).fill(false);
    for (let j = 0; j < n; j++) {
      if (!dp[j]) continue;
      if (atomMatchesCodePoint(atoms[j], cp)) {
        if (atoms[j].kind === "star") {
          next[j] = true;
          next[j + 1] = true;
        } else {
          next[j + 1] = true;
        }
      }
    }
    for (let j = 0; j < n; j++) {
      if (next[j] && atoms[j].kind === "star") next[j + 1] = true;
    }
    dp = next;
  }
  const visited = new Array<boolean>((n + 1) * 2).fill(false);
  const queue: Array<{ idx: number; inSeg: boolean }> = [];
  const enqueue = (idx: number, inSeg: boolean) => {
    const key = idx * 2 + (inSeg ? 1 : 0);
    if (!visited[key]) {
      visited[key] = true;
      queue.push({ idx, inSeg });
    }
  };
  for (let j = 0; j <= n; j++) {
    if (dp[j]) enqueue(j, false);
  }
  for (let head = 0; head < queue.length; head++) {
    const cur = queue[head];
    if (cur.idx === n) {
      if (cur.inSeg) return true;
      continue;
    }
    const atom = atoms[cur.idx];
    if (atom.kind === "star") {
      enqueue(cur.idx + 1, cur.inSeg);
      if (!cur.inSeg) enqueue(cur.idx, true);
      else enqueue(cur.idx, false);
      continue;
    }
    if (!cur.inSeg) {
      if (atomMatchesAnySegStart(atom)) enqueue(cur.idx + 1, true);
      continue;
    }
    if (atomMatchesAnySegBody(atom)) enqueue(cur.idx + 1, true);
    if (atomMatchesCodePoint(atom, 46)) enqueue(cur.idx + 1, false);
  }
  return false;
}

/**
 * patternDomains returns the canonical list of deliverable event domains reachable by pattern
 * (exact parity with PatternDomains in internal/base/event/policy.go).
 */
export function patternDomains(pattern: string): EventDomain[] {
  if (!hasGlobMeta(pattern)) {
    return [domainOf(pattern)];
  }
  const lit = literalPrefix(pattern);
  if (lit.includes(".")) {
    return [domainOf(lit)];
  }
  if (patternOnlyMatchesPrefix(pattern, DELIVERABLE_AUTOMATION_PREFIXES)) {
    return ["automation"];
  }
  if (patternOnlyMatchesPrefix(pattern, DELIVERABLE_SYSTEM_PREFIXES)) {
    return ["system"];
  }
  const out: EventDomain[] = ["channel"];
  if (DELIVERABLE_AUTOMATION_PREFIXES.some((p) => patternCanMatchPrefix(pattern, p))) {
    out.push("automation");
  }
  if (DELIVERABLE_SYSTEM_PREFIXES.some((p) => patternCanMatchPrefix(pattern, p))) {
    out.push("system");
  }
  return out;
}

/** eventVisualKind maps any event type to its semantic color/icon category (SPEC §6.2). */
export function eventVisualKind(type: string): EventVisualKind {
  if (type.startsWith("message.") || type.startsWith("subsession.")) return "message";
  if (type.startsWith("contact.") || type.startsWith("group.") || type.startsWith("directory.")) return "people";
  if (type.startsWith("channel.")) return "channel";
  if (type.startsWith("run.") || type.startsWith("pending_action.")) return "run";
  if (type.startsWith("outbox.")) return "outbox";
  if (type.startsWith("bot.")) return "bot";
  return "custom";
}

export interface OutcomeDotItem {
  id: string;
  name: string;
  state: DotState;
  detail: string;
}

export interface PackedDotMatrix {
  cols: 1 | 2 | 3;
  visible: OutcomeDotItem[];
  overflow: number;
  all: OutcomeDotItem[];
}

const DOT_PRIORITY: Readonly<Record<DotState, number>> = {
  bad: 0,
  run: 1,
  warn: 2,
  ok: 3,
  merged: 4,
};

/**
 * packDotMatrix packs outcome dots into a compact near-square matrix (SPEC §6.2):
 * - 1–3: single row
 * - 4: 2×2
 * - 5–9: 3×3 preserving original order
 * - >= 10: sorted by priority (red -> blue -> amber -> green -> gray), first 8 + "+N"
 */
export function packDotMatrix(dots: readonly OutcomeDotItem[]): PackedDotMatrix {
  const cols: 1 | 2 | 3 = dots.length === 4 ? 2 : (Math.min(Math.max(dots.length, 1), 3) as 1 | 2 | 3);
  if (dots.length <= 9) {
    return { cols, visible: [...dots], overflow: 0, all: [...dots] };
  }
  const sorted = [...dots].sort((a, b) => DOT_PRIORITY[a.state] - DOT_PRIORITY[b.state]);
  return {
    cols: 3,
    visible: sorted.slice(0, 8),
    overflow: dots.length - 8,
    all: sorted,
  };
}
