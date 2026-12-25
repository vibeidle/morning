// @vitest-environment jsdom
import { h as preactH, render as preactRender } from "preact";
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";
import "./index";

declare module "react" {
  namespace JSX {
    interface IntrinsicElements {
      "mk-avatar": DetailedHTMLProps<HTMLAttributes<MkAvatarElement>, MkAvatarElement> & {
        src?: string;
        name?: string;
        seed?: string;
        size?: number | string;
        shape?: MkAvatarShape;
        "onmk-error"?: (event: CustomEvent<MkAvatarErrorDetail>) => void;
      };
      "mk-composer": DetailedHTMLProps<HTMLAttributes<MkComposerElement>, MkComposerElement> & {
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
        "onmk-submit"?: (event: CustomEvent<MkComposerSubmitDetail>) => void;
        "onmk-escape"?: (event: CustomEvent<Record<string, never>>) => void;
        "onmk-attachments-change"?: (event: CustomEvent<MkComposerAttachmentsChangeDetail>) => void;
        "onmk-files-selected"?: (event: CustomEvent<MkComposerFilesSelectedDetail>) => void;
      };
      "mk-icon": DetailedHTMLProps<HTMLAttributes<MkIconElement>, MkIconElement> & {
        name?: string;
        size?: number | string;
        "stroke-width"?: number | string;
        strokeWidth?: number | string;
        label?: string;
        icon?: MorningPluginIcon;
      };
      "mk-markdown": DetailedHTMLProps<HTMLAttributes<MkMarkdownElement>, MkMarkdownElement> & {
        content?: string;
        mode?: MkMarkdownMode;
        "default-media-kind"?: string;
        defaultMediaKind?: string;
        mediaItems?: readonly MkMediaItem[];
        "onmk-link-click"?: (event: CustomEvent<MkLinkClickDetail>) => void;
      };
      "mk-media": DetailedHTMLProps<HTMLAttributes<MkMediaElement>, MkMediaElement> & {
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
        "onmk-error"?: (event: CustomEvent<MkMediaErrorDetail>) => void;
        "onmk-save"?: (event: CustomEvent<MkMediaSaveDetail>) => void;
      };
      "mk-menu": DetailedHTMLProps<HTMLAttributes<MkMenuElement>, MkMenuElement> & {
        open?: boolean;
        side?: MkOverlaySide;
        align?: MkOverlayAlign;
        offset?: number | string;
        "action-placement"?: string;
        actionPlacement?: string;
        items?: readonly MkMenuItem[];
        actionPayload?: MkMenuActionPayload;
        "onmk-select"?: (event: CustomEvent<MkMenuSelectDetail>) => void;
        "onmk-open-change"?: (event: CustomEvent<MkMenuOpenChangeDetail>) => void;
      };
      "mk-popover": DetailedHTMLProps<HTMLAttributes<MkPopoverElement>, MkPopoverElement> & {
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
      };
      "mk-scroll-view": DetailedHTMLProps<HTMLAttributes<MkScrollViewElement>, MkScrollViewElement> & {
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
      };
      "mk-split-pane": DetailedHTMLProps<HTMLAttributes<MkSplitPaneElement>, MkSplitPaneElement> & {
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
      };
      "mk-time": DetailedHTMLProps<HTMLAttributes<MkTimeElement>, MkTimeElement> & {
        value?: string | number;
        mode?: MkTimeMode;
        seconds?: boolean;
        locale?: string;
      };
    }
  }
}

let root: Root | null = null;
let host: HTMLDivElement | null = null;

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

afterEach(() => {
  if (root) {
    act(() => {
      root?.unmount();
    });
    root = null;
  }
  host?.remove();
  host = null;
});

