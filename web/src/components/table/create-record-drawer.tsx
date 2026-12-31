import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type RefObject } from "react";
import { Calendar, Paperclip, Plus, Trash2, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Checkbox, Input } from "@/components/ui/form";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import { client, errorMessage } from "@/lib/api";
import { chooseFiles } from "@/lib/file-upload";
import { modKeyLabel } from "@/lib/platform";
import { requestID } from "@/lib/workspace";
import { captionToWorkspaceRefs, emptyWorkspaceRefs, mergeWorkspaceRefs, type WorkspaceRefs } from "@/lib/workspace-refs";
import { exactNumber, parseInput, referenceKind, type FieldInfo, type Row, type Table, type View } from "@/lib/workspace-rows";
import { rawResponse, unwrapWorkspace } from "@/lib/workspace-values";
import { translateWorkspaceError } from "@/locales/errors";
import { formatMessage } from "@/locales/format-message";
import { LocalizedError } from "@/locales/localized-error";
import { useLocale } from "@/locales/runtime";
import { tableText as wt } from "@/locales/workspace";
import {
  attachmentIDs,
  removeAttachmentID,
  resolveAttachmentItems,
  uploadAttachmentBatch,
} from "./attachment-cell";
import { auditKind, displayCellValue, optionKind, optionValue } from "./cell-surface";
import { dateDraft, DateEditor, dateValue } from "./date";
import { OptionChip } from "./editor-ui";
import { FieldIcon } from "./field-icon";
import type { ReferenceCaption } from "./machine";
import { OptionList } from "./option-list";
import { resolveRecordPageLayout } from "./record-page";
import { IdentityPicker, PageLinkPicker, referenceCaptions, ReferenceChips, referenceIDs, RelationPicker, URIRefPicker } from "./references";

export type CreateRecordDrawerProps = {
  open: boolean;
  table: Table;
  view: View;
  refs: WorkspaceRefs;
  locale: string;
  initialValues?: Record<string, unknown>;
  returnFocusRef?: RefObject<HTMLElement | null>;
  onCreateOption?: (field: FieldInfo, name: string) => Promise<string | undefined> | void;
  onClose: () => void;
  onCreated: (rowID: string, values: Row["values"], addedRefs: WorkspaceRefs) => void | Promise<void>;
};

const DRAWER_FOCUSABLE_SELECTOR =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

function getDrawerFocusables(container: HTMLElement): HTMLElement[] {
  return Array.from(container.querySelectorAll<HTMLElement>(DRAWER_FOCUSABLE_SELECTOR)).filter(
    el => !el.hasAttribute("disabled") && !el.closest('[aria-hidden="true"], [hidden], [inert]') && el.tabIndex >= 0,
  );
}

function isInsideNestedOverlay(node: EventTarget | null, drawerRoot: HTMLElement | null): boolean {
  if (!(node instanceof Element)) return false;
  if (drawerRoot?.contains(node)) return false;
  return !!node.closest(
    '[data-radix-popper-content-wrapper], [role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"]',
  );
}

function isEditableFormField(field: FieldInfo): boolean {
  return field.writable && !auditKind(field);
}

function autoSizeTextarea(el: HTMLTextAreaElement | null) {
  if (!el) return;
  el.style.height = "auto";
  el.style.height = `${Math.min(240, Math.max(el.scrollHeight, 34))}px`;
}

