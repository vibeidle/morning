import { Search, TextSearch, X } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/display";
import { client, errorMessage, unwrap, type Message, type Page } from "@/lib/api";
import { modShortcut } from "@/lib/platform";
import { formatRelative } from "@/lib/utils";
import { assistantText } from "@/locales/assistant";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

export function AssistantFindButton({
  open,
  onToggle,
}: {
  open: boolean;
  onToggle: () => void;
}) {
  useLocale();

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && event.key.toLowerCase() === "f") {
        event.preventDefault();
        if (!open) onToggle();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, onToggle]);

  return (
    <Button
      type="button"
      variant={open ? "secondary" : "ghost"}
      size="icon-sm"
      aria-label={assistantText.searchInConversation}
      title={`${assistantText.searchInConversation} (${modShortcut("F")})`}
      aria-pressed={open}
      onClick={onToggle}
      className="app-no-drag"
    >
      <TextSearch className="size-4" aria-hidden />
    </Button>
  );
}

/**
 * AssistantFindBar searches within a management chat session via
 * GET /api/v1/chat/sessions/{sessionID}/messages?keyword=... with backward cursor pagination
 * (zero Channel API calls). Keyed by sessionID so search state never leaks across sessions.
 */
export function AssistantFindBar({
  sessionID,
  open,
  locating,
  locateError,
  onSelectHit,
  onClose,
}: {
  sessionID: string;
  open: boolean;
  locating?: boolean;
  locateError?: string;
  onSelectHit: (hit: Message) => void;
  onClose: () => void;
}) {
  useLocale();
  const inputRef = useRef<HTMLInputElement>(null);
  const requestSeq = useRef(0);
  const [keyword, setKeyword] = useState("");
  const [submittedTerm, setSubmittedTerm] = useState("");
  const [resultsOpen, setResultsOpen] = useState(false);
  const [hits, setHits] = useState<Message[]>([]);
  const [beforeCursor, setBeforeCursor] = useState<string | undefined>();
  const [hasMore, setHasMore] = useState(false);
  const [searching, setSearching] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [searchError, setSearchError] = useState<unknown>();

  useEffect(() => {
    if (open) inputRef.current?.focus();
  }, [open]);

  async function runSearch(term: string, before?: string) {
    const seq = ++requestSeq.current;
    setSearchError(undefined);
    if (before) setLoadingMore(true);
    else setSearching(true);
    try {
      const page = await unwrap<Page<Message>>(
        client.GET("/api/v1/chat/sessions/{sessionID}/messages", {
          params: {
            path: { sessionID },
            query: { keyword: term, before, limit: 50 },
          },
        }),
      );
      if (seq !== requestSeq.current) return;
      const incoming = page.items ?? [];
      setHits((prev) => {
        if (!before) return incoming;
        const seen = new Set(prev.map((m) => m.id));
        return [...prev, ...incoming.filter((m) => !seen.has(m.id))];
      });
      const nextCursor = page.pagination.has_more_before ? page.pagination.before_cursor : undefined;
      setBeforeCursor(nextCursor && nextCursor !== before ? nextCursor : undefined);
      setHasMore(Boolean(nextCursor && nextCursor !== before));
      setSubmittedTerm(term);
      setResultsOpen(true);
    } catch (err) {
      if (seq !== requestSeq.current) return;
      setSearchError(err);
    } finally {
      if (seq === requestSeq.current) {
        setSearching(false);
        setLoadingMore(false);
      }
    }
  }

  if (!open) return null;

  const trimmed = keyword.trim();
  const showResults = resultsOpen && Boolean(submittedTerm) && trimmed === submittedTerm && !searching && !searchError;

  return (
    <div data-assistant-find-bar="" className="relative shrink-0 border-b border-border-subtle bg-background">
      <div className="flex items-center gap-1.5 px-3 py-1.5">
        <form
          className="flex min-w-36 flex-1 items-center gap-1.5"
          onSubmit={(event) => {
            event.preventDefault();
            if (!trimmed) return;
            void runSearch(trimmed);
          }}
        >
          <div className="relative flex min-w-28 flex-1 items-center">
            <Search className="pointer-events-none absolute left-2.5 size-3.5 text-faint" aria-hidden />
            <input
              ref={inputRef}
              type="search"
              aria-label={assistantText.searchInConversation}
              placeholder={assistantText.searchPlaceholder}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              autoComplete="off"
              value={keyword}
              onChange={(e) => {
                const next = e.target.value;
                setKeyword(next);
                if (next.trim() !== submittedTerm) {
                  setResultsOpen(false);
                  setSearchError(undefined);
                }
              }}
              onKeyDown={(e) => {
                if (e.key === "Escape" && !e.nativeEvent.isComposing) {
                  e.preventDefault();
                  onClose();
                }
              }}
              className="h-7 w-full rounded-control border border-input bg-card pr-7 pl-8 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
            />
            {keyword && (
              <button
                type="button"
                aria-label={assistantText.clear}
                onClick={() => {
                  requestSeq.current++;
                  setKeyword("");
                  setSubmittedTerm("");
                  setResultsOpen(false);
                  setHits([]);
                  setBeforeCursor(undefined);
                  setHasMore(false);
                  setSearching(false);
                  setLoadingMore(false);
                  setSearchError(undefined);
                }}
                className="absolute right-2 rounded p-0.5 text-faint hover:text-foreground"
              >
                <X className="size-3" aria-hidden />
              </button>
            )}
          </div>
          <Button type="submit" size="sm" variant="outline" className="h-7 px-2 text-xs" disabled={!trimmed || searching}>
            {searching && <Spinner className="size-3.5" />}
            {assistantText.search}
          </Button>
        </form>
        {locating && <Spinner className="size-3.5 shrink-0 text-muted-foreground" />}
        <Button type="button" size="icon-sm" variant="ghost" aria-label={assistantText.closeDetails} onClick={onClose}>
          <X className="size-4" aria-hidden />
        </Button>
      </div>

      {locateError && (
        <div className="border-t border-border-subtle bg-muted/30 px-3 py-1.5">
          <p role="alert" className="text-xs text-destructive">
            {locateError}
          </p>
        </div>
      )}

      {Boolean(searchError) && (
        <div className="absolute right-0 left-0 top-full z-20 border-b bg-background px-3 py-2 shadow-popover">
          <p role="alert" className="text-xs text-destructive">
            {errorMessage(searchError)}
          </p>
        </div>
      )}

      {showResults && (
        <div data-find-results="" className="absolute right-0 left-0 top-full z-20 border-b bg-background shadow-popover">
          <div className="flex items-center justify-between border-b bg-muted/40 px-3 py-1 text-[11px] text-muted-foreground">
            <span>
              {formatMessage(hasMore ? assistantText.searchMatchesMore : assistantText.searchMatchesCount, {
                count: hits.length,
              })}
            </span>
            <button
              type="button"
              aria-label={assistantText.clear}
              onClick={() => setResultsOpen(false)}
              className="rounded p-0.5 text-faint hover:text-foreground"
            >
              <X className="size-3" aria-hidden />
            </button>
          </div>
          <div className="max-h-[min(15rem,40vh)] overflow-y-auto">
            {hits.length === 0 ? (
              <p className="px-3 py-3 text-xs text-muted-foreground">{assistantText.noSearchMatches}</p>
            ) : (
              <>
                <ul className="divide-y">
                  {hits.map((hit) => (
                    <li key={hit.id}>
                      <button
                        type="button"
                        onClick={() => {
                          requestSeq.current++;
                          setLoadingMore(false);
                          setResultsOpen(false);
                          onSelectHit(hit);
                        }}
                        className="flex w-full flex-col gap-0.5 px-3 py-2 text-left transition-colors hover:bg-hover"
                      >
                        <div className="flex items-baseline justify-between gap-2 text-xs">
                          <span className="truncate font-medium text-foreground">
                            {hit.isSelf ? assistantText.message : (hit.senderName || "morning")}
                          </span>
                          {hit.time && <span className="shrink-0 text-[11px] text-faint tabular">{formatRelative(hit.time)}</span>}
                        </div>
                        <p className="line-clamp-2 text-xs text-muted-foreground">{hit.content}</p>
                      </button>
                    </li>
                  ))}
                </ul>
                {hasMore && beforeCursor && (
                  <div className="border-t px-3 py-1.5">
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      disabled={loadingMore}
                      onClick={() => void runSearch(submittedTerm, beforeCursor)}
                      className="h-7 w-full text-xs text-muted-foreground"
                    >
                      {loadingMore ? assistantText.loading : assistantText.loadMore}
                    </Button>
                  </div>
                )}
              </>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
