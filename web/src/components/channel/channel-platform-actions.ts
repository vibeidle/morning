import { Activity, Info, Wrench } from "lucide-react";
import type { Action } from "@/components/layout/page";
import { channelsText } from "@/locales/channels";

export type ChannelPlatformPage = "info" | "tools";

/**
 * channelPlatformActions builds the bottom platform group for a Channel page's ⋯ overflow menu.
 * The Events Hub link is admin-only and deep-links to /events?channelID=<id>.
 */
export function channelPlatformActions(
  channelID: string,
  current?: ChannelPlatformPage,
  options?: { isAdmin?: boolean },
): Action[] {
  const actions: Action[] = [
    {
      label: channelsText.channelInfo,
      icon: Info,
      link: { to: "/channels/$channelID/info", params: { channelID } },
      disabled: current === "info",
      separatorBefore: true,
    },
    {
      label: channelsText.tools,
      icon: Wrench,
      link: { to: "/channels/$channelID/tools", params: { channelID } },
      disabled: current === "tools",
    },
  ];
  if (options?.isAdmin !== false) {
    actions.push({
      label: channelsText.events,
      icon: Activity,
      link: { to: "/events", search: { channelID } },
    });
  }
  return actions;
}
