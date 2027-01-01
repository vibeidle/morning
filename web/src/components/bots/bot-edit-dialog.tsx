import { useState, type FormEvent } from "react";
import { BotAvatarPicker } from "@/components/bots/bot-avatar-picker";
import { ModelSelect } from "@/components/pickers";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { useNotifyDirty } from "@/components/ui/dirty-leave-guard";
import { Field, Input, Textarea } from "@/components/ui/form";
import { errorMessage, type Bot } from "@/lib/api";
import { MAX_BOT_NAME_RUNES, type UpdateBotReq } from "@/lib/bots";
import { botsText } from "@/locales/bots";
import { useLocale } from "@/locales/runtime";
import { shared } from "@/locales/shared";
import { workbenchText } from "@/locales/workbench";

export interface BotEditDialogProps {
  bot: Bot;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onDirtyChange?: (dirty: boolean) => void;
  onSave: (body: UpdateBotReq) => Promise<void>;
}

/** BotEditDialog edits a Bot's name, description, and default model override (D-47, M7). */
export function BotEditDialog({
  bot,
  open,
  onOpenChange,
  onDirtyChange,
  onSave,
}: BotEditDialogProps) {
  useLocale();
  const [name, setName] = useState(bot.name);
  const [avatar, setAvatar] = useState(bot.avatar ?? "");
  const [description, setDescription] = useState(bot.description ?? "");
  const [model, setModel] = useState(bot.model ?? "");
  const [nameError, setNameError] = useState<"required" | "too_long" | null>(null);
  const [submitError, setSubmitError] = useState<unknown>(null);
  const [pending, setPending] = useState(false);

  const [syncKey, setSyncKey] = useState("");
  const currentKey = open ? `${bot.id}:${bot.updatedAt}:open` : "closed";
  if (currentKey !== syncKey) {
    setSyncKey(currentKey);
    if (open) {
      setName(bot.name);
      setAvatar(bot.avatar ?? "");
      setDescription(bot.description ?? "");
      setModel(bot.model ?? "");
      setNameError(null);
      setSubmitError(null);
    }
  }

  const dirty =
    open &&
    (name !== bot.name ||
      avatar !== (bot.avatar ?? "") ||
      description !== (bot.description ?? "") ||
      model !== (bot.model ?? ""));
  useNotifyDirty(dirty, onDirtyChange);

  const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setSubmitError(null);
    const trimmedName = name.trim();
    const runeCount = Array.from(trimmedName).length;
    if (!trimmedName) {
      setNameError("required");
      return;
    }
    if (runeCount > MAX_BOT_NAME_RUNES) {
      setNameError("too_long");
      return;
    }
    setNameError(null);

    const trimmedDesc = description.trim();
    const trimmedModel = model.trim();
    const body: UpdateBotReq = {};
    if (trimmedName !== bot.name) body.name = trimmedName;
    if (avatar !== (bot.avatar ?? "")) body.avatar = avatar;
    if (trimmedDesc !== (bot.description ?? "")) body.description = trimmedDesc;
    if (trimmedModel !== (bot.model ?? "")) body.model = trimmedModel;

    if (Object.keys(body).length === 0) {
      onOpenChange(false);
      return;
    }

    setPending(true);
    try {
      await onSave(body);
      onOpenChange(false);
    } catch (err) {
      setSubmitError(err);
    } finally {
      setPending(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={(next) => { if (!pending) onOpenChange(next); }}>
      <DialogContent className="max-w-md" aria-label={workbenchText.botsEditProfileTitle}>
        <DialogHeader title={workbenchText.botsEditProfileTitle} />
        <form onSubmit={(e) => void handleSubmit(e)} noValidate className="grid gap-4">
          <div className="flex items-start gap-4">
            <BotAvatarPicker
              id={bot.id}
              name={name || bot.name}
              value={avatar}
              disabled={pending}
              onChange={setAvatar}
            />
            <div className="min-w-0 flex-1">
              <Field
                label={botsText.nameLabel}
                fieldKey="name"
                required
                error={
                  nameError === "required"
                    ? botsText.errNameRequired
                    : nameError === "too_long"
                      ? botsText.errNameTooLong
                      : undefined
                }
              >
                {(p) => (
                  <Input
                    {...p}
                    value={name}
                    placeholder={botsText.namePlaceholder}
                    onChange={(e) => {
                      setName(e.target.value);
                      setNameError(null);
                    }}
                  />
                )}
              </Field>
            </div>
          </div>

          <Field label={botsText.introLabel} fieldKey="description">
            {(p) => (
              <Textarea
                {...p}
                rows={3}
                value={description}
                placeholder={botsText.descriptionPlaceholder}
                onChange={(e) => setDescription(e.target.value)}
              />
            )}
          </Field>

          <Field label={botsText.defaultModelLabel} fieldKey="model">
            {(p) => (
              <ModelSelect
                {...p}
                emptyLabel={botsText.modelFollowDefault}
                value={model}
                onChange={setModel}
              />
            )}
          </Field>

          {submitError != null && (
            <p role="alert" className="rounded-control bg-destructive-soft px-3 py-2 text-xs text-destructive">
              {errorMessage(submitError)}
            </p>
          )}

          <DialogFooter>
            <Button type="button" variant="outline" disabled={pending} onClick={() => onOpenChange(false)}>
              {shared.cancel}
            </Button>
            <Button type="submit" loading={pending}>
              {workbenchText.botsSaveBtn}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
