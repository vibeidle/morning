import { useQueryClient } from "@tanstack/react-query";
import {
  forwardRef,
  lazy,
  Suspense,
  useCallback,
  useEffect,
  useId,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type RefObject,
} from "react";
import type {
  AssistantPromptEditorHandle,
  PromptMentionMetadata,
  ProseAutocompleteTrigger,
} from "@/components/assistant-prompt-editor";
import {
  autocompleteMentionAttrs,
  ComposerAutocompleteMenu,
  useComposerAutocomplete,
  type AutocompleteDismissedSite,
  type AutocompleteItem,
} from "@/components/composer-autocomplete";
import { botKeys, type Bot } from "@/lib/bots";
import { formatPromptPlainText, parseBotMentionURI } from "@/lib/prompt-mentions";
import { cn } from "@/lib/utils";

export const LazyAssistantPromptEditor = lazy(() =>
  import("./assistant-prompt-editor").then((mod) => ({ default: mod.AssistantPromptEditor })),
);

export type AutocompleteKeyEvent = {
  key: string;
  shiftKey: boolean;
  preventDefault: () => void;
  stopPropagation: () => void;
};

/**
 * usePromptAutocomplete owns trigger state, site dismissal, mention metadata cache,
 * autocomplete selection, and menu-only keyboard navigation for ProseMirror prompt inputs.
 * Shared by ComposerBox and PromptInput without duplicating logic.
 */
