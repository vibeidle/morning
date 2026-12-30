import { createContext, useContext } from "react";

export type LightboxMediaItem = {
  kind: "image" | "video";
  src: string;
  poster?: string;
  alt: string;
  name?: string;
  width?: number;
  height?: number;
  spoiler?: boolean;
  messageID?: string;
  messageTime?: string;
};

export type OpenLightboxOptions = {
  onJumpToMessage?: (messageID: string, time?: string) => void;
  onClose?: () => void;
};

export type ConversationLightboxController = {
  openLightbox: (items: LightboxMediaItem[], startIndex?: number, options?: OpenLightboxOptions) => void;
  closeLightbox: () => void;
};

/**
 * ConversationLightboxContext lets nested conversation components open a single top-level
 * MediaLightbox without mounting duplicate overlays or nesting dialogs.
 */
export const ConversationLightboxContext = createContext<ConversationLightboxController | null>(null);

/** Read the host lightbox controller when rendered inside Conversation, or null outside. */
export function useConversationLightbox(): ConversationLightboxController | null {
  return useContext(ConversationLightboxContext);
}
