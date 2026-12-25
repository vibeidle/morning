import { MkAvatarElementImpl } from "./elements/mk-avatar";
import { MkComposerElementImpl } from "./elements/mk-composer";
import { MkDrawerElementImpl } from "./elements/mk-drawer";
import { MkIconElementImpl } from "./elements/mk-icon";
import { MkLightboxElementImpl } from "./elements/mk-lightbox";
import { MkMarkdownElementImpl } from "./elements/mk-markdown";
import { MkMediaElementImpl } from "./elements/mk-media";
import { MkMenuElementImpl } from "./elements/mk-menu";
import { MkPopoverElementImpl } from "./elements/mk-popover";
import { MkScrollViewElementImpl } from "./elements/mk-scroll-view";
import { MkSplitPaneElementImpl } from "./elements/mk-split-pane";
import { MkTimeElementImpl } from "./elements/mk-time";

type OwnKey<T> = Exclude<keyof T, keyof HTMLElement>;
type DeclaredOwnMethods<T> = {
  [K in OwnKey<T>]: T[K] extends (...args: never[]) => unknown ? K : never;
}[OwnKey<T>];
type DeclaredOwnProps<T> = Exclude<OwnKey<T>, DeclaredOwnMethods<T>>;

type IfEquals<X, Y, A = X, B = never> =
  (<T>() => T extends X ? 1 : 2) extends (<T>() => T extends Y ? 1 : 2) ? A : B;
type DeclaredOwnReadonlyProps<T> = {
  [K in DeclaredOwnProps<T>]: IfEquals<Pick<T, K>, { -readonly [Q in K]: T[Q] }, never, K>;
}[DeclaredOwnProps<T>];
type DeclaredOwnWritableProps<T> = Exclude<DeclaredOwnProps<T>, DeclaredOwnReadonlyProps<T>>;

type AssertExact<A, B> = [A] extends [B] ? ([B] extends [A] ? true : never) : never;

const MK_AVATAR_PROPS = ["src", "name", "seed", "size", "shape"] as const;
const MK_AVATAR_READONLY_PROPS = [] as const;
const MK_AVATAR_METHODS = [] as const;
const MK_COMPOSER_PROPS = [
  "value",
  "placeholder",
  "disabled",
  "submitting",
  "attachments",
  "accept",
  "multiple",
  "acceptDraftInsert",
  "acceptDrops",
  "maxRows",
  "submitLabel",
] as const;
const MK_COMPOSER_READONLY_PROPS = ["uploading", "readyFiles", "canSubmit"] as const;
const MK_COMPOSER_METHODS = ["reset", "insertText", "openFilePicker", "addFiles", "clearAttachments"] as const;
const MK_DRAWER_PROPS = ["open", "side", "size", "label", "dismissOnBackdrop", "dismissOnEscape", "modal"] as const;
const MK_DRAWER_READONLY_PROPS = [] as const;
const MK_DRAWER_METHODS = ["show", "close", "toggle"] as const;
const MK_ICON_PROPS = ["name", "size", "strokeWidth", "label", "icon"] as const;
const MK_ICON_READONLY_PROPS = [] as const;
const MK_ICON_METHODS = [] as const;
const MK_LIGHTBOX_PROPS = ["open", "src", "kind", "alt", "poster", "items", "index"] as const;
const MK_LIGHTBOX_READONLY_PROPS = ["zoom"] as const;
const MK_LIGHTBOX_METHODS = ["show", "close", "next", "prev", "zoomIn", "zoomOut", "resetZoom", "pause"] as const;
const MK_MARKDOWN_PROPS = ["content", "mode", "defaultMediaKind", "mediaItems"] as const;
const MK_MARKDOWN_READONLY_PROPS = ["loadState"] as const;
const MK_MARKDOWN_METHODS = [] as const;
const MK_MEDIA_PROPS = [
  "src",
  "kind",
  "name",
  "mimeType",
  "size",
  "width",
  "height",
  "durationMs",
  "poster",
  "compact",
  "noLightbox",
  "media",
] as const;
const MK_MEDIA_READONLY_PROPS = ["loadState"] as const;
const MK_MEDIA_METHODS = ["retry", "openPreview", "pause"] as const;
const MK_MENU_PROPS = ["open", "side", "align", "offset", "actionPlacement", "items", "actionPayload", "contextRevision"] as const;
const MK_MENU_READONLY_PROPS = [] as const;
const MK_MENU_METHODS = ["show", "openAt", "close"] as const;
const MK_POPOVER_PROPS = [
  "open",
  "side",
  "align",
  "offset",
  "dismissOnOutside",
  "dismissOnEscape",
  "returnFocus",
  "matchAnchorWidth",
  "anchor",
] as const;
const MK_POPOVER_READONLY_PROPS = [] as const;
const MK_POPOVER_METHODS = ["show", "hide", "toggle", "reposition"] as const;
const MK_SCROLL_VIEW_PROPS = ["anchor", "preloadMargin", "stickThreshold", "atEnd", "highlightDuration"] as const;
const MK_SCROLL_VIEW_READONLY_PROPS = ["stuckToEnd", "detached"] as const;
const MK_SCROLL_VIEW_METHODS = ["scrollToKey", "scrollToStart", "scrollToEnd"] as const;
const MK_SPLIT_PANE_PROPS = [
  "sidebarWidth",
  "minSidebarWidth",
  "maxSidebarWidth",
  "asideWidth",
  "resizable",
  "sidebarOpen",
  "asideOpen",
  "dockBreakpoint",
  "syncSubnav",
] as const;
const MK_SPLIT_PANE_READONLY_PROPS = [] as const;
const MK_SPLIT_PANE_METHODS = ["setSidebarOpen", "setAsideOpen", "resetSidebarWidth"] as const;
const MK_TIME_PROPS = ["value", "mode", "seconds", "locale"] as const;
const MK_TIME_READONLY_PROPS = [] as const;
const MK_TIME_METHODS = [] as const;

