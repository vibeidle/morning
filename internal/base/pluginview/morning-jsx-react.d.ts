// React 19 JSX IntrinsicElements declarations for morning-kit (<mk-*>) custom elements.

import type { DetailedHTMLProps, HTMLAttributes } from "react";

type MorningKitReactElement<E extends HTMLElement, Extra extends Record<string, unknown>> =
  DetailedHTMLProps<HTMLAttributes<E>, E> & Extra;

declare module "react" {
  namespace JSX {
    interface IntrinsicElements {
      "mk-avatar": MorningKitReactElement<
        MkAvatarElement,
        {
          src?: string;
          name?: string;
          seed?: string;
          size?: number | string;
          shape?: MkAvatarShape;
          "onmk-error"?: (event: CustomEvent<MkAvatarErrorDetail>) => void;
        }
      >;
      "mk-composer": MorningKitReactElement<
        MkComposerElement,
        {
          value?: string;
          placeholder?: string;
          disabled?: boolean;
          submitting?: boolean;
          attachments?: boolean;
          accept?: string;
          multiple?: boolean;
          "accept-draft-insert"?: "true" | "false";
          acceptDraftInsert?: boolean;
          "accept-drops"?: "true" | "false";
          acceptDrops?: boolean;
          "max-rows"?: number | string;
          maxRows?: number | string;
          "submit-label"?: string;
          submitLabel?: string;
          "onmk-input"?: (event: CustomEvent<MkComposerInputDetail>) => void;
          "onmk-keydown"?: (event: CustomEvent<MkComposerKeyDownDetail>) => void;
          "onmk-submit"?: (event: CustomEvent<MkComposerSubmitDetail>) => void;
          "onmk-escape"?: (event: CustomEvent<Record<string, never>>) => void;
          "onmk-attachments-change"?: (event: CustomEvent<MkComposerAttachmentsChangeDetail>) => void;
          "onmk-files-selected"?: (event: CustomEvent<MkComposerFilesSelectedDetail>) => void;
        }
      >;
      "mk-drawer": MorningKitReactElement<
        MkDrawerElement,
        {
          open?: boolean;
          side?: MkDrawerSide;
          size?: string;
          label?: string;
          "dismiss-on-backdrop"?: "true" | "false";
          dismissOnBackdrop?: boolean;
          "dismiss-on-escape"?: "true" | "false";
          dismissOnEscape?: boolean;
          modal?: boolean;
          "onmk-open-change"?: (event: CustomEvent<MkDrawerOpenChangeDetail>) => void;
        }
      >;
      "mk-icon": MorningKitReactElement<
        MkIconElement,
        {
          name?: string;
          size?: number | string;
          "stroke-width"?: number | string;
          strokeWidth?: number | string;
          label?: string;
          icon?: MorningPluginIcon;
        }
      >;
      "mk-lightbox": MorningKitReactElement<
        MkLightboxElement,
        {
          open?: boolean;
          src?: string;
          kind?: "image" | "video";
          alt?: string;
          poster?: string;
          index?: number | string;
          items?: readonly MkLightboxItem[];
          "onmk-open-change"?: (event: CustomEvent<MkLightboxOpenChangeDetail>) => void;
          "onmk-index-change"?: (event: CustomEvent<MkLightboxIndexChangeDetail>) => void;
          "onmk-download"?: (event: CustomEvent<MkLightboxDownloadDetail>) => void;
        }
      >;
      "mk-markdown": MorningKitReactElement<
        MkMarkdownElement,
        {
          content?: string;
          mode?: MkMarkdownMode;
          "default-media-kind"?: string;
          defaultMediaKind?: string;
          mediaItems?: readonly MkMediaItem[];
          "onmk-link-click"?: (event: CustomEvent<MkLinkClickDetail>) => void;
          "onmk-media-click"?: (event: CustomEvent<MkMediaClickDetail>) => void;
          "onmk-load-state"?: (event: CustomEvent<MkMediaLoadStateDetail>) => void;
        }
      >;
      "mk-media": MorningKitReactElement<
        MkMediaElement,
        {
          src?: string;
          kind?: MkMediaKind;
          name?: string;
          "mime-type"?: string;
          mimeType?: string;
          size?: number | string;
          width?: number | string;
          height?: number | string;
          "duration-ms"?: number | string;
          durationMs?: number | string;
          poster?: string;
          compact?: boolean;
          "no-lightbox"?: boolean;
          noLightbox?: boolean;
          media?: MkMediaItem;
          "onmk-load"?: (event: CustomEvent<MkMediaLoadDetail>) => void;
          "onmk-load-state"?: (event: CustomEvent<MkMediaLoadStateDetail>) => void;
          "onmk-media-click"?: (event: CustomEvent<MkMediaClickDetail>) => void;
          "onmk-error"?: (event: CustomEvent<MkMediaErrorDetail>) => void;
          "onmk-save"?: (event: CustomEvent<MkMediaSaveDetail>) => void;
        }
      >;
      "mk-menu": MorningKitReactElement<
        MkMenuElement,
        {
          open?: boolean;
          side?: MkOverlaySide;
          align?: MkOverlayAlign;
          offset?: number | string;
          "action-placement"?: string;
          actionPlacement?: string;
          "context-revision"?: number | string;
          contextRevision?: number;
          items?: readonly MkMenuItem[];
          actionPayload?: MkMenuActionPayload;
          "onmk-select"?: (event: CustomEvent<MkMenuSelectDetail>) => void;
          "onmk-open-change"?: (event: CustomEvent<MkMenuOpenChangeDetail>) => void;
        }
      >;
      "mk-popover": MorningKitReactElement<
        MkPopoverElement,
        {
          open?: boolean;
          side?: MkOverlaySide;
          align?: MkOverlayAlign;
          offset?: number | string;
          "dismiss-on-outside"?: "true" | "false";
          dismissOnOutside?: boolean;
          "dismiss-on-escape"?: "true" | "false";
          dismissOnEscape?: boolean;
          "return-focus"?: "true" | "false";
          returnFocus?: boolean;
          "match-anchor-width"?: boolean;
          matchAnchorWidth?: boolean;
          anchor?: MkPopoverAnchor;
          "onmk-open-change"?: (event: CustomEvent<MkPopoverOpenChangeDetail>) => void;
        }
      >;
      "mk-scroll-view": MorningKitReactElement<
        MkScrollViewElement,
        {
          anchor?: MkScrollAnchor;
          "preload-margin"?: number | string;
          preloadMargin?: number | string;
          "stick-threshold"?: number | string;
          stickThreshold?: number | string;
          "at-end"?: "true" | "false";
          atEnd?: boolean;
          "highlight-duration"?: number | string;
          highlightDuration?: number | string;
          "onmk-reach-start"?: (event: CustomEvent<MkReachStartDetail>) => void;
          "onmk-reach-end"?: (event: CustomEvent<MkReachEndDetail>) => void;
          "onmk-stick-change"?: (event: CustomEvent<MkStickChangeDetail>) => void;
        }
      >;
      "mk-split-pane": MorningKitReactElement<
        MkSplitPaneElement,
        {
          "sidebar-width"?: string;
          sidebarWidth?: string;
          "min-sidebar-width"?: number | string;
          minSidebarWidth?: number | string;
          "max-sidebar-width"?: number | string;
          maxSidebarWidth?: number | string;
          "aside-width"?: string;
          asideWidth?: string;
          resizable?: boolean;
          "sidebar-open"?: "true" | "false";
          sidebarOpen?: boolean;
          "aside-open"?: boolean;
          asideOpen?: boolean;
          "dock-breakpoint"?: number | string;
          dockBreakpoint?: number | string;
          "sync-subnav"?: "true" | "false";
          syncSubnav?: boolean;
          "onmk-sidebar-change"?: (event: CustomEvent<MkSidebarChangeDetail>) => void;
          "onmk-aside-change"?: (event: CustomEvent<MkAsideChangeDetail>) => void;
          "onmk-resize"?: (event: CustomEvent<MkResizeDetail>) => void;
        }
      >;
      "mk-time": MorningKitReactElement<
        MkTimeElement,
        {
          value?: string | number;
          mode?: MkTimeMode;
          seconds?: boolean;
          locale?: string;
        }
      >;
    }
  }
}
