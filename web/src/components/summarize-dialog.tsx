import { useMutation } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { Sparkles } from "lucide-react";
import { useEffect, useState, type FormEvent } from "react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { Input, Textarea } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Run } from "@/lib/api";
import { cn } from "@/lib/utils";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";

type PresetRange = "24h" | "7d" | "30d" | "custom";

export interface SummarizeDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  channelID: string;
  sessionID: string;
  targetName?: string;
}

function toLocalDateTimeInput(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

function presetWindow(preset: Exclude<PresetRange, "custom">, now: Date): { start: string; end: string } {
  const hours = preset === "24h" ? 24 : preset === "30d" ? 30 * 24 : 7 * 24;
  const start = new Date(now.getTime() - hours * 3600_000);
  return { start: start.toISOString(), end: now.toISOString() };
}

/**
 * SummarizeDialog starts a one-off agent-backed session analysis summary Run via POST /api/v1/analyze/summarize.
 */
export function SummarizeDialog({
  open,
  onOpenChange,
  channelID,
  sessionID,
  targetName,
}: SummarizeDialogProps) {
  const locale = useLocale();
  const navigate = useNavigate();
  const [preset, setPreset] = useState<PresetRange>("7d");
  const [customStart, setCustomStart] = useState(() => toLocalDateTimeInput(new Date(Date.now() - 7 * 24 * 3600_000)));
  const [customEnd, setCustomEnd] = useState(() => toLocalDateTimeInput(new Date()));
  const [focus, setFocus] = useState("");
  const [rangeInvalid, setRangeInvalid] = useState(false);
  const [formError, setFormError] = useState("");

  useEffect(() => {
    if (!open) return;
    const now = new Date();
    setPreset("7d");
    setCustomStart(toLocalDateTimeInput(new Date(now.getTime() - 7 * 24 * 3600_000)));
    setCustomEnd(toLocalDateTimeInput(now));
    setFocus("");
    setRangeInvalid(false);
    setFormError("");
  }, [open, channelID, sessionID]);

  const mutation = useMutation({
    mutationFn: (payload: { start: string; end: string; focus?: string }) =>
      unwrap<Run>(
        client.POST("/api/v1/analyze/summarize", {
          body: {
            channelID,
            sessionID,
            start: payload.start,
            end: payload.end,
            language: locale,
            ...(payload.focus ? { focus: payload.focus } : {}),
          },
        }),
      ),
    onSuccess: (run) => {
      onOpenChange(false);
      toast.success(channelsText.analyzeStartedToast, {
        action: {
          label: channelsText.analyzeViewRun,
          onClick: () => {
            void navigate({ to: "/runs/$runID", params: { runID: run.id } });
          },
        },
      });
    },
    onError: (err) => {
      const msg = errorMessage(err);
      setFormError(msg);
      toast.error(msg);
    },
  });

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    setRangeInvalid(false);
    setFormError("");
    let startISO: string;
    let endISO: string;
    if (preset === "custom") {
      const startDate = new Date(customStart);
      const endDate = new Date(customEnd);
      if (Number.isNaN(startDate.getTime()) || Number.isNaN(endDate.getTime()) || endDate.getTime() < startDate.getTime()) {
        setRangeInvalid(true);
        return;
      }
      startISO = startDate.toISOString();
      endISO = endDate.toISOString();
    } else {
      const win = presetWindow(preset, new Date());
      startISO = win.start;
      endISO = win.end;
    }
    mutation.mutate({
      start: startISO,
      end: endISO,
      focus: focus.trim() || undefined,
    });
  };

  const displayTarget = targetName?.trim() || sessionID;
  const presets: { value: PresetRange; label: string }[] = [
    { value: "24h", label: channelsText.analyzeRange24h },
    { value: "7d", label: channelsText.analyzeRange7d },
    { value: "30d", label: channelsText.analyzeRange30d },
    { value: "custom", label: channelsText.analyzeRangeCustom },
  ];

  return (
    <Dialog open={open} onOpenChange={(next) => { if (!mutation.isPending) onOpenChange(next); }}>
      <DialogContent>
        <DialogHeader
          title={formatMessage(channelsText.analyzeSummarizeTitle, { name: displayTarget })}
          description={channelsText.analyzeSummarizeDesc}
        />
        <form onSubmit={handleSubmit} className="grid gap-4">
          <div className="grid gap-2">
            <span className="text-xs font-medium text-muted-foreground">{channelsText.analyzeRangeLabel}</span>
            <div className="flex flex-wrap gap-1.5" role="radiogroup" aria-label={channelsText.analyzeRangeLabel}>
              {presets.map((option) => {
                const selected = preset === option.value;
                return (
                  <button
                    key={option.value}
                    type="button"
                    role="radio"
                    aria-checked={selected}
                    onClick={() => {
                      setPreset(option.value);
                      setRangeInvalid(false);
                      setFormError("");
                    }}
                    className={cn(
                      "rounded-pill border px-3 py-1 text-xs font-medium transition-colors",
                      selected
                        ? "border-primary bg-primary/10 text-primary"
                        : "border-border bg-card text-muted-foreground hover:bg-hover hover:text-foreground",
                    )}
                  >
                    {option.label}
                  </button>
                );
              })}
            </div>
          </div>

          {preset === "custom" && (
            <div className="grid gap-3 sm:grid-cols-2">
              <label className="grid gap-1 text-xs font-medium text-muted-foreground">
                <span>{channelsText.analyzeStartLabel}</span>
                <Input
                  type="datetime-local"
                  value={customStart}
                  onChange={(e) => setCustomStart(e.target.value)}
                  required
                />
              </label>
              <label className="grid gap-1 text-xs font-medium text-muted-foreground">
                <span>{channelsText.analyzeEndLabel}</span>
                <Input
                  type="datetime-local"
                  value={customEnd}
                  onChange={(e) => setCustomEnd(e.target.value)}
                  required
                />
              </label>
            </div>
          )}

          <label className="grid gap-1.5 text-xs font-medium text-muted-foreground">
            <span>{channelsText.analyzeFocusLabel}</span>
            <Textarea
              rows={3}
              value={focus}
              onChange={(e) => setFocus(e.target.value)}
              placeholder={channelsText.analyzeFocusPlaceholder}
            />
          </label>

          {(rangeInvalid || formError) && (
            <p role="alert" className="text-xs text-destructive">
              {rangeInvalid ? channelsText.analyzeInvalidRange : formError}
            </p>
          )}

          <DialogFooter>
            <Button type="button" variant="outline" disabled={mutation.isPending} onClick={() => onOpenChange(false)}>
              {shared.cancel}
            </Button>
            <Button type="submit" disabled={mutation.isPending}>
              <Sparkles className="size-3.5" aria-hidden />
              {mutation.isPending ? channelsText.analyzeStarting : channelsText.analyzeStartButton}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