const _assertAvatarPropParity: AssertExact<(typeof MK_AVATAR_PROPS)[number], DeclaredOwnWritableProps<MkAvatarElement>> = true;
const _assertAvatarReadonlyParity: AssertExact<(typeof MK_AVATAR_READONLY_PROPS)[number], DeclaredOwnReadonlyProps<MkAvatarElement>> = true;
const _assertAvatarMethodParity: AssertExact<(typeof MK_AVATAR_METHODS)[number], DeclaredOwnMethods<MkAvatarElement>> = true;
const _assertComposerPropParity: AssertExact<(typeof MK_COMPOSER_PROPS)[number], DeclaredOwnWritableProps<MkComposerElement>> = true;
const _assertComposerReadonlyParity: AssertExact<(typeof MK_COMPOSER_READONLY_PROPS)[number], DeclaredOwnReadonlyProps<MkComposerElement>> = true;
const _assertComposerMethodParity: AssertExact<(typeof MK_COMPOSER_METHODS)[number], DeclaredOwnMethods<MkComposerElement>> = true;
const _assertDrawerPropParity: AssertExact<(typeof MK_DRAWER_PROPS)[number], DeclaredOwnWritableProps<MkDrawerElement>> = true;
const _assertDrawerReadonlyParity: AssertExact<(typeof MK_DRAWER_READONLY_PROPS)[number], DeclaredOwnReadonlyProps<MkDrawerElement>> = true;
const _assertDrawerMethodParity: AssertExact<(typeof MK_DRAWER_METHODS)[number], DeclaredOwnMethods<MkDrawerElement>> = true;
const _assertIconPropParity: AssertExact<(typeof MK_ICON_PROPS)[number], DeclaredOwnWritableProps<MkIconElement>> = true;
const _assertIconReadonlyParity: AssertExact<(typeof MK_ICON_READONLY_PROPS)[number], DeclaredOwnReadonlyProps<MkIconElement>> = true;
const _assertIconMethodParity: AssertExact<(typeof MK_ICON_METHODS)[number], DeclaredOwnMethods<MkIconElement>> = true;
const _assertLightboxPropParity: AssertExact<(typeof MK_LIGHTBOX_PROPS)[number], DeclaredOwnWritableProps<MkLightboxElement>> = true;
const _assertLightboxReadonlyParity: AssertExact<(typeof MK_LIGHTBOX_READONLY_PROPS)[number], DeclaredOwnReadonlyProps<MkLightboxElement>> = true;
const _assertLightboxMethodParity: AssertExact<(typeof MK_LIGHTBOX_METHODS)[number], DeclaredOwnMethods<MkLightboxElement>> = true;
const _assertMarkdownPropParity: AssertExact<(typeof MK_MARKDOWN_PROPS)[number], DeclaredOwnWritableProps<MkMarkdownElement>> = true;
const _assertMarkdownReadonlyParity: AssertExact<(typeof MK_MARKDOWN_READONLY_PROPS)[number], DeclaredOwnReadonlyProps<MkMarkdownElement>> = true;
const _assertMarkdownMethodParity: AssertExact<(typeof MK_MARKDOWN_METHODS)[number], DeclaredOwnMethods<MkMarkdownElement>> = true;
const _assertMediaPropParity: AssertExact<(typeof MK_MEDIA_PROPS)[number], DeclaredOwnWritableProps<MkMediaElement>> = true;
const _assertMediaReadonlyParity: AssertExact<(typeof MK_MEDIA_READONLY_PROPS)[number], DeclaredOwnReadonlyProps<MkMediaElement>> = true;
const _assertMediaMethodParity: AssertExact<(typeof MK_MEDIA_METHODS)[number], DeclaredOwnMethods<MkMediaElement>> = true;
const _assertMenuPropParity: AssertExact<(typeof MK_MENU_PROPS)[number], DeclaredOwnWritableProps<MkMenuElement>> = true;
const _assertMenuReadonlyParity: AssertExact<(typeof MK_MENU_READONLY_PROPS)[number], DeclaredOwnReadonlyProps<MkMenuElement>> = true;
const _assertMenuMethodParity: AssertExact<(typeof MK_MENU_METHODS)[number], DeclaredOwnMethods<MkMenuElement>> = true;
const _assertPopoverPropParity: AssertExact<(typeof MK_POPOVER_PROPS)[number], DeclaredOwnWritableProps<MkPopoverElement>> = true;
const _assertPopoverReadonlyParity: AssertExact<(typeof MK_POPOVER_READONLY_PROPS)[number], DeclaredOwnReadonlyProps<MkPopoverElement>> = true;
const _assertPopoverMethodParity: AssertExact<(typeof MK_POPOVER_METHODS)[number], DeclaredOwnMethods<MkPopoverElement>> = true;
const _assertScrollViewPropParity: AssertExact<(typeof MK_SCROLL_VIEW_PROPS)[number], DeclaredOwnWritableProps<MkScrollViewElement>> = true;
const _assertScrollViewReadonlyParity: AssertExact<(typeof MK_SCROLL_VIEW_READONLY_PROPS)[number], DeclaredOwnReadonlyProps<MkScrollViewElement>> = true;
const _assertScrollViewMethodParity: AssertExact<(typeof MK_SCROLL_VIEW_METHODS)[number], DeclaredOwnMethods<MkScrollViewElement>> = true;
const _assertSplitPanePropParity: AssertExact<(typeof MK_SPLIT_PANE_PROPS)[number], DeclaredOwnWritableProps<MkSplitPaneElement>> = true;
const _assertSplitPaneReadonlyParity: AssertExact<(typeof MK_SPLIT_PANE_READONLY_PROPS)[number], DeclaredOwnReadonlyProps<MkSplitPaneElement>> = true;
const _assertSplitPaneMethodParity: AssertExact<(typeof MK_SPLIT_PANE_METHODS)[number], DeclaredOwnMethods<MkSplitPaneElement>> = true;
const _assertTimePropParity: AssertExact<(typeof MK_TIME_PROPS)[number], DeclaredOwnWritableProps<MkTimeElement>> = true;
const _assertTimeReadonlyParity: AssertExact<(typeof MK_TIME_READONLY_PROPS)[number], DeclaredOwnReadonlyProps<MkTimeElement>> = true;
const _assertTimeMethodParity: AssertExact<(typeof MK_TIME_METHODS)[number], DeclaredOwnMethods<MkTimeElement>> = true;