export function CreateRecordDrawer({
  open,
  table,
  view,
  refs,
  locale,
  initialValues,
  returnFocusRef,
  onCreateOption,
  onClose,
  onCreated,
}: CreateRecordDrawerProps) {
  useLocale();
  const formTitleID = useId();
  const fieldPrefix = useId();
  const drawerRef = useRef<HTMLDivElement | null>(null);
  const firstInputRef = useRef<HTMLTextAreaElement | HTMLInputElement | null>(null);
  const attachmentInputRef = useRef<HTMLInputElement | null>(null);
  const uploadAbortRef = useRef<AbortController | null>(null);
  const previousFocusRef = useRef<HTMLElement | null>(null);
  const wasOpenRef = useRef(false);

  const [textDrafts, setTextDrafts] = useState<Record<string, string>>({});
  const [values, setValues] = useState<Record<string, unknown>>({});
  const [draftRefs, setDraftRefs] = useState<WorkspaceRefs>(emptyWorkspaceRefs);
  const [fieldErrors, setFieldErrors] = useState<Record<string, string | { kind: "attachmentLimit" }>>({});
  const [submitError, setSubmitError] = useState<unknown>();
  const [submitting, setSubmitting] = useState(false);
  const [uploadingFieldID, setUploadingFieldID] = useState<string>();
  const [openPopoverFieldID, setOpenPopoverFieldID] = useState<string>();
  const [pickerQuery, setPickerQuery] = useState("");
  const [dateTimeDraft, setDateTimeDraft] = useState<{ day: string; time: string }>({ day: "", time: "" });
  const [dateInlineError, setDateInlineError] = useState("");
  const [confirmDiscard, setConfirmDiscard] = useState(false);
  const [resetTick, setResetTick] = useState(0);

  const orderedViewFields = useMemo(
    () =>
      view.view.fieldOrder
        .map(id => table.fields.find(field => field.id === id))
        .filter((field): field is FieldInfo => !!field),
    [table.fields, view.view.fieldOrder],
  );

  const layout = useMemo(
    () => resolveRecordPageLayout(table, orderedViewFields, undefined, view.view.hidden),
    [orderedViewFields, table, view.view.hidden],
  );

  const titleField = layout.titleField && isEditableFormField(layout.titleField) ? layout.titleField : undefined;

  const sections = useMemo(() => {
    const seen = new Set<string>();
    if (titleField) seen.add(titleField.id);
    const out: Array<{ id: string; title: string; showTitle: boolean; fields: FieldInfo[] }> = [];
    if (layout.hasCustomLayout) {
      for (const sec of layout.sections) {
        const editable = sec.fields.filter(field => {
          if (!isEditableFormField(field) || seen.has(field.id)) return false;
          seen.add(field.id);
          return true;
        });
        if (editable.length > 0) {
          out.push({ id: sec.id, title: sec.title, showTitle: sec.showTitle && sec.title.length > 0, fields: editable });
        }
      }
    }
    const rest = layout.otherFields.filter(field => {
      if (!isEditableFormField(field) || seen.has(field.id)) return false;
      seen.add(field.id);
      return true;
    });
    if (rest.length > 0) {
      out.push({ id: "__other__", title: "", showTitle: false, fields: rest });
    }
    return out;
  }, [layout, titleField]);

  const allEditableFields = useMemo(
    () => [...(titleField ? [titleField] : []), ...sections.flatMap(sec => sec.fields)],
    [sections, titleField],
  );

  const mergedRefs = useMemo(() => mergeWorkspaceRefs(refs, draftRefs), [draftRefs, refs]);

  const resetForm = useCallback((bumpFocus = false) => {
    uploadAbortRef.current?.abort();
    uploadAbortRef.current = null;
    setTextDrafts({});
    setValues(initialValues ? { ...initialValues } : {});
    setDraftRefs(emptyWorkspaceRefs);
    setFieldErrors({});
    setSubmitError(undefined);
    setUploadingFieldID(undefined);
    setOpenPopoverFieldID(undefined);
    setPickerQuery("");
    setDateTimeDraft({ day: "", time: "" });
    setDateInlineError("");
    setConfirmDiscard(false);
    if (bumpFocus) setResetTick(tick => tick + 1);
  }, [initialValues]);

  useEffect(() => {
    if (!open) {
      resetForm(false);
    } else if (initialValues && Object.keys(initialValues).length > 0) {
      setValues(prev => (Object.keys(prev).length === 0 ? { ...initialValues } : prev));
    }
  }, [open, initialValues, resetForm]);

  useEffect(() => {
    if (!open) return;
    const timer = window.setTimeout(() => {
      firstInputRef.current?.focus({ preventScroll: true });
    }, 0);
    return () => window.clearTimeout(timer);
  }, [open, resetTick]);

  useEffect(() => () => {
    uploadAbortRef.current?.abort();
  }, []);

  const isDirty = useMemo(() => {
    for (const raw of Object.values(textDrafts)) {
      if (raw.trim().length > 0) return true;
    }
    for (const value of Object.values(values)) {
      if (value === true) return true;
      if (typeof value === "string" && value.trim().length > 0) return true;
      if (Array.isArray(value) && value.length > 0) return true;
      if (typeof value === "number" && Number.isFinite(value)) return true;
    }
    return false;
  }, [textDrafts, values]);

  const requestClose = useCallback(() => {
    if (submitting) return;
    if (isDirty) {
      setConfirmDiscard(true);
      return;
    }
    onClose();
  }, [isDirty, onClose, submitting]);

  const submitRef = useRef<(mode: "close" | "continue") => Promise<void>>(async () => {});
  const requestCloseRef = useRef<() => void>(() => {});
  requestCloseRef.current = requestClose;

  useLayoutEffect(() => {
    if (!open) {
      if (wasOpenRef.current) {
        wasOpenRef.current = false;
        const restoreTarget = returnFocusRef?.current ?? previousFocusRef.current;
        previousFocusRef.current = null;
        if (restoreTarget && restoreTarget.isConnected) {
          restoreTarget.focus({ preventScroll: true });
        }
      }
      return;
    }
    const container = drawerRef.current;
    if (!wasOpenRef.current) {
      const currentActive = document.activeElement instanceof HTMLElement ? document.activeElement : null;
      if (currentActive && !container?.contains(currentActive)) {
        previousFocusRef.current = currentActive;
      }
      wasOpenRef.current = true;
    }
    if (confirmDiscard) return;
    const handleFocusIn = (event: FocusEvent) => {
      const root = drawerRef.current;
      if (!root) return;
      const eventTarget = event.target;
      if (eventTarget instanceof Node && root.contains(eventTarget)) return;
      if (isInsideNestedOverlay(eventTarget, root)) return;
      const focusables = getDrawerFocusables(root);
      (focusables[0] ?? root).focus({ preventScroll: true });
    };
    document.addEventListener("focusin", handleFocusIn, true);
    return () => {
      document.removeEventListener("focusin", handleFocusIn, true);
    };
  }, [confirmDiscard, open, returnFocusRef]);

  useEffect(() => {
    if (!open) return;
    const onWindowKeyDown = (event: globalThis.KeyboardEvent) => {
      if (event.isComposing) return;
      if (event.key === "Tab" && !confirmDiscard && !openPopoverFieldID) {
        const root = drawerRef.current;
        if (!root) return;
        const focusables = getDrawerFocusables(root);
        if (focusables.length === 0) {
          event.preventDefault();
          root.focus({ preventScroll: true });
          return;
        }
        const first = focusables[0];
        const last = focusables[focusables.length - 1];
        const active = document.activeElement instanceof HTMLElement ? document.activeElement : null;
        if (event.shiftKey) {
          if (!active || !root.contains(active) || active === first) {
            event.preventDefault();
            last.focus({ preventScroll: true });
          }
        } else if (!active || !root.contains(active) || active === last) {
          event.preventDefault();
          first.focus({ preventScroll: true });
        }
        return;
      }
      if ((event.metaKey || event.ctrlKey) && event.key === "Enter" && !confirmDiscard) {
        event.preventDefault();
        void submitRef.current("close");
        return;
      }
      if (event.key === "Escape" && !confirmDiscard && !openPopoverFieldID) {
        event.preventDefault();
        event.stopPropagation();
        requestCloseRef.current();
      }
    };
    window.addEventListener("keydown", onWindowKeyDown);
    return () => window.removeEventListener("keydown", onWindowKeyDown);
  }, [confirmDiscard, open, openPopoverFieldID]);

  const clearFieldError = (fieldID: string) => {
    setFieldErrors(current => {
      if (!current[fieldID]) return current;
      const next = { ...current };
      delete next[fieldID];
      return next;
    });
  };

  const setFieldText = (fieldID: string, nextValue: string) => {
    setTextDrafts(current => ({ ...current, [fieldID]: nextValue }));
    clearFieldError(fieldID);
    setSubmitError("");
  };

  const setFieldValue = (fieldID: string, nextValue: unknown) => {
    setValues(current => {
      const next = { ...current };
      if (nextValue === undefined || nextValue === false || (Array.isArray(nextValue) && nextValue.length === 0)) {
        delete next[fieldID];
      } else {
        next[fieldID] = nextValue;
      }
      return next;
    });
    clearFieldError(fieldID);
    setSubmitError("");
  };

  const handleUploadAttachments = async (field: FieldInfo) => {
    if (uploadingFieldID || submitting) return;
    const sources = await chooseFiles(attachmentInputRef.current);
    if (!sources.length) return;
    const existingIDs = attachmentIDs(values[field.id]);
    const controller = new AbortController();
    uploadAbortRef.current = controller;
    setUploadingFieldID(field.id);
    clearFieldError(field.id);
    try {
      const result = await uploadAttachmentBatch({
        sources,
        existingIDs,
        signal: controller.signal,
      });
      if (result.limitExceeded) {
        setFieldErrors(current => ({
          ...current,
          [field.id]: { kind: "attachmentLimit" },
        }));
        return;
      }
      if (Object.keys(result.addedRefs).length > 0) {
        setDraftRefs(current => mergeWorkspaceRefs(current, result.addedRefs));
      }
      setFieldValue(field.id, result.nextIDs);
    } catch (error) {
      if (!controller.signal.aborted) {
        setFieldErrors(current => ({ ...current, [field.id]: errorMessage(error) }));
      }
    } finally {
      if (uploadAbortRef.current === controller) {
        uploadAbortRef.current = null;
      }
      setUploadingFieldID(undefined);
    }
  };

  const buildPayload = (): { payload: Row["values"]; errors: Record<string, string> } => {
    const payload: Row["values"] = {};
    const errors: Record<string, string> = {};
    for (const field of allEditableFields) {
      if (field.kind === "text") {
        const raw = textDrafts[field.id];
        if (raw !== undefined && raw.length > 0) {
          payload[field.id] = raw;
        }
      } else if (field.kind === "number") {
        const raw = (textDrafts[field.id] ?? "").trim();
        if (raw.length > 0) {
          try {
            payload[field.id] = exactNumber(raw, field.config.format === "integer");
          } catch (error) {
            errors[field.id] = errorMessage(error);
          }
        }
      } else if (field.kind === "url") {
        const raw = (textDrafts[field.id] ?? "").trim();
        if (raw.length > 0) {
          try {
            payload[field.id] = parseInput(field, raw);
          } catch (error) {
            errors[field.id] = errorMessage(error);
          }
        }
      } else {
        const val = values[field.id];
        if (val !== undefined) {
          payload[field.id] = val;
        }
      }
    }
    return { payload, errors };
  };

  const submit = async (mode: "close" | "continue") => {
    if (submitting || uploadingFieldID) return;
    const { payload, errors } = buildPayload();
    if (Object.keys(errors).length > 0) {
      setFieldErrors(errors);
      return;
    }
    setSubmitting(true);
    setSubmitError(undefined);
    try {
      const receipt = await unwrapWorkspace<{ status: string; items?: { rowID?: string; etag?: string }[]; error?: { code?: string; message?: string } }>(
        client.POST("/api/v1/workspace/tables/{id}/rows", {
          ...rawResponse,
          params: { path: { id: table.id } },
          headers: { "Idempotency-Key": requestID() },
          body: {
            rows: [payload],
            ifDefinitionETag: table.definitionETag,
          },
        }),
      );
      const newID = receipt.items?.[0]?.rowID;
      if (receipt.status !== "committed" || !newID) {
        const problem = receipt.error;
        throw new LocalizedError(
          () => (problem?.code ? translateWorkspaceError(problem.code, problem.message || wt("WriteFailed")) : (problem?.message || wt("WriteFailed"))),
          problem?.code || "write-failed",
        );
      }
      const committedRefs = draftRefs;
      if (mode === "continue") {
        resetForm(true);
        await onCreated(newID, payload, committedRefs);
      } else {
        onClose();
        await onCreated(newID, payload, committedRefs);
      }
    } catch (error) {
      setSubmitError(error);
    } finally {
      setSubmitting(false);
    }
  };
  submitRef.current = submit;

  const toggleOption = (field: FieldInfo, optionID: string) => {
    if (field.kind === "multiSelect") {
      const current = optionValue(field, values[field.id]);
      const next = current.includes(optionID) ? current.filter(id => id !== optionID) : [...current, optionID];
      setFieldValue(field.id, next);
    } else {
      const current = typeof values[field.id] === "string" ? values[field.id] : undefined;
      setFieldValue(field.id, current === optionID ? undefined : optionID);
      setOpenPopoverFieldID(undefined);
    }
  };

  const chooseReference = (field: FieldInfo, caption: ReferenceCaption) => {
    const addedRef = captionToWorkspaceRefs(field.kind, caption, field.config.table);
    if (Object.keys(addedRef).length > 0) {
      setDraftRefs(current => mergeWorkspaceRefs(current, addedRef));
    }
    if (field.config.multiple) {
      const current = referenceIDs(field, values[field.id]);
      const next = current.includes(caption.id) ? current.filter(id => id !== caption.id) : [...current, caption.id];
      setFieldValue(field.id, next);
    } else {
      setFieldValue(field.id, caption.id);
      setOpenPopoverFieldID(undefined);
    }
    setPickerQuery("");
  };

  const removeReferenceAt = (field: FieldInfo, index: number) => {
    if (field.config.multiple) {
      const current = referenceIDs(field, values[field.id]);
      setFieldValue(field.id, current.filter((_, idx) => idx !== index));
    } else {
      setFieldValue(field.id, undefined);
    }
  };

  const renderFieldControl = (field: FieldInfo, isFirst: boolean, isTitle: boolean) => {
    const inputID = `${fieldPrefix}-${field.id}`;
    const error = fieldErrors[field.id];

    if (field.kind === "text") {
      return (
        <textarea
          id={inputID}
          ref={el => {
            if (isFirst) firstInputRef.current = el;
            autoSizeTextarea(el);
          }}
          rows={isTitle ? 1 : 2}
          aria-label={field.name}
          aria-invalid={!!error || undefined}
          placeholder={isTitle ? wt("Untitled") : ""}
          value={textDrafts[field.id] ?? ""}
          onChange={event => {
            setFieldText(field.id, event.target.value);
            autoSizeTextarea(event.currentTarget);
          }}
          className={`w-full resize-none rounded-control border border-input bg-background px-2.5 py-1.5 text-foreground outline-none transition-colors placeholder:text-muted-foreground/60 focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring/30 ${
            isTitle ? "text-lg font-semibold leading-snug" : "text-sm leading-relaxed"
          }`}
        />
      );
    }

    if (field.kind === "number") {
      return (
        <Input
          id={inputID}
          ref={el => {
            if (isFirst) firstInputRef.current = el;
          }}
          type="text"
          inputMode="decimal"
          aria-label={field.name}
          aria-invalid={!!error || undefined}
          value={textDrafts[field.id] ?? ""}
          onChange={event => setFieldText(field.id, event.target.value)}
          className="h-8 tabular-nums"
        />
      );
    }

    if (field.kind === "url") {
      return (
        <Input
          id={inputID}
          ref={el => {
            if (isFirst) firstInputRef.current = el;
          }}
          type="url"
          placeholder="https://"
          aria-label={field.name}
          aria-invalid={!!error || undefined}
          value={textDrafts[field.id] ?? ""}
          onChange={event => setFieldText(field.id, event.target.value)}
          className="h-8"
        />
      );
    }

    if (field.kind === "checkbox") {
      const checked = values[field.id] === true;
      return (
        <div className="flex h-8 items-center">
          <Checkbox
            id={inputID}
            aria-label={field.name}
            checked={checked}
            onCheckedChange={next => setFieldValue(field.id, next === true)}
          />
        </div>
      );
    }

    if (optionKind(field)) {
      const selected = optionValue(field, values[field.id]);
      const isPopoverOpen = openPopoverFieldID === field.id;
      return (
        <Popover
          open={isPopoverOpen}
          onOpenChange={nextOpen => {
            setOpenPopoverFieldID(nextOpen ? field.id : undefined);
            if (nextOpen) setPickerQuery("");
          }}
        >
          <PopoverTrigger asChild>
            <button
              id={inputID}
              type="button"
              aria-label={field.name}
              className="flex min-h-8 w-full flex-wrap items-center gap-1 rounded-control border border-input bg-background px-2 py-1 text-left text-sm transition-colors hover:bg-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40"
            >
              {selected.length > 0 ? (
                selected.map(id => (
                  <OptionChip
                    key={id}
                    field={field}
                    id={id}
                    remove={
                      field.kind === "multiSelect"
                        ? () => toggleOption(field, id)
                        : undefined
                    }
                  />
                ))
              ) : (
                <span className="text-muted-foreground/70">{wt("SelectOptionPlaceholder")}</span>
              )}
            </button>
          </PopoverTrigger>
          <PopoverContent align="start" className="w-72 p-2">
            <OptionList
              field={field}
              selected={selected}
              query={pickerQuery}
              search={setPickerQuery}
              choose={id => toggleOption(field, id)}
              create={
                onCreateOption
                  ? (optionName) => {
                      void Promise.resolve(onCreateOption(field, optionName)).then((createdID) => {
                        if (createdID) {
                          toggleOption(field, createdID);
                        }
                        setPickerQuery("");
                      });
                    }
                  : undefined
              }
              multiple={field.kind === "multiSelect"}
              removeLast={
                field.kind === "multiSelect" && selected.length > 0
                  ? () => setFieldValue(field.id, selected.slice(0, -1))
                  : undefined
              }
            />
          </PopoverContent>
        </Popover>
      );
    }

    if (field.kind === "date") {
      const formatted = displayCellValue(field, values[field.id], locale);
      const isPopoverOpen = openPopoverFieldID === field.id;
      const commitDate = (nextDay: string, nextTime: string, closeAfter: boolean) => {
        try {
          const parsed = dateValue(field, nextDay, nextTime, values[field.id]);
          setFieldValue(field.id, parsed);
          setDateInlineError("");
          if (closeAfter) setOpenPopoverFieldID(undefined);
        } catch (err) {
          setDateInlineError(errorMessage(err));
        }
      };
      return (
        <Popover
          open={isPopoverOpen}
          onOpenChange={nextOpen => {
            if (nextOpen) {
              setDateTimeDraft(dateDraft(field, values[field.id]));
              setDateInlineError("");
              setOpenPopoverFieldID(field.id);
            } else {
              if (dateTimeDraft.day.trim() || dateTimeDraft.time.trim()) {
                try {
                  const parsed = dateValue(field, dateTimeDraft.day, dateTimeDraft.time, values[field.id]);
                  setFieldValue(field.id, parsed);
                } catch {
                  setDateInlineError("");
                }
              }
              setOpenPopoverFieldID(undefined);
            }
          }}
        >
          <PopoverTrigger asChild>
            <button
              id={inputID}
              type="button"
              aria-label={field.name}
              className="flex h-8 w-full items-center justify-between gap-2 rounded-control border border-input bg-background px-2.5 text-left text-sm transition-colors hover:bg-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40"
            >
              <span className={formatted ? "text-foreground" : "text-muted-foreground/70"}>
                {formatted || wt("DateInputHint")}
              </span>
              <Calendar aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
            </button>
          </PopoverTrigger>
          <PopoverContent align="start" className="w-72 p-2.5">
            <DateEditor
              field={field}
              day={dateTimeDraft.day}
              time={dateTimeDraft.time}
              invalid={dateInlineError}
              inputRef={null}
              changeDay={day => {
                setDateTimeDraft(current => ({ ...current, day }));
                setDateInlineError("");
              }}
              changeTime={time => {
                setDateTimeDraft(current => ({ ...current, time }));
                setDateInlineError("");
              }}
              choose={day => {
                const nextTime = field.config.withTime ? dateTimeDraft.time || "00:00" : "";
                setDateTimeDraft({ day, time: nextTime });
                commitDate(day, nextTime, !field.config.withTime);
              }}
              clear={() => {
                setDateTimeDraft({ day: "", time: "" });
                setDateInlineError("");
                setFieldValue(field.id, undefined);
                setOpenPopoverFieldID(undefined);
              }}
              keys={event => {
                if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                  event.preventDefault();
                  commitDate(dateTimeDraft.day, dateTimeDraft.time, true);
                }
              }}
            />
          </PopoverContent>
        </Popover>
      );
    }

    if (referenceKind(field.kind)) {
      const selected = referenceIDs(field, values[field.id]);
      const captions = referenceCaptions(field, selected, mergedRefs);
      const isPopoverOpen = openPopoverFieldID === field.id;
      return (
        <Popover
          open={isPopoverOpen}
          onOpenChange={nextOpen => {
            setOpenPopoverFieldID(nextOpen ? field.id : undefined);
            if (nextOpen) setPickerQuery("");
          }}
        >
          <PopoverTrigger asChild>
            <button
              id={inputID}
              type="button"
              aria-label={field.name}
              className="flex min-h-8 w-full flex-wrap items-center gap-1 rounded-control border border-input bg-background px-2 py-1 text-left text-sm transition-colors hover:bg-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40"
            >
              {captions.length > 0 ? (
                <ReferenceChips
                  field={field}
                  captions={captions}
                  refs={mergedRefs}
                  remove={idx => removeReferenceAt(field, idx)}
                />
              ) : (
                <span className="text-muted-foreground/70">{wt("UseReference")}</span>
              )}
            </button>
          </PopoverTrigger>
          <PopoverContent align="start" className="w-80 p-2">
            {field.kind === "identity" ? (
              <IdentityPicker
                field={field}
                query={pickerQuery}
                selected={selected}
                inputRef={null}
                search={setPickerQuery}
                choose={caption => chooseReference(field, caption)}
                removeLast={() => {
                  if (selected.length > 0) removeReferenceAt(field, selected.length - 1);
                }}
                commit={() => setOpenPopoverFieldID(undefined)}
              />
            ) : field.kind === "relation" ? (
              <RelationPicker
                field={field}
                query={pickerQuery}
                selected={selected}
                inputRef={null}
                search={setPickerQuery}
                choose={caption => chooseReference(field, caption)}
                removeLast={() => {
                  if (selected.length > 0) removeReferenceAt(field, selected.length - 1);
                }}
                commit={() => setOpenPopoverFieldID(undefined)}
              />
            ) : field.kind === "file" ? (
              <PageLinkPicker
                selected={selected[0]}
                choose={caption => chooseReference(field, caption)}
              />
            ) : (
              <URIRefPicker
                field={field}
                query={pickerQuery}
                inputRef={null}
                search={setPickerQuery}
                choose={caption => chooseReference(field, caption)}
                removeLast={() => {
                  if (selected.length > 0) removeReferenceAt(field, selected.length - 1);
                }}
                commit={() => setOpenPopoverFieldID(undefined)}
              />
            )}
          </PopoverContent>
        </Popover>
      );
    }

    if (field.kind === "attachment") {
      const items = resolveAttachmentItems(values[field.id], mergedRefs);
      const isUploading = uploadingFieldID === field.id;
      return (
        <div className="space-y-1.5">
          {items.length > 0 && (
            <ul className="space-y-1">
              {items.map(item => (
                <li
                  key={item.id}
                  className="flex items-center justify-between gap-2 rounded-control border border-border/80 bg-muted/30 px-2 py-1 text-xs"
                >
                  <span className="flex min-w-0 items-center gap-1.5 truncate">
                    <Paperclip aria-hidden className="size-3 shrink-0 text-muted-foreground" />
                    <span className="truncate">{item.name}</span>
                  </span>
                  <button
                    type="button"
                    aria-label={`${wt("Remove")} ${item.name}`}
                    onClick={() => setFieldValue(field.id, removeAttachmentID(attachmentIDs(values[field.id]), item.id))}
                    className="inline-flex size-5 shrink-0 items-center justify-center rounded-sm text-muted-foreground hover:bg-hover hover:text-destructive"
                  >
                    <Trash2 aria-hidden className="size-3" />
                  </button>
                </li>
              ))}
            </ul>
          )}
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={isUploading || submitting}
            onClick={() => void handleUploadAttachments(field)}
            className="h-7 gap-1.5 text-xs"
          >
            <Plus aria-hidden className="size-3.5" />
            {isUploading ? wt("Loading") : wt("UploadAttachment")}
          </Button>
        </div>
      );
    }

    return null;
  };

  const renderFieldError = (err: string | { kind: "attachmentLimit" } | undefined) => {
    if (!err) return null;
    return (
      <p role="alert" className="text-xs text-destructive">
        {typeof err === "string" ? err : wt("AttachmentLimitExceeded")}
      </p>
    );
  };

  if (!open) return null;

  let firstAssigned = false;

  return (
    <>
      <div className="absolute inset-0 z-40 flex justify-end">
        <div
          aria-hidden="true"
          onClick={requestClose}
          className="absolute inset-0 bg-black/25 backdrop-blur-[1px]"
        />
        <div
          ref={drawerRef}
          tabIndex={-1}
          role="dialog"
          aria-labelledby={formTitleID}
          data-testid="create-record-drawer"
          className="relative z-10 flex h-full w-full max-w-[520px] flex-col border-l border-border bg-background shadow-peek outline-none"
        >
          <header className="flex h-12 shrink-0 items-center justify-between gap-2 border-b border-grid-line px-5">
            <input ref={attachmentInputRef} type="file" multiple className="hidden" tabIndex={-1} aria-hidden="true" />
            <div className="flex min-w-0 items-center gap-2">
              <h2 id={formTitleID} className="truncate text-base font-semibold text-foreground">
                {wt("AddRecord")}
              </h2>
              <span className="truncate text-xs text-muted-foreground">{table.name}</span>
            </div>
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label={wt("Close")}
              disabled={submitting}
              onClick={requestClose}
            >
              <X className="size-4" aria-hidden />
            </Button>
          </header>

          <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-5 py-4">
            {allEditableFields.length === 0 ? (
              <p className="text-sm text-muted-foreground">{wt("NoWritableFields")}</p>
            ) : (
              <div className="space-y-4">
                {titleField && (() => {
                  const isFirst = !firstAssigned;
                  firstAssigned = true;
                  return (
                    <div key={titleField.id} data-create-field={titleField.id} className="space-y-1.5">
                      <label
                        htmlFor={`${fieldPrefix}-${titleField.id}`}
                        className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground"
                      >
                        <FieldIcon kind={titleField.kind} primary className="size-3.5 shrink-0" />
                        <span>{titleField.name}</span>
                      </label>
                      {renderFieldControl(titleField, isFirst, true)}
                      {renderFieldError(fieldErrors[titleField.id])}
                    </div>
                  );
                })()}

                {sections.map(sec => (
                  <div key={sec.id} className="space-y-3">
                    {sec.showTitle && (
                      <h3 className="border-b border-grid-line pb-1 text-xs font-semibold tracking-wide text-muted-foreground">
                        {sec.title}
                      </h3>
                    )}
                    <div className="space-y-3">
                      {sec.fields.map(field => {
                        const isFirst = !firstAssigned;
                        firstAssigned = true;
                        const inputID = `${fieldPrefix}-${field.id}`;
                        return (
                          <div key={field.id} data-create-field={field.id} className="space-y-1">
                            <label
                              htmlFor={inputID}
                              className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground"
                            >
                              <FieldIcon kind={field.kind} primary={field.id === table.primary} className="size-3.5 shrink-0" />
                              <span>{field.name}</span>
                            </label>
                            {renderFieldControl(field, isFirst, false)}
                            {renderFieldError(fieldErrors[field.id])}
                          </div>
                        );
                      })}
                    </div>
                  </div>
                ))}
              </div>
            )}

            {submitError != null && (
              <p role="alert" className="mt-4 rounded-control border border-destructive/30 bg-destructive-soft px-3 py-2 text-xs text-destructive">
                {errorMessage(submitError)}
              </p>
            )}
          </div>

          <footer className="flex shrink-0 items-center justify-between gap-2 border-t border-grid-line bg-background px-5 py-3">
            <div className="flex items-center gap-2">
              <Button type="button" variant="outline" size="sm" disabled={submitting} onClick={requestClose}>
                {wt("Cancel")}
              </Button>
              <span className="hidden text-[11px] text-muted-foreground sm:inline">
                {formatMessage(wt("AddRecordShortcutHint"), { mod: modKeyLabel() })}
              </span>
            </div>
            <div className="flex items-center gap-2">
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={submitting || !!uploadingFieldID}
                onClick={() => void submit("continue")}
              >
                {wt("SaveAndAddAnother")}
              </Button>
              <Button
                type="button"
                size="sm"
                disabled={submitting || !!uploadingFieldID}
                onClick={() => void submit("close")}
              >
                {wt("AddRecord")}
              </Button>
            </div>
          </footer>
        </div>
      </div>

      <Dialog open={confirmDiscard} onOpenChange={setConfirmDiscard}>
        <DialogContent>
          <DialogHeader
            title={wt("DiscardNewRecordTitle")}
            description={wt("DiscardNewRecordDescription")}
          />
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setConfirmDiscard(false)}>
              {wt("KeepEditing")}
            </Button>
            <Button
              type="button"
              variant="destructive"
              onClick={() => {
                setConfirmDiscard(false);
                onClose();
              }}
            >
              {wt("Discard")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}