export function usePromptAutocomplete({
  enabled,
  editorRef,
}: {
  enabled: boolean;
  editorRef: RefObject<AssistantPromptEditorHandle | null>;
}) {
  const queryClient = useQueryClient();
  const autocompleteListID = useId();
  const mentionMetaRef = useRef<Map<string, PromptMentionMetadata>>(new Map());
  const [proseTrigger, setProseTrigger] = useState<ProseAutocompleteTrigger | null>(null);
  const [dismissedSite, setDismissedSite] = useState<AutocompleteDismissedSite | null>(null);
  const [blurHidden, setBlurHidden] = useState(false);

  const rawTrigger = useMemo(() => (enabled ? proseTrigger : null), [enabled, proseTrigger]);
  const detectedTrigger = blurHidden ? null : rawTrigger;
  const isDismissed = Boolean(
    detectedTrigger &&
      dismissedSite &&
      dismissedSite.trigger === detectedTrigger.trigger &&
      dismissedSite.start === detectedTrigger.start,
  );
  const activeTrigger = isDismissed ? null : detectedTrigger;

  useEffect(() => {
    if (!dismissedSite) return;
    if (!rawTrigger || rawTrigger.trigger !== dismissedSite.trigger || rawTrigger.start !== dismissedSite.start) {
      setDismissedSite(null);
    }
  }, [dismissedSite, rawTrigger]);

  const autocomplete = useComposerAutocomplete({
    enabled,
    trigger: activeTrigger,
  });

  useEffect(() => {
    if (!enabled) return;
    for (const item of autocomplete.botItems) {
      if (item.kind !== "bot") continue;
      const attrs = autocompleteMentionAttrs(item);
      if (attrs) {
        mentionMetaRef.current.set(attrs.uri, {
          label: attrs.label,
          kind: "bot",
          avatarURL: item.bot.avatar || undefined,
          sourceID: item.bot.id,
        });
      }
    }
    for (const item of autocomplete.pluginItems) {
      if (item.kind !== "plugin") continue;
      const attrs = autocompleteMentionAttrs(item);
      if (attrs) {
        mentionMetaRef.current.set(attrs.uri, {
          label: attrs.label,
          kind: "plugin",
          sourceID: item.plugin.name,
        });
      }
    }
    for (const item of autocomplete.directoryItems) {
      if (item.kind !== "directory") continue;
      mentionMetaRef.current.set(item.item.identityURI, {
        label: item.item.name,
        kind: item.mentionKind,
        avatarURL: item.avatarURL,
        channelID: item.channelID,
        sourceID: item.sourceID,
      });
    }
    for (const item of autocomplete.libraryItems) {
      if (item.kind !== "library") continue;
      const attrs = autocompleteMentionAttrs(item);
      if (attrs) {
        mentionMetaRef.current.set(attrs.uri, {
          label: attrs.label,
          kind: attrs.kind,
        });
      }
    }
  }, [enabled, autocomplete.botItems, autocomplete.pluginItems, autocomplete.directoryItems, autocomplete.libraryItems]);

  const metadataLookup = useCallback(
    (uri: string): PromptMentionMetadata | undefined => {
      const local = mentionMetaRef.current.get(uri);
      if (local) return local;
      const parsedBot = parseBotMentionURI(uri);
      if (parsedBot) {
        const cachedBots = queryClient.getQueryData<Bot[]>(botKeys.list());
        const matchedBot =
          cachedBots?.find((entry) => entry.id === parsedBot.botID) ??
          queryClient.getQueryData<Bot>(botKeys.detail(parsedBot.botID));
        if (matchedBot) {
          return {
            label: matchedBot.name,
            kind: "bot",
            avatarURL: matchedBot.avatar || undefined,
            sourceID: matchedBot.id,
          };
        }
        return undefined;
      }
      const cached = queryClient.getQueryData<{
        identities?: Record<
          string,
          { kind?: string; name?: string; channelID?: string; sourceID?: string; avatarURL?: string }
        >;
      }>(["library-ref-uri", uri]);
      const identity = cached?.identities?.[uri];
      if (!identity) return undefined;
      return {
        label: identity.name,
        kind: identity.kind === "group" ? "group" : "contact",
        avatarURL: identity.avatarURL,
        channelID: identity.channelID,
        sourceID: identity.sourceID,
      };
    },
    [queryClient],
  );

  const handleProseTriggerChange = useCallback(
    (nextTrigger: ProseAutocompleteTrigger | null, meta?: { fromPaste?: boolean }) => {
      setProseTrigger(nextTrigger);
      setBlurHidden(false);
      if (meta?.fromPaste) {
        if (nextTrigger) {
          setDismissedSite({ trigger: nextTrigger.trigger, start: nextTrigger.start });
        }
        return;
      }
      setDismissedSite((current) => {
        if (!current) return null;
        if (!nextTrigger || current.trigger !== nextTrigger.trigger || current.start !== nextTrigger.start) {
          return null;
        }
        return current;
      });
    },
    [],
  );

  const handleSelectAutocomplete = useCallback(
    (item: AutocompleteItem) => {
      if (!activeTrigger || !enabled) return;
      setDismissedSite(null);
      const attrs = autocompleteMentionAttrs(item);
      if (attrs) {
        mentionMetaRef.current.set(attrs.uri, {
          label: attrs.label,
          kind: attrs.kind,
          avatarURL: attrs.avatarURL || undefined,
          channelID: attrs.channelID || undefined,
          sourceID: attrs.sourceID || undefined,
        });
        if (item.kind === "directory") {
          queryClient.setQueryData(["library-ref-uri", item.item.identityURI], {
            identities: {
              [item.item.identityURI]: {
                kind: item.mentionKind,
                name: item.item.name,
                channelID: item.channelID,
                sourceID: item.sourceID,
                avatarURL: item.avatarURL,
              },
            },
          });
        }
        editorRef.current?.replaceRangeWithMention(activeTrigger.pmFrom, activeTrigger.pmTo, attrs);
      } else if (item.kind === "skill") {
        editorRef.current?.replaceRangeWithText(activeTrigger.pmFrom, activeTrigger.pmTo, `/${item.skill.id}`);
      }
    },
    [activeTrigger, enabled, editorRef, queryClient],
  );

  const handleAutocompleteKeyDown = useCallback(
    (event: AutocompleteKeyEvent): boolean => {
      if (autocomplete.visible && autocomplete.flatItems.length > 0) {
        if (event.key === "ArrowDown") {
          event.preventDefault();
          autocomplete.setActiveIndex((prev) => (prev + 1) % autocomplete.flatItems.length);
          return true;
        }
        if (event.key === "ArrowUp") {
          event.preventDefault();
          autocomplete.setActiveIndex(
            (prev) => (prev - 1 + autocomplete.flatItems.length) % autocomplete.flatItems.length,
          );
          return true;
        }
        if (event.key === "Home") {
          event.preventDefault();
          autocomplete.setActiveIndex(0);
          return true;
        }
        if (event.key === "End") {
          event.preventDefault();
          autocomplete.setActiveIndex(autocomplete.flatItems.length - 1);
          return true;
        }
        if ((event.key === "Enter" && !event.shiftKey) || event.key === "Tab") {
          event.preventDefault();
          const chosen = autocomplete.flatItems[autocomplete.activeIndex];
          if (chosen) handleSelectAutocomplete(chosen);
          return true;
        }
        if (event.key === "Escape") {
          event.preventDefault();
          event.stopPropagation();
          if (activeTrigger) {
            setDismissedSite({ trigger: activeTrigger.trigger, start: activeTrigger.start });
          }
          return true;
        }
      }

      if (autocomplete.pending && activeTrigger) {
        if ((event.key === "Enter" && !event.shiftKey) || event.key === "Tab") {
          event.preventDefault();
          return true;
        }
        if (event.key === "Escape") {
          event.preventDefault();
          event.stopPropagation();
          setDismissedSite({ trigger: activeTrigger.trigger, start: activeTrigger.start });
          return true;
        }
      }

      if (
        (autocomplete.status === "empty" || autocomplete.status === "error") &&
        activeTrigger &&
        event.key === "Escape"
      ) {
        event.preventDefault();
        event.stopPropagation();
        setDismissedSite({ trigger: activeTrigger.trigger, start: activeTrigger.start });
        return true;
      }

      return false;
    },
    [activeTrigger, autocomplete, handleSelectAutocomplete],
  );

  const activeOptionID =
    autocomplete.visible && autocomplete.activeIndex >= 0
      ? `${autocompleteListID}-opt-${autocomplete.activeIndex}`
      : undefined;

  return {
    activeTrigger,
    autocompleteListID,
    activeOptionID,
    autocomplete,
    metadataLookup,
    handleProseTriggerChange,
    handleSelectAutocomplete,
    handleAutocompleteKeyDown,
    setBlurHidden,
  };
}

