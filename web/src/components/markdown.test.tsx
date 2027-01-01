import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ChatTranscript } from "@/components/chat-transcript";
import { client, type Message } from "@/lib/api";
import { extractMorningURIs, MorningRefsBoundary } from "@/lib/library-refs";
import Markdown from "./markdown";

const validID = "file_0000000000e008000000000004";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Markdown without channelID (model and report output)", () => {
  it("renders media:// video extension inline without invalid p>div nesting and plays via /files", () => {
    const errorSpy = vi.spyOn(console, "error").mockImplementation(() => {});
    const { container } = render(<Markdown text={`![Demo](media://${validID}.mp4)`} />);
    expect(container.innerHTML).not.toContain("media://");
    expect(container.querySelector("p div, p button")).toBeNull();
    const play = screen.getByRole("button", { name: /Demo/ });
    fireEvent.click(play);
    const video = document.querySelector("video");
    expect(video).not.toBeNull();
    expect(video?.getAttribute("src")).toBe(`/files/${validID}.mp4`);
    expect(errorSpy).not.toHaveBeenCalled();
  });

  it("rewrites media:// links to /files and drops invalid media:// targets", () => {
    const { container } = render(
      <Markdown text={`[Download](media://${validID}.mp4)\n\n[Broken](media://123)\n\n![BrokenImg](media://123)`} />,
    );
    expect(container.innerHTML).not.toContain("media://");
    const link = screen.getByRole("link", { name: "Download" });
    expect(link.getAttribute("href")).toBe(`/files/${validID}.mp4`);
    expect(screen.queryByRole("link", { name: "Broken" })).toBeNull();
    expect(screen.getByText("Broken")).toBeTruthy();
    expect(screen.getByText("[BrokenImg]")).toBeTruthy();
  });

  it("keeps extensionless media:// neutral even when alt text looks like a video filename", () => {
    const { container } = render(<Markdown text={`![clip.mp4](media://${validID})`} />);
    expect(container.innerHTML).not.toContain("media://");
    const link = screen.getByRole("link");
    expect(link.getAttribute("href")).toBe(`/files/${validID}`);
    expect(container.querySelector("video, audio, img")).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("recognizes image and audio URL extensions without channelID", () => {
    const { container } = render(
      <Markdown text={`![Photo](media://${validID}.png)\n\n![Audio](media://${validID}.mp3)`} />,
    );
    expect(container.querySelector("img")?.getAttribute("alt")).toBe("Photo");
    expect(container.querySelector("audio")?.getAttribute("src")).toBe(`/files/${validID}.mp3`);
  });

  it("renders morning:// identity, session, and message links as safe in-app routes and rejects malformed ones", () => {
    const identityURI = "morning://channels/ch_1/contacts/alice%2F1";
    const { container } = render(
      <Markdown
        text={[
          `[Alice](${identityURI})`,
          `[Room](morning://channels/ch_1/sessions/room%2F1)`,
          `[Quote](morning://channels/ch_1/sessions/room%2F1/messages/msg%3A1)`,
          `[Bad](morning://channels/ch_1/sessions/)`,
        ].join("\n\n")}
      />,
    );
    const alice = screen.getByRole("link", { name: "Alice" });
    expect(alice.getAttribute("href")).toBe(`/entities?uri=${encodeURIComponent(identityURI)}`);
    expect(alice.getAttribute("target")).toBeNull();

    const room = screen.getByRole("link", { name: "Room" });
    expect(room.getAttribute("href")).toBe("/chat/ch_1/room%2F1");
    expect(room.getAttribute("target")).toBeNull();

    const quote = screen.getByRole("link", { name: "Quote" });
    expect(quote.getAttribute("href")).toBe("/chat/ch_1/room%2F1?message=msg%3A1");
    expect(quote.getAttribute("target")).toBeNull();

    expect(screen.queryByRole("link", { name: "Bad" })).toBeNull();
    expect(container.innerHTML).not.toContain("morning://");
  });

  it("renders explicit links and bare morning:// URIs as EntityMentionChip in document variant while never touching code blocks", () => {
    const aliceURI = "morning://channels/ch_1/contacts/u_alice";
    const bobURI = "morning://channels/ch_1/contacts/u_bob";
    const msgURI = "morning://channels/ch_1/sessions/room_1/messages/m_1";
    const { container } = render(
      <Markdown
        variant="document"
        refs={{
          identities: {
            [aliceURI]: { kind: "contact", name: "Alice Chen", channelID: "ch_1", sourceID: "u_alice" },
            [bobURI]: { kind: "contact", name: "Bob Lin", channelID: "ch_1", sourceID: "u_bob" },
          },
          sessions: {
            "morning://channels/ch_1/sessions/room_1": { channelID: "ch_1", sessionID: "room_1", name: "Product Room" },
          },
        }}
        text={[
          `Explicit [Alice](${aliceURI}) and bare ${bobURI} discussed ${msgURI}.`,
          "",
          `Inline code: \`${bobURI}\``,
          "",
          "```txt",
          aliceURI,
          "```",
        ].join("\n")}
      />,
    );

    const article = container.querySelector("article.prose-document");
    expect(article).not.toBeNull();

    const chips = container.querySelectorAll("[data-mention-kind]");
    expect(chips.length).toBe(3);
    expect(chips[0].getAttribute("data-mention-kind")).toBe("identity");
    expect(chips[0].textContent).toContain("Alice");
    expect(chips[1].getAttribute("data-mention-kind")).toBe("identity");
    expect(chips[1].textContent).toContain("Bob Lin");
    expect(chips[2].getAttribute("data-mention-kind")).toBe("message");
    expect(chips[2].textContent).toContain("Product Room");

    const codeNodes = container.querySelectorAll("code");
    expect(codeNodes.length).toBe(2);
    expect(codeNodes[0].textContent).toBe(bobURI);
    expect(codeNodes[0].querySelector("[data-mention-kind]")).toBeNull();
    expect(codeNodes[1].textContent?.trim()).toBe(aliceURI);
    expect(codeNodes[1].querySelector("[data-mention-kind]")).toBeNull();
  });

  it("batch-resolves chat morning:// URIs once via POST /api/v1/refs and sends 0 requests when no URIs exist", async () => {
    const postSpy = vi.spyOn(client, "POST").mockResolvedValue({
      data: {
        code: "ok",
        data: {
          identities: {
            "morning://channels/ch_1/contacts/u_1": { kind: "contact", name: "Cara Wu", channelID: "ch_1", sourceID: "u_1" },
          },
        },
      },
      response: new Response(null),
    } as never);

    const cacheNoURI = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const plain = render(
      <QueryClientProvider client={cacheNoURI}>
        <MorningRefsBoundary texts={["Hello world", "Plain text without uris", "`morning://channels/ch_1/contacts/u_code`"]}>
          <Markdown text="Hello world" />
        </MorningRefsBoundary>
      </QueryClientProvider>,
    );
    expect(postSpy).not.toHaveBeenCalled();
    plain.unmount();

    const uri = "morning://channels/ch_1/contacts/u_1";
    const cacheWithURI = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={cacheWithURI}>
        <MorningRefsBoundary texts={[`Owner: ${uri}`, `Duplicate mention: ${uri}`]}>
          <Markdown text={`Owner: ${uri}`} />
        </MorningRefsBoundary>
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Cara Wu")).toBeTruthy();
    expect(postSpy).toHaveBeenCalledTimes(1);
    expect(postSpy).toHaveBeenCalledWith("/api/v1/refs", expect.objectContaining({ body: { uris: [uri] } }));
  });

  it("M4: deduplicates nested ChatTranscript/Message boundaries, reuses per-URI cache on append, and chunks 201 URIs into [200, 1]", async () => {
    const uriA = "morning://channels/ch_1/contacts/u_a";
    const uriB = "morning://channels/ch_1/contacts/u_b";
    const uriC = "morning://channels/ch_1/contacts/u_c";
    const names: Record<string, string> = {
      [uriA]: "Alice A",
      [uriB]: "Bob B",
      [uriC]: "Cara C",
    };
    const postedBatches: string[][] = [];
    vi.spyOn(client, "POST").mockImplementation(async (path: string, opts) => {
      if (path !== "/api/v1/refs") throw new Error(`Unexpected POST ${path}`);
      const uris = ((opts as { body?: { uris?: string[] } })?.body?.uris ?? []).slice();
      postedBatches.push(uris);
      const identities: Record<string, { kind: string; name: string; channelID: string; sourceID: string }> = {};
      for (const u of uris) {
        identities[u] = { kind: "contact", name: names[u] ?? u, channelID: "ch_1", sourceID: u.split("/").pop() ?? "u" };
      }
      return { data: { code: "ok", data: { identities } }, response: new Response(null) } as never;
    });

    const mkMsg = (id: string, content: string): Message => ({
      id,
      channelID: "ch_1",
      sessionID: "room_1",
      senderID: "s_1",
      senderName: "Sender",
      type: "text",
      content,
      time: "2026-12-09T01:00:00Z",
      isSelf: false,
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const itemsAB = [mkMsg("m1", `Ping ${uriA}`), mkMsg("m2", `Ping ${uriB}`)];
    const { rerender } = render(
      <QueryClientProvider client={qc}>
        <ChatTranscript channelID="ch_1" items={itemsAB} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Alice A")).toBeTruthy();
    expect(await screen.findByText("Bob B")).toBeTruthy();
    expect(postedBatches).toEqual([[uriA, uriB]]);

    rerender(
      <QueryClientProvider client={qc}>
        <ChatTranscript channelID="ch_1" items={[...itemsAB]} />
      </QueryClientProvider>,
    );
    await vi.waitFor(() => expect(postedBatches.length).toBe(1));

    rerender(
      <QueryClientProvider client={qc}>
        <ChatTranscript channelID="ch_1" items={[...itemsAB, mkMsg("m3", `Ping ${uriC}`)]} />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("Cara C")).toBeTruthy();
    expect(screen.getByText("Alice A")).toBeTruthy();
    expect(screen.getByText("Bob B")).toBeTruthy();
    expect(postedBatches).toEqual([[uriA, uriB], [uriC]]);

    postedBatches.length = 0;
    const manyURIs = Array.from({ length: 201 }, (_, i) => `morning://channels/ch_1/contacts/u_${String(i).padStart(3, "0")}`);
    const qcMany = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qcMany}>
        <MorningRefsBoundary texts={[manyURIs.join(" ")]}>
          <div>many</div>
        </MorningRefsBoundary>
      </QueryClientProvider>,
    );
    await vi.waitFor(() => expect(postedBatches.length).toBe(2));
    expect(postedBatches.map((b) => b.length)).toEqual([200, 1]);
    expect(new Set(postedBatches.flat()).size).toBe(201);
  });

  it("M5: strips Chinese quotes/punctuation uniformly and guards malformed percent-encoding without crashing", async () => {
    const aliceURI = "morning://channels/ch_1/contacts/u_alice";
    const bobURI = "morning://channels/ch_1/contacts/u_bob";
    const badFileURI = "morning://files/%E0%A4%A";
    const badRowURI = "morning://tables/tbl_1/rows/%ZZ";

    const quotedText = `引用“${aliceURI}”。另外「${bobURI}」与 \`${aliceURI}\` 以及 ${badFileURI} 和 ${badRowURI}。`;
    expect(extractMorningURIs([quotedText])).toEqual([aliceURI, bobURI]);

    const posted: string[][] = [];
    vi.spyOn(client, "POST").mockImplementation(async (_path, opts) => {
      const uris = ((opts as { body?: { uris?: string[] } })?.body?.uris ?? []).slice();
      posted.push(uris);
      return {
        data: {
          code: "ok",
          data: {
            identities: {
              [aliceURI]: { kind: "contact", name: "Alice Chen", channelID: "ch_1", sourceID: "u_alice" },
              [bobURI]: { kind: "contact", name: "Bob Lin", channelID: "ch_1", sourceID: "u_bob" },
            },
          },
        },
        response: new Response(null),
      } as never;
    });

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={qc}>
        <MorningRefsBoundary texts={[quotedText]}>
          <Markdown text={quotedText} />
        </MorningRefsBoundary>
      </QueryClientProvider>,
    );

    const aliceLink = await screen.findByRole("link", { name: "Alice Chen" });
    expect(aliceLink.getAttribute("href")).toBe(`/entities?uri=${encodeURIComponent(aliceURI)}`);
    const bobLink = await screen.findByRole("link", { name: "Bob Lin" });
    expect(bobLink.getAttribute("href")).toBe(`/entities?uri=${encodeURIComponent(bobURI)}`);

    expect(container.textContent).toContain("引用“");
    expect(container.textContent).toContain("”。");
    expect(container.textContent).toContain("「");
    expect(container.textContent).toContain("」");
    expect(container.textContent).toContain(badFileURI);
    expect(container.textContent).toContain(badRowURI);
    expect(container.querySelector("code")?.textContent).toBe(aliceURI);
    expect(posted).toEqual([[aliceURI, bobURI]]);
  });

  it("turns standalone Library paths into clickable /library links when resolveLibraryPaths is enabled without touching code or API paths", () => {
    const onNavigate = vi.fn();
    const md = [
      "报告已生成：/collections/Discord/产品群/2026-12-09_分析报告，附表见 /reports/Weekly.data。",
      "",
      "不要改写代码中的 `/collections/code/ignored` 或 /api/v1/runs 路径。",
    ].join("\n");

    const { container } = render(
      <Markdown text={md} variant="document" resolveLibraryPaths onNavigate={onNavigate} />,
    );

    const reportLink = screen.getByRole("link", { name: "/collections/Discord/产品群/2026-12-09_分析报告" });
    expect(reportLink.getAttribute("href")).toBe(
      `/library?path=${encodeURIComponent("/collections/Discord/产品群/2026-12-09_分析报告")}`,
    );
    fireEvent.click(reportLink);
    expect(onNavigate).toHaveBeenCalledWith(
      `/library?path=${encodeURIComponent("/collections/Discord/产品群/2026-12-09_分析报告")}`,
    );

    const tableLink = screen.getByRole("link", { name: "/reports/Weekly.data" });
    expect(tableLink.getAttribute("href")).toBe(
      `/library?path=${encodeURIComponent("/reports/Weekly.data")}`,
    );

    expect(container.querySelector("code")?.textContent).toBe("/collections/code/ignored");
    expect(screen.queryByRole("link", { name: "/collections/code/ignored" })).toBeNull();
    expect(screen.queryByRole("link", { name: "/api/v1/runs" })).toBeNull();
  });

  it("renders empty-label [](morning://...) links and <morning://...> autolinks as live EntityMentionChips instead of empty anchors", () => {
    const aliceURI = "morning://channels/ch_1/contacts/u_alice";
    const { container } = render(
      <Markdown
        refs={{
          identities: {
            [aliceURI]: { kind: "contact", name: "Alice Live", channelID: "ch_1", sourceID: "u_alice" },
          },
        }}
        text={`Unsaved [](${aliceURI}) and autolink <${aliceURI}>的发言.`}
      />,
    );

    const chips = container.querySelectorAll('[data-mention-kind="identity"]');
    expect(chips).toHaveLength(2);
    expect(chips[0].textContent).toContain("Alice Live");
    expect(chips[1].textContent).toContain("Alice Live");
    expect(container.textContent).toContain("的发言.");
  });

  it("renders @[Name](morning://...) with 16px avatar and @[Title](library://...) via EntityMentionChip without raw URIs or stray @", () => {
    const aliceURI = "morning://channels/work/contacts/alice";
    const { container } = render(
      <Markdown
        refs={{
          identities: {
            [aliceURI]: {
              kind: "contact",
              name: "Alice Chen",
              channelID: "work",
              sourceID: "alice",
              avatarURL: `media://${validID}`,
            },
          },
        }}
        text={`Ask @[Alice Chen](${aliceURI}) about @[Q4 Plan v2](library://Projects/Q4%20Plan%20%28v2%29.md).`}
      />,
    );

    const identityChip = container.querySelector<HTMLElement>('[data-mention-kind="identity"]');
    expect(identityChip).toBeTruthy();
    expect(identityChip?.textContent).toContain("Alice Chen");
    const avatarImg = identityChip?.querySelector("img");
    expect(avatarImg).toBeTruthy();
    expect(avatarImg?.getAttribute("src")).toBe(`/files/${validID}`);

    const fileChip = container.querySelector<HTMLElement>('[data-mention-kind="file"]');
    expect(fileChip).toBeTruthy();
    expect(fileChip?.textContent).toContain("Q4 Plan v2");
    const fileLink = withinLinkHref(fileChip);
    expect(fileLink).toBe(`/library?${new URLSearchParams({ path: "/Projects/Q4 Plan (v2).md" }).toString()}`);

    expect(container.textContent).not.toContain("morning://");
    expect(container.textContent).not.toContain("library://");
    expect(container.textContent).not.toContain("@");
  });

  it("keeps read-only fallback rendering for historical @[Title](workspace://...) links in old chat messages", () => {
    const { container } = render(
      <Markdown
        text="Legacy ref @[Old Guide](workspace://Projects/Old%20Guide.md) should still link to Library."
      />,
    );

    const fileChip = container.querySelector<HTMLElement>('[data-mention-kind="file"]');
    expect(fileChip).toBeTruthy();
    expect(fileChip?.textContent).toContain("Old Guide");
    const fileLink = withinLinkHref(fileChip);
    expect(fileLink).toBe(`/library?${new URLSearchParams({ path: "/Projects/Old Guide.md" }).toString()}`);
    expect(container.textContent).not.toContain("workspace://");
  });

  it("blocks remote images and strips raw script/svg HTML when blockRemoteImages is true", () => {
    const { container } = render(
      <Markdown
        blockRemoteImages
        text={[
          "![diagram](https://evil.example/pixel.png)",
          "",
          "![inline-bad](javascript:alert(1))",
          "",
          "<script>window.__xss = true</script>",
          "",
          '<svg onload="alert(1)"><circle cx="5" cy="5" r="5" /></svg>',
        ].join("\n")}
      />,
    );

    expect(container.querySelectorAll("img")).toHaveLength(0);
    expect(container.querySelectorAll("script")).toHaveLength(0);
    expect(container.querySelectorAll("svg")).toHaveLength(0);

    const imgLink = screen.getByRole("link", { name: "[diagram]" });
    expect(imgLink.getAttribute("href")).toBe("https://evil.example/pixel.png");
    expect(imgLink.getAttribute("target")).toBe("_blank");
    expect(imgLink.getAttribute("rel")).toBe("noreferrer noopener");

    expect(screen.getByText("[inline-bad]")).toBeTruthy();
    expect(screen.queryByRole("link", { name: "[inline-bad]" })).toBeNull();
  });

  it("renders syntax-highlighted code blocks with copy button, styled GitHub callouts, and heading anchor links in document variant", () => {
    const md = [
      "## Architecture",
      "",
      "> [!NOTE]",
      "> Zero schema migration in Wave 1A.",
      "",
      "```go",
      "type Node struct { Name string }",
      "```",
    ].join("\n");
    const { container } = render(<Markdown variant="document" text={md} />);
    const callout = container.querySelector('aside[data-callout="note"]');
    expect(callout).not.toBeNull();
    expect(callout?.textContent).toContain("Zero schema migration in Wave 1A.");

    const pre = container.querySelector("pre.document-code-highlighted");
    expect(pre).not.toBeNull();
    expect(pre?.querySelector(".document-code-keyword")?.textContent).toBe("type");
    expect(screen.getByRole("button", { name: /Copy code|复制代码/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /Copy link to heading|复制标题链接/ })).toBeTruthy();
  });

  it("linkifies bare morning:// view, library, upload, and app URIs across document/prose/im variants and opens uploads without SPA navigate", () => {
    const onNavigate = vi.fn();
    const md = [
      "View morning://tables/tbl_1/views/v1",
      "Path morning://library?path=%2FNotes%2FA.md",
      "Upload morning://uploads/file_bare",
      "Explicit [附件](morning://uploads/file_explicit)",
    ].join("\n\n");

    for (const variant of ["document", "prose", "im"] as const) {
      cleanup();
      onNavigate.mockClear();
      render(<Markdown variant={variant} text={md} onNavigate={onNavigate} />);

      const viewLink = screen.getByRole("link", { name: "morning://tables/tbl_1/views/v1" });
      expect(viewLink.getAttribute("href")).toBe("/library?nodeID=tbl_1&view=v1");
      fireEvent.click(viewLink);
      expect(onNavigate).toHaveBeenCalledWith("/library?nodeID=tbl_1&view=v1");

      const pathLink = screen.getByRole("link", { name: "morning://library?path=%2FNotes%2FA.md" });
      expect(pathLink.getAttribute("href")).toBe("/library?path=%2FNotes%2FA.md");

      const bareUpload = screen.getByRole("link", { name: "morning://uploads/file_bare" });
      expect(bareUpload.getAttribute("href")).toBe("/files/file_bare");
      expect(bareUpload.getAttribute("target")).toBe("_blank");

      const explicitUpload = screen.getByRole("link", { name: "附件" });
      expect(explicitUpload.getAttribute("href")).toBe("/files/file_explicit");
      expect(explicitUpload.getAttribute("target")).toBe("_blank");
      fireEvent.click(explicitUpload);
      expect(onNavigate).not.toHaveBeenCalledWith("/files/file_explicit");
    }
  });

  it("copies heading anchors as canonical morning:// URIs on desktop origins and preserves HTTP URLs on web origins", async () => {
    const copied: string[] = [];
    const writeText = vi.fn(async (text: string) => {
      copied.push(text);
    });
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });

    const originalLocation = window.location;
    try {
      Object.defineProperty(window, "location", {
        configurable: true,
        value: {
          href: "mygo://localhost/library?nodeID=doc_1",
          origin: "null",
          protocol: "mygo:",
          host: "localhost",
          pathname: "/library",
          search: "?nodeID=doc_1",
          hash: "",
        },
      });
      render(<Markdown variant="document" text="## Desktop Heading" />);
      fireEvent.click(screen.getByRole("button", { name: /Copy link to heading|复制标题链接/ }));
      await vi.waitFor(() => expect(copied).toEqual(["morning://library?nodeID=doc_1#doc-h-0"]));

      cleanup();
      copied.length = 0;
      Object.defineProperty(window, "location", {
        configurable: true,
        value: {
          href: "https://morning.example.com/runs/run_9",
          origin: "https://morning.example.com",
          protocol: "https:",
          host: "morning.example.com",
          pathname: "/runs/run_9",
          search: "",
          hash: "",
        },
      });
      render(<Markdown variant="document" text="## Web Heading" />);
      fireEvent.click(screen.getByRole("button", { name: /Copy link to heading|复制标题链接/ }));
      await vi.waitFor(() => expect(copied).toEqual(["https://morning.example.com/runs/run_9#doc-h-0"]));
    } finally {
      Object.defineProperty(window, "location", {
        configurable: true,
        value: originalLocation,
      });
    }
  });
});

function withinLinkHref(el: HTMLElement | null): string | null {
  return el?.querySelector("a")?.getAttribute("href") ?? null;
}