/** Compile-time and runtime contract descriptor mapping a Tier-1 tag to its constructor, properties, and methods. */
export interface KitElementContract<Tag extends MorningKitTagName> {
  readonly tag: Tag;
  readonly ctor: CustomElementConstructor;
  readonly jsProps: readonly DeclaredOwnWritableProps<HTMLElementTagNameMap[Tag]>[];
  readonly jsReadonlyProps: readonly DeclaredOwnReadonlyProps<HTMLElementTagNameMap[Tag]>[];
  readonly jsMethods: readonly DeclaredOwnMethods<HTMLElementTagNameMap[Tag]>[];
}

/** Runtime parity descriptors verifying every declared morning.d.ts property and method exists on its element prototype. */
export const KIT_ELEMENT_CONTRACTS: readonly [
  KitElementContract<"mk-avatar">,
  KitElementContract<"mk-composer">,
  KitElementContract<"mk-drawer">,
  KitElementContract<"mk-icon">,
  KitElementContract<"mk-lightbox">,
  KitElementContract<"mk-markdown">,
  KitElementContract<"mk-media">,
  KitElementContract<"mk-menu">,
  KitElementContract<"mk-popover">,
  KitElementContract<"mk-scroll-view">,
  KitElementContract<"mk-split-pane">,
  KitElementContract<"mk-time">,
] = Object.freeze([
  Object.freeze({ tag: "mk-avatar", ctor: MkAvatarElementImpl, jsProps: MK_AVATAR_PROPS, jsReadonlyProps: MK_AVATAR_READONLY_PROPS, jsMethods: MK_AVATAR_METHODS }),
  Object.freeze({ tag: "mk-composer", ctor: MkComposerElementImpl, jsProps: MK_COMPOSER_PROPS, jsReadonlyProps: MK_COMPOSER_READONLY_PROPS, jsMethods: MK_COMPOSER_METHODS }),
  Object.freeze({ tag: "mk-drawer", ctor: MkDrawerElementImpl, jsProps: MK_DRAWER_PROPS, jsReadonlyProps: MK_DRAWER_READONLY_PROPS, jsMethods: MK_DRAWER_METHODS }),
  Object.freeze({ tag: "mk-icon", ctor: MkIconElementImpl, jsProps: MK_ICON_PROPS, jsReadonlyProps: MK_ICON_READONLY_PROPS, jsMethods: MK_ICON_METHODS }),
  Object.freeze({ tag: "mk-lightbox", ctor: MkLightboxElementImpl, jsProps: MK_LIGHTBOX_PROPS, jsReadonlyProps: MK_LIGHTBOX_READONLY_PROPS, jsMethods: MK_LIGHTBOX_METHODS }),
  Object.freeze({ tag: "mk-markdown", ctor: MkMarkdownElementImpl, jsProps: MK_MARKDOWN_PROPS, jsReadonlyProps: MK_MARKDOWN_READONLY_PROPS, jsMethods: MK_MARKDOWN_METHODS }),
  Object.freeze({ tag: "mk-media", ctor: MkMediaElementImpl, jsProps: MK_MEDIA_PROPS, jsReadonlyProps: MK_MEDIA_READONLY_PROPS, jsMethods: MK_MEDIA_METHODS }),
  Object.freeze({ tag: "mk-menu", ctor: MkMenuElementImpl, jsProps: MK_MENU_PROPS, jsReadonlyProps: MK_MENU_READONLY_PROPS, jsMethods: MK_MENU_METHODS }),
  Object.freeze({ tag: "mk-popover", ctor: MkPopoverElementImpl, jsProps: MK_POPOVER_PROPS, jsReadonlyProps: MK_POPOVER_READONLY_PROPS, jsMethods: MK_POPOVER_METHODS }),
  Object.freeze({ tag: "mk-scroll-view", ctor: MkScrollViewElementImpl, jsProps: MK_SCROLL_VIEW_PROPS, jsReadonlyProps: MK_SCROLL_VIEW_READONLY_PROPS, jsMethods: MK_SCROLL_VIEW_METHODS }),
  Object.freeze({ tag: "mk-split-pane", ctor: MkSplitPaneElementImpl, jsProps: MK_SPLIT_PANE_PROPS, jsReadonlyProps: MK_SPLIT_PANE_READONLY_PROPS, jsMethods: MK_SPLIT_PANE_METHODS }),
  Object.freeze({ tag: "mk-time", ctor: MkTimeElementImpl, jsProps: MK_TIME_PROPS, jsReadonlyProps: MK_TIME_READONLY_PROPS, jsMethods: MK_TIME_METHODS }),
] as const);