describe("morning-kit React 19 createRoot interop (all 10 elements)", () => {
  it("passes object/array props, coerces numeric strings, and binds lowercase hyphenated onmk-* events", () => {
    const onLinkClick = vi.fn((e: CustomEvent<MkLinkClickDetail>) => e.preventDefault());
    const onMediaSave = vi.fn((e: CustomEvent<MkMediaSaveDetail>) => e.preventDefault());
    const onAvatarError = vi.fn();
    const onSidebarChange = vi.fn();
    const onAsideChange = vi.fn();
    const onResize = vi.fn();
    const onStickChange = vi.fn();

    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);

    const mediaItem: MkMediaItem = {
      url: "https://cdn.example.com/archive.zip",
      name: "archive.zip",
      size: 4096,
    };

    act(() => {
      root?.render(
        <mk-split-pane
          id="r-split"
          sidebarWidth="240px"
          minSidebarWidth="180"
          maxSidebarWidth="360"
          resizable
          sidebarOpen={true}
          asideOpen={false}
          dockBreakpoint="960"
          onmk-sidebar-change={onSidebarChange}
          onmk-aside-change={onAsideChange}
          onmk-resize={onResize}
        >
          <div slot="sidebar">Nav</div>
          <mk-scroll-view
            id="r-scroll"
            anchor="bottom"
            preloadMargin="600"
            stickThreshold="60"
            atEnd={true}
            onmk-stick-change={onStickChange}
          >
            <mk-icon id="r-icon" name="search" size="20" strokeWidth="2.5" icon={{ path: "M2 2h20v20H2z", mode: "stroke" }} />
            <mk-time id="r-time" value="2026-12-06T12:00:00Z" mode="date" locale="en" />
            <mk-markdown
              id="r-md"
              content="[Visit](https://example.com/docs)"
              mode="im"
              mediaItems={[mediaItem]}
              onmk-link-click={onLinkClick}
            />
            <mk-media
              id="r-media"
              media={mediaItem}
              width="320"
              height="180"
              onmk-save={onMediaSave}
            />
            <mk-avatar
              id="r-avatar"
              name="React User"
              src="https://cdn.example.com/avatar.png"
              size="44"
              shape="rounded"
              onmk-error={onAvatarError}
            />
          </mk-scroll-view>
        </mk-split-pane>,
      );
    });

    const iconEl = host.querySelector("#r-icon") as MkIconElement;
    expect(iconEl.getAttribute("icon")).toBeNull();
    expect(iconEl.shadowRoot?.querySelector('svg[part="svg"]')?.getAttribute("width")).toBe("20");

    const timeEl = host.querySelector("#r-time") as MkTimeElement;
    expect(timeEl.shadowRoot?.querySelector('time[part="time"]')?.textContent).toBe("2026-12-06");

    const mdEl = host.querySelector("#r-md") as MkMarkdownElement;
    expect(mdEl.getAttribute("mediaItems")).toBeNull();
    expect(mdEl.mediaItems).toEqual([mediaItem]);
    (mdEl.querySelector("a") as HTMLAnchorElement).click();
    expect(onLinkClick).toHaveBeenCalledTimes(1);
    expect(onLinkClick.mock.calls[0][0].detail).toEqual({
      href: "https://example.com/docs",
      text: "Visit",
      kind: "external",
    });

    const mediaEl = host.querySelector("#r-media") as MkMediaElement;
    expect(mediaEl.getAttribute("media")).toBeNull();
    expect(mediaEl.width).toBe(320);
    expect(mediaEl.height).toBe(180);
    (mediaEl.shadowRoot?.querySelector('a[part="file-card"]') as HTMLAnchorElement).click();
    expect(onMediaSave).toHaveBeenCalledTimes(1);
    expect(onMediaSave.mock.calls[0][0].detail).toEqual({
      src: "https://cdn.example.com/archive.zip",
      name: "archive.zip",
    });

    const avatarEl = host.querySelector("#r-avatar") as MkAvatarElement;
    expect(avatarEl.size).toBe(44);
    const avatarImg = avatarEl.shadowRoot?.querySelector('img[part="image"]') as HTMLImageElement;
    avatarImg.dispatchEvent(new Event("error"));
    expect(onAvatarError).toHaveBeenCalledTimes(1);
    expect(onAvatarError.mock.calls[0][0].detail).toEqual({ src: "https://cdn.example.com/avatar.png" });

    const splitEl = host.querySelector("#r-split") as MkSplitPaneElement;
    expect(splitEl.minSidebarWidth).toBe(180);
    expect(splitEl.maxSidebarWidth).toBe(360);
    splitEl.setSidebarOpen(false);
    splitEl.setAsideOpen(true);
    splitEl.resetSidebarWidth();
    expect(onSidebarChange).toHaveBeenCalledTimes(1);
    expect(onAsideChange).toHaveBeenCalledTimes(1);
    expect(onResize).toHaveBeenCalledTimes(1);

    const scrollEl = host.querySelector("#r-scroll") as MkScrollViewElement;
    expect(scrollEl.preloadMargin).toBe(600);
    expect(scrollEl.stickThreshold).toBe(60);
    scrollEl.atEnd = false;
    expect(onStickChange).toHaveBeenCalledTimes(1);
  });

  it("K1-AC4 (React 19 JSX children): preserves row 40 viewport offset within < 1 px when prepending 50 rows", async () => {
    interface RowItem {
      id: string;
      height: number;
    }

    const initialRows: RowItem[] = Array.from({ length: 100 }, (_, i) => ({
      id: `m-${i}`,
      height: 36 + ((i * 19) % 73),
    }));
    let triggerPrepend: (() => void) | null = null;

    function Timeline() {
      const [rows, setRows] = useState<RowItem[]>(initialRows);
      triggerPrepend = () => {
        const older: RowItem[] = Array.from({ length: 50 }, (_, i) => ({
          id: `older-${i}`,
          height: 40 + ((i * 23) % 65),
        }));
        setRows((prev) => [...older, ...prev]);
      };
      return (
        <mk-scroll-view id="react-timeline" anchor="bottom">
          {rows.map((row) => (
            <div key={row.id} data-mk-key={row.id} data-h={row.height}>
              {row.id}
            </div>
          ))}
        </mk-scroll-view>
      );
    }

    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);

    act(() => {
      root?.render(<Timeline />);
    });

    const el = host.querySelector("#react-timeline") as MkScrollViewElement;
    const viewportHeight = 500;
    let scrollTopVal = 0;

    const getRowEls = (): HTMLElement[] => [...el.querySelectorAll<HTMLElement>("[data-mk-key]")];
    const heightOf = (row: Element): number => Number(row.getAttribute("data-h")) || 40;
    const totalHeight = (): number => getRowEls().reduce((sum, r) => sum + heightOf(r), 0);

    Object.defineProperty(el, "clientHeight", { configurable: true, get: () => viewportHeight });
    Object.defineProperty(el, "scrollHeight", { configurable: true, get: () => totalHeight() });
    Object.defineProperty(el, "scrollTop", {
      configurable: true,
      get: () => scrollTopVal,
      set: (v: number) => {
        const maxTop = Math.max(0, totalHeight() - viewportHeight);
        scrollTopVal = Math.max(0, Math.min(Number(v) || 0, maxTop));
      },
    });
    el.getBoundingClientRect = () =>
      ({ top: 0, bottom: viewportHeight, left: 0, right: 400, width: 400, height: viewportHeight, x: 0, y: 0, toJSON: () => ({}) });

    const patchRects = (): void => {
      for (const row of getRowEls()) {
        row.getBoundingClientRect = () => {
          let y = 0;
          for (const item of getRowEls()) {
            if (item === row) break;
            y += heightOf(item);
          }
          const h = heightOf(row);
          const top = y - scrollTopVal;
          return { top, bottom: top + h, left: 0, right: 400, width: 400, height: h, x: 0, y: top, toJSON: () => ({}) };
        };
      }
    };
    const mo = new MutationObserver(() => patchRects());
    mo.observe(el, { childList: true, subtree: true });
    patchRects();

    try {
      const row40 = el.querySelector('[data-mk-key="m-40"]') as HTMLElement;
      expect(el.scrollToKey("m-40", { align: "start" })).toBe(true);
      el.scrollTop += 20;
      el.dispatchEvent(new Event("scroll"));
      const offsetBefore = row40.getBoundingClientRect().top - el.getBoundingClientRect().top;

      await act(async () => {
        triggerPrepend?.();
        await Promise.resolve();
      });

      patchRects();
      const offsetAfter = row40.getBoundingClientRect().top - el.getBoundingClientRect().top;
      expect(el.children).toHaveLength(150);
      expect(Math.abs(offsetAfter - offsetBefore)).toBeLessThan(1);
    } finally {
      mo.disconnect();
    }
  });

  it("M4: sets default-true props to false via camelCase booleans and 'false' string attrs in both React 19 and Preact", () => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);

    act(() => {
      root?.render(
        <div>
          <mk-split-pane id="r-prop" sidebarOpen={false} syncSubnav={false}>
            <mk-scroll-view id="r-scroll-prop" atEnd={false} />
          </mk-split-pane>
          <mk-split-pane id="r-attr" sidebar-open="false" sync-subnav="false">
            <mk-scroll-view id="r-scroll-attr" at-end="false" />
          </mk-split-pane>
        </div>,
      );
    });

    const rProp = host.querySelector("#r-prop") as MkSplitPaneElement;
    const rScrollProp = host.querySelector("#r-scroll-prop") as MkScrollViewElement;
    const rAttr = host.querySelector("#r-attr") as MkSplitPaneElement;
    const rScrollAttr = host.querySelector("#r-scroll-attr") as MkScrollViewElement;
    expect(rProp.sidebarOpen).toBe(false);
    expect(rProp.syncSubnav).toBe(false);
    expect(rScrollProp.atEnd).toBe(false);
    expect(rAttr.sidebarOpen).toBe(false);
    expect(rAttr.syncSubnav).toBe(false);
    expect(rScrollAttr.atEnd).toBe(false);

    const preactHost = document.createElement("div");
    document.body.append(preactHost);
    try {
      preactRender(
        preactH(
          "div",
          null,
          preactH(
            "mk-split-pane",
            { id: "p-prop", sidebarOpen: false, syncSubnav: false },
            preactH("mk-scroll-view", { id: "p-scroll-prop", atEnd: false }),
          ),
          preactH(
            "mk-split-pane",
            { id: "p-attr", "sidebar-open": "false", "sync-subnav": "false" },
            preactH("mk-scroll-view", { id: "p-scroll-attr", "at-end": "false" }),
          ),
        ),
        preactHost,
      );
      const pProp = preactHost.querySelector("#p-prop") as MkSplitPaneElement;
      const pScrollProp = preactHost.querySelector("#p-scroll-prop") as MkScrollViewElement;
      const pAttr = preactHost.querySelector("#p-attr") as MkSplitPaneElement;
      const pScrollAttr = preactHost.querySelector("#p-scroll-attr") as MkScrollViewElement;
      expect(pProp.sidebarOpen).toBe(false);
      expect(pProp.syncSubnav).toBe(false);
      expect(pScrollProp.atEnd).toBe(false);
      expect(pAttr.sidebarOpen).toBe(false);
      expect(pAttr.syncSubnav).toBe(false);
      expect(pScrollAttr.atEnd).toBe(false);
    } finally {
      preactRender(null, preactHost);
      preactHost.remove();
    }
  });

  it("mounts K2 elements (<mk-composer>, <mk-menu>, <mk-popover>) in React 19 and Preact with object props, events, and default-true overrides", () => {
    const onSubmit = vi.fn();
    const onSelect = vi.fn();
    const onPopChange = vi.fn();

    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);

    const items: MkMenuItem[] = [{ id: "copy", label: "Copy", icon: "copy" }];
    const anchorRect: MkPopoverAnchorRect = { x: 20, y: 30, width: 80, height: 24 };

    act(() => {
      root?.render(
        <div>
          <mk-composer
            id="r-comp"
            value="hello react"
            attachments
            multiple={false}
            acceptDraftInsert={false}
            acceptDrops={false}
            maxRows="6"
            onmk-submit={onSubmit}
          />
          <mk-menu
            id="r-menu"
            items={items}
            actionPayload={{ sessionID: "s1", messageID: "m1" }}
            offset="8"
            onmk-select={onSelect}
          />
          <mk-popover
            id="r-pop"
            dismissOnOutside={false}
            dismissOnEscape={false}
            returnFocus={false}
            anchor={anchorRect}
            onmk-open-change={onPopChange}
          >
            <div>Popover content</div>
          </mk-popover>
        </div>,
      );
    });

    const rComp = host.querySelector("#r-comp") as MkComposerElement;
    expect(rComp.value).toBe("hello react");
    expect(rComp.multiple).toBe(false);
    expect(rComp.acceptDraftInsert).toBe(false);
    expect(rComp.acceptDrops).toBe(false);
    expect(rComp.maxRows).toBe(6);
    const rTa = rComp.shadowRoot!.querySelector('textarea[part="textarea"]') as HTMLTextAreaElement;
    rTa.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    expect(onSubmit).toHaveBeenCalledTimes(1);
    expect(onSubmit.mock.calls[0][0].detail.text).toBe("hello react");

    const rMenu = host.querySelector("#r-menu") as MkMenuElement;
    expect(rMenu.getAttribute("items")).toBeNull();
    expect(rMenu.items).toEqual(items);
    expect(rMenu.offset).toBe(8);
    rMenu.show();
    (rMenu.shadowRoot!.querySelector('[role="menuitem"]') as HTMLButtonElement).click();
    expect(onSelect).toHaveBeenCalledTimes(1);
    expect(onSelect.mock.calls[0][0].detail.id).toBe("copy");

    const rPop = host.querySelector("#r-pop") as MkPopoverElement;
    expect(rPop.getAttribute("anchor")).toBeNull();
    expect(rPop.dismissOnOutside).toBe(false);
    expect(rPop.dismissOnEscape).toBe(false);
    expect(rPop.returnFocus).toBe(false);
    rPop.show();
    expect(onPopChange).toHaveBeenCalledTimes(1);
    expect(onPopChange.mock.calls[0][0].detail).toEqual({ open: true, reason: "api" });

    const preactHost = document.createElement("div");
    document.body.append(preactHost);
    try {
      preactRender(
        preactH(
          "div",
          null,
          preactH("mk-composer", {
            id: "p-comp",
            value: "hello preact",
            attachments: true,
            multiple: false,
            acceptDraftInsert: false,
            acceptDrops: false,
          }),
          preactH("mk-menu", { id: "p-menu", items, actionPayload: { sessionID: "s2" } }),
          preactH("mk-popover", {
            id: "p-pop",
            dismissOnOutside: false,
            dismissOnEscape: false,
            returnFocus: false,
            anchor: anchorRect,
          }),
        ),
        preactHost,
      );
      const pComp = preactHost.querySelector("#p-comp") as MkComposerElement;
      const pMenu = preactHost.querySelector("#p-menu") as MkMenuElement;
      const pPop = preactHost.querySelector("#p-pop") as MkPopoverElement;
      expect(pComp.value).toBe("hello preact");
      expect(pComp.multiple).toBe(false);
      expect(pComp.acceptDraftInsert).toBe(false);
      expect(pComp.acceptDrops).toBe(false);
      expect(pMenu.items).toEqual(items);
      expect(pPop.dismissOnOutside).toBe(false);
      expect(pPop.dismissOnEscape).toBe(false);
      expect(pPop.returnFocus).toBe(false);
      expect(pPop.anchor).toEqual(anchorRect);
    } finally {
      preactRender(null, preactHost);
      preactHost.remove();
    }
  });
});
