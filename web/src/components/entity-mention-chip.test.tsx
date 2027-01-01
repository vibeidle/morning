import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { ApiError, client } from "@/lib/api";
import { RefsProvider, type LibraryRefs } from "@/lib/library-refs";
import { chooseLocale } from "@/locales/locale-state";
import { tableText as wt } from "@/locales/library";
import { EntityMentionChip } from "./entity-mention-chip";

const okJSON = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

beforeEach(() => {
  chooseLocale("en");
});

afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
});

describe("EntityMentionChip", () => {
  const aliceURI = "morning://channels/ch_1/contacts/u_alice";
  const sessURI = "morning://channels/ch_1/sessions/room%40group";
  const msgURI = "morning://channels/ch_1/sessions/room%40group/messages/m_1";

  const baseRefs: LibraryRefs = {
    identities: {
      [aliceURI]: {
        kind: "contact",
        name: "Alice Zhang",
        channelID: "ch_1",
        channelName: "Discord Work",
        sourceID: "u_alice",
        avatarURL: "https://cdn.example.com/alice.png",
      },
    },
    sessions: {
      [sessURI]: {
        channelID: "ch_1",
        sessionID: "room@group",
        name: "Engineering Room",
        channelName: "Discord Work",
      },
    },
    files: {
      node_doc1: { path: "/projects/Spec.md", kind: "document" },
      node_tbl1: { path: "/projects/Ledger.data", kind: "table" },
      node_dir1: { path: "/projects/Archive", kind: "directory" },
    },
    rows: {
      row_001abcdef: { tableID: "tbl_people", title: "Ada Lovelace" },
    },
  };

  it("renders avatar URL for identity, sends 0 detail requests before hover, and lazily fetches detail on hover", async () => {
    const user = userEvent.setup();
    const getSpy = vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path === "/api/v1/identities/detail") {
        return okJSON({
          identityURI: aliceURI,
          channelID: "ch_1",
          kind: "contact",
          sourceID: "u_alice",
          name: "Alice Zhang",
          note: "Lead architect for Q4 launch",
          refCount: 7,
          lastActivityAt: "2026-12-08T09:00:00Z",
        });
      }
      throw new Error(`Unexpected GET ${path}`);
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={cache}>
        <RefsProvider refs={baseRefs}>
          <EntityMentionChip kind="identity" id={aliceURI} follow />
        </RefsProvider>
      </QueryClientProvider>,
    );

    const link = screen.getByRole("link", { name: "Alice Zhang" });
    expect(link.getAttribute("href")).toBe(`/entities?uri=${encodeURIComponent(aliceURI)}`);
    const img = container.querySelector("img");
    expect(img?.getAttribute("src")).toBe("https://cdn.example.com/alice.png");
    expect(img?.getAttribute("src")).not.toContain("/api/v1/identities/avatar");

    fireEvent.error(img!);
    expect(container.querySelector("img")).toBeNull();

    expect(getSpy).not.toHaveBeenCalled();

    await user.hover(link);
    expect(await screen.findByText("Discord Work · u_alice")).toBeTruthy();
    await waitFor(() => expect(getSpy).toHaveBeenCalledWith(
      "/api/v1/identities/detail",
      expect.objectContaining({ params: { query: { uri: aliceURI } } }),
    ));
    expect(await screen.findByText("Lead architect for Q4 launch")).toBeTruthy();
    expect(screen.getByText("7 refs")).toBeTruthy();
    const profileLink = screen.getByRole("link", { name: "Open profile" });
    expect(profileLink.getAttribute("href")).toBe(`/entities?uri=${encodeURIComponent(aliceURI)}`);
  });

  it("maps media:// avatarURL to /files/ and falls back to detail.avatarURL in HoverCard when ref omits avatarURL", async () => {
    const user = userEvent.setup();
    const mediaURI = "morning://channels/ch_1/contacts/u_media";
    const fallbackURI = "morning://channels/ch_1/contacts/u_fallback";
    vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path === "/api/v1/identities/detail") {
        return okJSON({
          identityURI: fallbackURI,
          channelID: "ch_1",
          kind: "contact",
          sourceID: "u_fallback",
          name: "Fallback User",
          avatarURL: "https://cdn.example.invalid/fallback.png",
        });
      }
      throw new Error(`Unexpected GET ${path}`);
    });

    const refs: LibraryRefs = {
      identities: {
        [mediaURI]: {
          kind: "contact",
          name: "Media User",
          channelID: "ch_1",
          sourceID: "u_media",
          avatarURL: "media://file_01h455vb4pex5vsknk084sn02q.png",
        },
        [fallbackURI]: {
          kind: "contact",
          name: "Fallback User",
          channelID: "ch_1",
          sourceID: "u_fallback",
        },
      },
    };
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={cache}>
        <RefsProvider refs={refs}>
          <EntityMentionChip kind="identity" id={mediaURI} follow />
          <EntityMentionChip kind="identity" id={fallbackURI} follow />
        </RefsProvider>
      </QueryClientProvider>,
    );

    const imgs = container.querySelectorAll("img");
    expect(imgs).toHaveLength(1);
    expect(imgs[0].getAttribute("src")).toBe("/files/file_01h455vb4pex5vsknk084sn02q.png");

    await user.hover(screen.getByRole("link", { name: "Fallback User" }));
    await waitFor(() => {
      const hoverImgs = Array.from(document.querySelectorAll("img")).map(el => el.getAttribute("src"));
      expect(hoverImgs).toContain("https://cdn.example.invalid/fallback.png");
    });
  });

  it("silently falls back to base refs card when identity detail returns 403", async () => {
    const user = userEvent.setup();
    vi.spyOn(client, "GET").mockRejectedValue(new ApiError(403, "Forbidden"));

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EntityMentionChip kind="identity" id={aliceURI} refs={baseRefs} />
      </QueryClientProvider>,
    );

    await user.hover(screen.getByText("Alice Zhang"));
    expect(await screen.findByText("Discord Work · u_alice")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("renders file chips directly from refs.files.kind with zero readNode requests, and handles relation dedup and broken/redacted chips", () => {
    const getSpy = vi.spyOn(client, "GET");

    render(
      <RefsProvider refs={baseRefs}>
        <EntityMentionChip kind="file" id="node_doc1" follow />
        <EntityMentionChip kind="file" id="node_tbl1" follow />
        <EntityMentionChip kind="file" id="node_dir1" follow />
        <EntityMentionChip kind="relation" id="row_001abcdef" tableID="tbl_people" duplicate follow />
        <EntityMentionChip kind="relation" id="row_missing99" tableID="tbl_people" follow />
        <EntityMentionChip kind="identity" id="morning://redacted/0123456789abcdef" follow />
      </RefsProvider>,
    );

    expect(screen.getByRole("link", { name: "Spec" }).getAttribute("href")).toBe("/library?nodeID=node_doc1");
    expect(screen.getByRole("link", { name: "Ledger" }).getAttribute("href")).toBe("/library?nodeID=node_tbl1");
    expect(screen.getByRole("link", { name: "Archive" }).getAttribute("href")).toBe("/library?nodeID=node_dir1");
    expect(screen.getByRole("link", { name: "Ada Lovelace" }).getAttribute("href")).toBe("/library?nodeID=tbl_people&row=row_001abcdef");
    expect(screen.getByText("abcdef")).toBeTruthy();
    expect(screen.getAllByText(wt("ReferenceUnavailable"))).toHaveLength(2);
    expect(getSpy).not.toHaveBeenCalled();
  });

  it("resolves message chip session name from refs.sessions, opens EvidencePeek on click, and opens chat on Cmd/Ctrl+Click", async () => {
    const user = userEvent.setup();
    const openSpy = vi.spyOn(window, "open").mockImplementation(() => null);
    vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
        const target = {
          id: "m_1",
          channelID: "ch_1",
          sessionID: "room@group",
          senderName: "Alice",
          content: "Shipped Batch 1",
          time: "2026-12-08T10:00:00Z",
          type: "text",
          isSelf: false,
        };
        return okJSON({ target, items: [target] });
      }
      throw new Error(`Unexpected GET ${path}`);
    });

    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <EvidencePeekProvider>
          <EntityMentionChip kind="message" id={msgURI} refs={baseRefs} follow />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const btn = screen.getByRole("button", { name: "Engineering Room" });
    fireEvent.click(btn, { metaKey: true });
    expect(openSpy).toHaveBeenCalledWith(
      "/chat/ch_1/room%40group?message=m_1",
      "_blank",
      "noopener,noreferrer",
    );

    await user.click(btn);
    expect(await screen.findByText("Shipped Batch 1")).toBeTruthy();
  });

  it("splits query params in MentionLink under TanStack Router, opens message Cmd/Ctrl+Click via window.open without hijacking tab, and makes icons clickable", async () => {
    const openSpy = vi.spyOn(window, "open").mockImplementation(() => null);
    const onNavigate = vi.fn();
    vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
        const target = {
          id: "m_1",
          channelID: "ch_1",
          sessionID: "room@group",
          senderName: "Alice",
          content: "Icon click opened peek",
          time: "2026-12-08T10:00:00Z",
          type: "text",
          isSelf: false,
        };
        return okJSON({ target, items: [target] });
      }
      throw new Error(`Unexpected GET ${path}`);
    });

    const root = createRootRoute();
    const home = createRoute({
      getParentRoute: () => root,
      path: "/",
      component: () => (
        <RefsProvider refs={baseRefs}>
          <EvidencePeekProvider>
            <EntityMentionChip kind="file" id="node_doc1" follow />
            <EntityMentionChip kind="identity" id={aliceURI} follow />
            <EntityMentionChip kind="message" id={msgURI} follow />
            <EntityMentionChip kind="file" id="node_tbl1" follow onNavigate={onNavigate} />
          </EvidencePeekProvider>
        </RefsProvider>
      ),
    });
    const library = createRoute({
      getParentRoute: () => root,
      path: "/library",
      validateSearch: (s: Record<string, unknown>) => ({ nodeID: typeof s.nodeID === "string" ? s.nodeID : undefined }),
      component: function LibraryStub() {
        const search = library.useSearch() as { nodeID?: string };
        return <div data-testid="ws-node">{search.nodeID}</div>;
      },
    });
    const entitiesRoute = createRoute({
      getParentRoute: () => root,
      path: "/entities",
      validateSearch: (s: Record<string, unknown>) => ({ uri: typeof s.uri === "string" ? s.uri : undefined }),
      component: function EntitiesStub() {
        const search = entitiesRoute.useSearch() as { uri?: string };
        return <div data-testid="entity-uri">{search.uri}</div>;
      },
    });
    const router = createRouter({
      routeTree: root.addChildren([home, library, entitiesRoute]),
      history: createMemoryHistory({ initialEntries: ["/"] }),
    });
    const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cache}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    );

    const msgBtn = await screen.findByRole("button", { name: "Engineering Room" });
    fireEvent.click(msgBtn, { metaKey: true });
    expect(openSpy).toHaveBeenCalledWith(
      "/chat/ch_1/room%40group?message=m_1",
      "_blank",
      "noopener,noreferrer",
    );
    expect(router.state.location.pathname).toBe("/");

    const msgIcon = msgBtn.querySelector("svg");
    expect(msgIcon).not.toBeNull();
    fireEvent.click(msgIcon!);
    expect(await screen.findByText("Icon click opened peek")).toBeTruthy();

    const ledgerLink = screen.getByRole("link", { name: "Ledger" });
    const ledgerIcon = ledgerLink.querySelector("svg");
    expect(ledgerIcon).not.toBeNull();
    fireEvent.click(ledgerIcon!);
    expect(onNavigate).toHaveBeenCalledWith("/library?nodeID=node_tbl1");

    const specLink = screen.getByRole("link", { name: "Spec" });
    fireEvent.click(specLink);
    expect((await screen.findByTestId("ws-node")).textContent).toBe("node_doc1");
    expect(router.state.location.pathname).toBe("/library");
  });

  it("prefers live ref names for identity and session, filters invisible filler nicknames, and preserves custom labels for message/file/relation", () => {
    const fillerURI = "morning://channels/ch_1/contacts/u_filler";
    const refs: LibraryRefs = {
      ...baseRefs,
      identities: {
        ...baseRefs.identities,
        [fillerURI]: {
          kind: "contact",
          name: "\u3164\u3164\u3164",
          channelID: "ch_1",
          sourceID: "uid_filler_42",
        },
      },
    };

    render(
      <RefsProvider refs={refs}>
        <EntityMentionChip kind="identity" id={aliceURI} name="联系" follow />
        <EntityMentionChip kind="identity" id={fillerURI} name="   " follow />
        <EntityMentionChip kind="session" id={sessURI} name="Old Room Name" follow />
        <EntityMentionChip kind="message" id={msgURI} name="Evidence Quote" follow />
        <EntityMentionChip kind="file" id="node_doc1" name="Open Spec Doc" follow />
        <EntityMentionChip kind="relation" id="row_001abcdef" tableID="tbl_people" name="Jump to Row" follow />
      </RefsProvider>,
    );

    expect(screen.getByRole("link", { name: "Alice Zhang" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: "联系" })).toBeNull();
    expect(screen.getByRole("link", { name: "uid_filler_42" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "Engineering Room" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Old Room Name" })).toBeNull();
    expect(screen.getByRole("link", { name: "Evidence Quote" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "Open Spec Doc" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "Jump to Row" })).toBeTruthy();
  });

  it("Wave 2B MentionStates: keeps chip stable and displays online, offline, disabled, and removed statuses on hover", async () => {
    const user = userEvent.setup();
    const cases = [
      {
        uri: "morning://channels/ch_hub/contacts/u_online",
        name: "Chen Li",
        detail: {
          identityURI: "morning://channels/ch_hub/contacts/u_online",
          channelID: "ch_hub",
          kind: "contact",
          sourceID: "u_online",
          name: "Chen Li",
          channelRemote: true,
          originMorningName: "Team Hub",
          channelOnline: true,
        },
        expectedBadge: "Online",
      },
      {
        uri: "morning://channels/ch_nas/contacts/u_offline",
        name: "He Chuan",
        detail: {
          identityURI: "morning://channels/ch_nas/contacts/u_offline",
          channelID: "ch_nas",
          channelName: "NAS Discord",
          kind: "contact",
          sourceID: "u_offline",
          name: "He Chuan",
          channelRemote: true,
          originMorningName: "Office NAS",
          channelOnline: false,
          connectionState: "channel_offline",
          historyReadable: true,
        },
        expectedBadge: "Source offline",
        expectedDesc: "Channel offline; cached profile and owner-backed history are still readable.",
      },
      {
        uri: "morning://channels/ch_dis/contacts/u_dis",
        name: "Zhao Lin",
        detail: {
          identityURI: "morning://channels/ch_dis/contacts/u_dis",
          channelID: "ch_dis",
          channelName: "Old Support",
          kind: "contact",
          sourceID: "u_dis",
          name: "Zhao Lin",
          channelRemote: true,
          originMorningName: "Office NAS",
          channelOnline: false,
          orphaned: true,
          archiveReason: "channel_disabled",
        },
        expectedBadge: "Channel disabled",
      },
      {
        uri: "morning://channels/ch_rem/contacts/u_rem",
        name: "Wang Fang",
        detail: {
          identityURI: "morning://channels/ch_rem/contacts/u_rem",
          channelID: "ch_rem",
          channelName: "Removed Sales",
          kind: "contact",
          sourceID: "u_rem",
          name: "Wang Fang",
          channelRemote: true,
          originMorningName: "Team Hub",
          channelOnline: false,
          orphaned: true,
          archiveReason: "channel_removed",
        },
        expectedBadge: "Source channel removed",
      },
    ];

    for (const tc of cases) {
      cleanup();
      vi.spyOn(client, "GET").mockResolvedValueOnce(okJSON(tc.detail));
      const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const refs: LibraryRefs = {
        identities: {
          [tc.uri]: { kind: "contact", name: tc.name, channelID: tc.detail.channelID, channelName: "Support Discord", sourceID: tc.detail.sourceID },
        },
      };
      render(
        <QueryClientProvider client={cache}>
          <RefsProvider refs={refs}>
            <EntityMentionChip kind="identity" id={tc.uri} follow />
          </RefsProvider>
        </QueryClientProvider>,
      );
      const link = screen.getByRole("link", { name: tc.name });
      await user.hover(link);
      expect(await screen.findByText(tc.expectedBadge)).toBeTruthy();
      if ("expectedDesc" in tc && tc.expectedDesc) {
        expect(screen.getByText(tc.expectedDesc)).toBeTruthy();
      }
      expect(screen.getByText(`Support Discord · ${tc.detail.originMorningName}`)).toBeTruthy();
    }
  });

  it("aligns all five mention chip kinds with identical h-5 align-middle leading-none box geometry", () => {
    const refs: LibraryRefs = {
      files: {
        doc_1: { path: "/Notes/Spec.md", kind: "document" },
        tbl_1: { path: "/Data/Orders.data", kind: "table" },
      },
      identities: {
        "morning://channels/ch_1/contacts/u_1": { kind: "contact", name: "Alice", channelID: "ch_1", sourceID: "u_1" },
      },
      sessions: {
        "morning://channels/ch_1/sessions/s_1": { channelID: "ch_1", sessionID: "s_1", name: "General" },
      },
      rows: {
        row_1: { tableID: "tbl_1", title: "Order #1" },
      },
    };
    const { container } = render(
      <RefsProvider refs={refs}>
        <p>
          <EntityMentionChip kind="file" id="doc_1" follow />
          <EntityMentionChip kind="file" id="tbl_1" follow />
          <EntityMentionChip kind="identity" id="morning://channels/ch_1/contacts/u_1" follow />
          <EntityMentionChip kind="message" id="morning://channels/ch_1/sessions/s_1/messages/m_1" name="Quote" follow />
          <EntityMentionChip kind="session" id="morning://channels/ch_1/sessions/s_1" follow />
          <EntityMentionChip kind="relation" id="row_1" tableID="tbl_1" follow />
        </p>
      </RefsProvider>,
    );

    const chips = Array.from(container.querySelectorAll<HTMLElement>("[data-mention-kind]"));
    expect(chips).toHaveLength(6);
    for (const chip of chips) {
      expect(chip.className).toContain("inline-flex");
      expect(chip.className).toContain("h-5");
      expect(chip.className).toContain("items-center");
      expect(chip.className).toContain("align-middle");
      expect(chip.className).toContain("leading-none");
      expect(chip.className).not.toContain("align-baseline");
      expect(chip.className).not.toContain("align-[-0.32em]");
    }
    const identityAvatar = container.querySelector<HTMLElement>('[data-mention-kind="identity"] span[aria-hidden="true"]');
    expect(identityAvatar).not.toBeNull();
    expect(identityAvatar?.className).toContain("leading-none");
  });
});