void [
  _assertAvatarPropParity,
  _assertAvatarReadonlyParity,
  _assertAvatarMethodParity,
  _assertComposerPropParity,
  _assertComposerReadonlyParity,
  _assertComposerMethodParity,
  _assertDrawerPropParity,
  _assertDrawerReadonlyParity,
  _assertDrawerMethodParity,
  _assertIconPropParity,
  _assertIconReadonlyParity,
  _assertIconMethodParity,
  _assertLightboxPropParity,
  _assertLightboxReadonlyParity,
  _assertLightboxMethodParity,
  _assertMarkdownPropParity,
  _assertMarkdownReadonlyParity,
  _assertMarkdownMethodParity,
  _assertMediaPropParity,
  _assertMediaReadonlyParity,
  _assertMediaMethodParity,
  _assertMenuPropParity,
  _assertMenuReadonlyParity,
  _assertMenuMethodParity,
  _assertPopoverPropParity,
  _assertPopoverReadonlyParity,
  _assertPopoverMethodParity,
  _assertScrollViewPropParity,
  _assertScrollViewReadonlyParity,
  _assertScrollViewMethodParity,
  _assertSplitPanePropParity,
  _assertSplitPaneReadonlyParity,
  _assertSplitPaneMethodParity,
  _assertTimePropParity,
  _assertTimeReadonlyParity,
  _assertTimeMethodParity,
];
