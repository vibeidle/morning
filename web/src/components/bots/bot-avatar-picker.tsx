import { Dices, Pencil } from "lucide-react";
import { BotAvatar } from "@/components/bots/bot-avatar";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/menu";
import {
  BOT_AVATAR_COLORS,
  BOT_AVATAR_MASCOTS,
  formatBotAvatarPreset,
  randomBotAvatarPreset,
  resolveBotAvatar,
  type BotAvatarColor,
  type BotAvatarMascot,
} from "@/lib/bot-avatar";
import { cn } from "@/lib/utils";
import { botsText } from "@/locales/bots";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

function mascotLabel(mascot: BotAvatarMascot): string {
  return botsText[`mascot_${mascot}`];
}

function colorLabel(color: BotAvatarColor): string {
  return botsText[`color_${color}`];
}

export interface BotAvatarPickerProps {
  id?: string;
  name?: string;
  value?: string;
  disabled?: boolean;
  onChange: (nextAvatar: string) => void;
}

/** BotAvatarPicker renders a 52px avatar preview trigger that opens a Popover to pick mascot, color, or a random pair. */
export function BotAvatarPicker({ id, name, value, disabled = false, onChange }: BotAvatarPickerProps) {
  useLocale();
  const resolved = resolveBotAvatar({ id, avatar: value, name });
  const activePreset = resolved.kind === "preset" ? resolved.preset : resolved.fallback;
  const summaryLabel = formatMessage(botsText.avatarSummaryPair, {
    mascot: mascotLabel(activePreset.mascot),
    color: colorLabel(activePreset.color),
  });

  return (
    <Popover>
      <PopoverTrigger asChild>
        <button
          type="button"
          disabled={disabled}
          aria-label={botsText.changeAvatar}
          title={botsText.changeAvatar}
          data-bot-avatar-picker-trigger=""
          className="relative inline-flex size-[52px] shrink-0 rounded-[14px] outline-none transition-shadow focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-background data-[state=open]:ring-2 data-[state=open]:ring-ring data-[state=open]:ring-offset-2 data-[state=open]:ring-offset-background disabled:cursor-not-allowed disabled:opacity-50"
        >
          <BotAvatar id={id} avatar={value} name={name} size="lg" />
          <span
            aria-hidden="true"
            className="absolute -right-[5px] -bottom-[5px] inline-flex size-5 items-center justify-center rounded-full border border-border bg-background text-muted-foreground shadow-xs"
          >
            <Pencil className="size-[11px]" />
          </span>
        </button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        sideOffset={8}
        aria-label={botsText.chooseAvatarTitle}
        className="w-[312px] rounded-card border-0 bg-popover p-3 text-popover-foreground shadow-popover"
      >
        <div className="mb-1.5 flex h-7 items-center justify-between gap-2">
          <span className="truncate text-xs text-muted-foreground">{summaryLabel}</span>
          <button
            type="button"
            onClick={() => onChange(formatBotAvatarPreset(randomBotAvatarPreset(activePreset)))}
            className="inline-flex h-7 shrink-0 items-center gap-1.5 rounded-control px-2 text-xs text-foreground transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
          >
            <Dices className="size-3.5 shrink-0" aria-hidden />
            <span>{botsText.avatarRandom}</span>
          </button>
        </div>

        <div
          role="group"
          aria-label={botsText.avatarMascotGroup}
          className="grid grid-cols-8 justify-between gap-y-1"
        >
          {BOT_AVATAR_MASCOTS.map((mascot) => {
            const selected = resolved.kind === "preset" && activePreset.mascot === mascot;
            const label = mascotLabel(mascot);
            return (
              <button
                key={mascot}
                type="button"
                aria-label={label}
                title={label}
                aria-pressed={selected}
                onClick={() => onChange(formatBotAvatarPreset({ mascot, color: activePreset.color }))}
                className={cn(
                  "inline-flex size-[34px] items-center justify-center rounded-[9px] transition-colors hover:bg-hover focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
                  selected && "ring-[1.5px] ring-inset ring-foreground",
                )}
              >
                <BotAvatar avatar={formatBotAvatarPreset({ mascot, color: activePreset.color })} size="md" />
              </button>
            );
          })}
        </div>

        <div
          role="group"
          aria-label={botsText.avatarColorGroup}
          className="mt-2.5 flex justify-between border-t border-border-subtle pt-2.5"
        >
          {BOT_AVATAR_COLORS.map((color) => {
            const selected = resolved.kind === "preset" && activePreset.color === color;
            const label = colorLabel(color);
            return (
              <button
                key={color}
                type="button"
                aria-label={label}
                title={label}
                aria-pressed={selected}
                onClick={() => onChange(formatBotAvatarPreset({ mascot: activePreset.mascot, color }))}
                className={cn(
                  "inline-flex size-7 items-center justify-center rounded-full transition-shadow focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
                  selected && "ring-[1.5px] ring-inset ring-foreground",
                )}
              >
                <span className="size-5 rounded-full" data-bot-avatar-bg={color} />
              </button>
            );
          })}
        </div>
      </PopoverContent>
    </Popover>
  );
}