export type PromptInputProps = {
  id?: string;
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  ariaLabel: string;
  disabled?: boolean;
  autoFocus?: boolean;
  minRows?: number;
  placement?: "top" | "bottom";
  className?: string;
  editorClassName?: string;
  "aria-describedby"?: string;
  "aria-invalid"?: boolean;
};

const ROW_MIN_HEIGHT_CLASSES: Record<number, string> = {
  2: "min-h-[4.5rem]",
  3: "min-h-[5.5rem]",
  4: "min-h-[7rem]",
  5: "min-h-[8.5rem]",
  6: "min-h-[10rem]",
  8: "min-h-[13rem]",
};

type MenuAnchor = {
  placement: "top" | "bottom";
  style: CSSProperties;
};

export const PromptInput = forwardRef<AssistantPromptEditorHandle, PromptInputProps>(function PromptInput(
  {
    id,
    value,
    onChange,
    placeholder = "",
    ariaLabel,
    disabled = false,
    autoFocus = false,
    minRows = 3,
    placement = "bottom",
    className,
    editorClassName,
    "aria-describedby": ariaDescribedBy,
    "aria-invalid": ariaInvalid,
  },
  ref,
) {
  const wrapperRef = useRef<HTMLDivElement>(null);
  const editorRef = useRef<AssistantPromptEditorHandle>(null);
  useImperativeHandle(
    ref,
    () => ({
      focus: () => editorRef.current?.focus(),
      getTrigger: () => editorRef.current?.getTrigger() ?? null,
      getTriggerCoords: (pos: number) => editorRef.current?.getTriggerCoords(pos) ?? null,
      getSelection: () => editorRef.current?.getSelection() ?? { from: 0, to: 0 },
      setSelection: (from: number, to?: number) => editorRef.current?.setSelection(from, to),
      setText: (text: string) => editorRef.current?.setText(text),
      replaceRangeWithMention: (pmFrom, pmTo, attrs) =>
        editorRef.current?.replaceRangeWithMention(pmFrom, pmTo, attrs),
      replaceRangeWithText: (pmFrom, pmTo, text) =>
        editorRef.current?.replaceRangeWithText(pmFrom, pmTo, text),
      getClipboardText: () => editorRef.current?.getClipboardText() ?? "",
      getEditorDOM: () => editorRef.current?.getEditorDOM() ?? null,
    }),
    [],
  );

  const {
    activeTrigger,
    autocompleteListID,
    activeOptionID,
    autocomplete,
    metadataLookup,
    handleProseTriggerChange,
    handleSelectAutocomplete,
    handleAutocompleteKeyDown,
    setBlurHidden,
  } = usePromptAutocomplete({
    enabled: !disabled,
    editorRef,
  });

  const [menuAnchor, setMenuAnchor] = useState<MenuAnchor | null>(null);
  const triggerPos = activeTrigger?.pmFrom ?? null;
  const triggerEnd = activeTrigger?.pmTo ?? null;
  const triggerQuery = activeTrigger?.query ?? null;

  useLayoutEffect(() => {
    if (triggerPos === null) {
      setMenuAnchor(null);
      return;
    }
    const updateAnchor = () => {
      const coords = editorRef.current?.getTriggerCoords(triggerPos);
      const wrapperRect = wrapperRef.current?.getBoundingClientRect();
      if (!coords || !wrapperRect || (wrapperRect.height <= 0 && wrapperRect.width <= 0)) {
        setMenuAnchor((prev) => (prev === null ? prev : null));
        return;
      }
      const spaceBelow = window.innerHeight - coords.bottom;
      const spaceAbove = coords.top;
      const placeBelow = spaceBelow >= 240 || spaceBelow >= spaceAbove;
      const next: MenuAnchor = placeBelow
        ? {
            placement: "bottom",
            style: { top: Math.max(0, Math.round(coords.bottom - wrapperRect.top + 6)), bottom: "auto" },
          }
        : {
            placement: "top",
            style: { bottom: Math.max(0, Math.round(wrapperRect.bottom - coords.top + 6)), top: "auto" },
          };
      setMenuAnchor((prev) =>
        prev &&
        prev.placement === next.placement &&
        prev.style.top === next.style.top &&
        prev.style.bottom === next.style.bottom
          ? prev
          : next,
      );
    };
    updateAnchor();
    const handleScroll = (event: Event) => {
      const target = event.target;
      if (target instanceof HTMLElement && target.getAttribute("role") === "listbox") return;
      updateAnchor();
    };
    window.addEventListener("scroll", handleScroll, { capture: true, passive: true });
    window.addEventListener("resize", updateAnchor);
    return () => {
      window.removeEventListener("scroll", handleScroll, true);
      window.removeEventListener("resize", updateAnchor);
    };
  }, [triggerPos, triggerEnd, triggerQuery]);

  const resolvedPlacement = activeTrigger && menuAnchor ? menuAnchor.placement : placement;
  const anchorStyle = activeTrigger && menuAnchor ? menuAnchor.style : undefined;
  const minHeightClass = ROW_MIN_HEIGHT_CLASSES[minRows] ?? "min-h-[5.5rem]";

  return (
    <div
      ref={wrapperRef}
      data-prompt-input=""
      className={cn(
        "relative min-w-0 rounded-md border border-input bg-background transition-colors focus-within:border-ring",
        ariaInvalid && "border-destructive focus-within:border-destructive",
        disabled && "opacity-70",
        className,
      )}
    >
      {autocomplete.status !== "hidden" && autocomplete.mode && (
        <ComposerAutocompleteMenu
          listboxID={autocompleteListID}
          mode={autocomplete.mode}
          status={autocomplete.status}
          placement={resolvedPlacement}
          anchorStyle={anchorStyle}
          botItems={autocomplete.botItems}
          pluginItems={autocomplete.pluginItems}
          directoryItems={autocomplete.directoryItems}
          excludedChannels={autocomplete.excludedChannels}
          libraryItems={autocomplete.libraryItems}
          skillItems={autocomplete.skillItems}
          flatItems={autocomplete.flatItems}
          activeIndex={autocomplete.activeIndex}
          onHoverIndex={autocomplete.setActiveIndex}
          onSelect={handleSelectAutocomplete}
        />
      )}
      <Suspense
        fallback={
          <div
            data-prompt-input-fallback=""
            className={cn(
              "block w-full px-3 py-2.5 text-sm leading-6 whitespace-pre-wrap break-words",
              value ? "text-foreground" : "text-muted-foreground",
              minHeightClass,
              editorClassName,
            )}
          >
            {value ? formatPromptPlainText(value) : placeholder}
          </div>
        }
      >
        <LazyAssistantPromptEditor
          ref={editorRef}
          id={id}
          value={value}
          onChange={onChange}
          onTriggerChange={handleProseTriggerChange}
          onKeyDown={(event) => {
            if (event.isComposing || event.keyCode === 229) return false;
            return handleAutocompleteKeyDown({
              key: event.key,
              shiftKey: event.shiftKey,
              preventDefault: () => event.preventDefault(),
              stopPropagation: () => event.stopPropagation(),
            });
          }}
          onFocus={() => setBlurHidden(false)}
          onBlur={() => setBlurHidden(true)}
          disabled={disabled}
          autoFocus={autoFocus}
          allowEnterNewline
          placeholder={placeholder}
          ariaLabel={ariaLabel}
          ariaControls={autocomplete.visible ? autocompleteListID : undefined}
          ariaActiveDescendant={activeOptionID}
          ariaDescribedBy={ariaDescribedBy}
          ariaInvalid={ariaInvalid}
          metadataLookup={metadataLookup}
          className={cn("max-h-none py-2.5", minHeightClass, editorClassName)}
        />
      </Suspense>
    </div>
  );
});
