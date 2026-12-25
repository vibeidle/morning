import { Info, X } from "lucide-react";
import { useEffect, useRef } from "react";
import { ContactProfile, GroupProfile } from "@/components/channel/directory-profiles";
import { CopyButton, TechInfo } from "@/components/common";
import { Button } from "@/components/ui/button";
import { Badge, KeyValue } from "@/components/ui/display";
import type { Channel, Session } from "@/lib/api";
import type { ChannelTraits } from "@/lib/channels";
import { sessionCwd, sessionTitle } from "@/lib/chat-history";
import { isLocalAgentChannelType } from "@/lib/local-agents";
import { formatRelative } from "@/lib/utils";
import { channelsText } from "@/locales/channels";
import { chatText } from "@/locales/chat";
import { useLocale } from "@/locales/runtime";

/** SessionDetailDrawer displays group, contact, local agent, or unattributed session metadata in a right overlay. */
export function SessionDetailDrawer({
  channel,
  sessionID,
  session,
  traits,
  isAdmin,
  open,
  onClose,
  onFilterSender,
}: {
  channel: Channel;
  sessionID: string;
  session?: Session;
  traits: ChannelTraits;
  isAdmin: boolean;
  open: boolean;
  onClose: () => void;
  onFilterSender: (contactID: string, displayName: string) => void;
}) {
  useLocale();
  const drawerRef = useRef<HTMLElement>(null);

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      const hasOverlay = Array.from(
        document.querySelectorAll('[data-state="open"][role="menu"], [role="alertdialog"], [role="dialog"]'),
      ).some((el) => el !== drawerRef.current);
      if (hasOverlay) return;
      event.preventDefault();
      onClose();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, onClose]);

  if (!open) return null;

  const groupID = session?.groupID;
  const contactID = !groupID ? session?.contactID : undefined;
  const localAgent = isLocalAgentChannelType(channel.type);
  const title = session ? sessionTitle(session) : sessionID;
  const cwd = sessionCwd(session);
  const backup = session?.backup;
  const backupSummary = backup
    ? `${backup.messageCount ?? 0} ${channelsText.messages} · ${backup.historyComplete ? chatText.backupComplete : chatText.backupInProgress}`
    : undefined;

  return (
    <>
      <div aria-hidden onClick={onClose} className="absolute inset-0 z-20 bg-scrim/40 lg:hidden" />
      <aside
        ref={drawerRef}
        role="dialog"
        aria-label={chatText.sessionDetails}
        className="absolute inset-y-0 right-0 z-30 flex w-80 max-w-full flex-col border-l bg-background shadow-peek"
      >
        <div className="flex h-11 shrink-0 items-center justify-between gap-2 border-b px-3">
          <div className="flex min-w-0 items-center gap-1.5">
            <Info className="size-4 shrink-0 text-muted-foreground" aria-hidden />
            <h2 className="truncate text-sm font-semibold text-foreground">{chatText.sessionDetails}</h2>
          </div>
          <Button type="button" variant="ghost" size="icon-sm" aria-label={chatText.closeDrawer} onClick={onClose}>
            <X className="size-4" aria-hidden />
          </Button>
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden p-3">
          {groupID ? (
            <GroupProfile
              channel={channel}
              groupID={groupID}
              fallbackName={title}
              canRefresh={Boolean(channel.online && (traits.hasGroupGet || channel.remote))}
              isAdmin={isAdmin}
              dense
              extraTechItems={[[chatText.sessionId, sessionID]]}
              onFilterSender={(memberContactID, displayName) => {
                onFilterSender(memberContactID, displayName);
                onClose();
              }}
            />
          ) : contactID ? (
            <ContactProfile
              channel={channel}
              contactID={contactID}
              fallbackName={title}
              canRefresh={Boolean(channel.online && (traits.hasContactGet || channel.remote))}
              isAdmin={isAdmin}
              dense
              extraTechItems={[[chatText.sessionId, sessionID]]}
            />
          ) : localAgent ? (
            <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-4">
              <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-1">
                <h3 className="text-sm font-semibold text-foreground break-words">{title}</h3>
                <div>
                  <Badge>{channel.type}</Badge>
                </div>
              </div>
              <KeyValue
                stacked
                items={[
                  [
                    chatText.workingDirectory,
                    cwd ? (
                      <div className="flex min-w-0 items-center gap-1">
                        <span className="min-w-0 truncate font-mono text-xs" title={cwd}>{cwd}</span>
                        <CopyButton value={cwd} label={chatText.copyWorkingDirectory} className="size-6 shrink-0" />
                      </div>
                    ) : undefined,
                  ],
                  [chatText.lastActivity, session?.lastMessageTime ? formatRelative(session.lastMessageTime) : undefined],
                  [chatText.backupProgress, backupSummary],
                ]}
              />
              <TechInfo stacked items={[[chatText.sessionId, sessionID]]} />
            </div>
          ) : (
            <div className="grid grid-cols-[minmax(0,1fr)] min-w-0 gap-4">
              <h3 className="text-sm font-semibold text-foreground break-words">{title}</h3>
              {session?.lastMessageTime && (
                <KeyValue stacked items={[[chatText.lastActivity, formatRelative(session.lastMessageTime)]]} />
              )}
              <TechInfo stacked items={[[chatText.sessionId, sessionID]]} />
            </div>
          )}
        </div>
      </aside>
    </>
  );
}
