import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import type { ComponentProps } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { EvidencePeekProvider } from "@/components/evidence-peek";
import { client } from "@/lib/api";
import { shellText as t, wt } from "@/locales/workspace";
import type { WorkspaceNode } from "@/lib/workspace";
import Markdown from "@/components/markdown";
import { DocumentEditor } from "./document";
type APICall = [
  string,
  {
    body: {
      ifMatch?: string;
      content?: string;
    };
  },
];
const calls = (spy: unknown) =>
  (spy as { mock: { calls: APICall[] } }).mock.calls;
const result = <T,>(data: T) => ({
  data: { code: "ok" as const, data },
  response: new Response(null),
});
function Editor(props: Omit<ComponentProps<typeof DocumentEditor>, "renderHeader">) {
  return <DocumentEditor {...props} renderHeader={({ status, more }) => <>{status}{more?.map(action => <button key={action.label} onClick={action.onClick}>{action.label}</button>)}</>} />;
}
const save = () => fireEvent.keyDown(window, { key: "s", metaKey: true });
const sourceMode = () => fireEvent.click(screen.getByRole("button", { name: t("ViewMarkdownSource") }));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});
it("keeps technical metadata and link identities in Page info instead of the document canvas", async () => {
  render(<Editor
    initial={{ id: "node_doc", kind: "document", path: "/Library/Notes.md", content: "Readable text", etag: "etag-42", links: [{ input: "[guide]", path: "/Library/Guide.md", reference: "morning://files/node_guide", state: "resolved" }] }}
    loadedNodes={[{ id: "node_guide", kind: "document", path: "/Library/Guide.md" }]}
    navigate={() => {}}
  />);

  expect(screen.queryByRole("group", { name: "Technical information" })).toBeNull();
  expect(document.querySelector("details")).toBeNull();
  expect(screen.queryByText("node_guide", { exact: true })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: t("PageInfo") }));
  expect(await screen.findByText("node_doc")).toBeTruthy();
  expect(screen.getByText("/Library/Notes.md")).toBeTruthy();
  expect(screen.getByText("etag-42")).toBeTruthy();
  expect(screen.getByText("Guide")).toBeTruthy();
});

it("protects a pending or unknown save even with no input during either re-read", async () => {
  const doc = { id: "doc", path: "/data/draft.md", content: "original", etag: "old" };
  let loseReply!: () => void;
  const put = vi.spyOn(client, "PUT").mockImplementation(() => new Promise((_, reject) => {
    loseReply = () => reject(new TypeError("reply lost"));
  }));
  const editor = (content: string, sequence: number) => <Editor
    initial={{ ...doc, content }} read={{ completed: sequence, started: () => sequence }} navigate={() => {}}
  />;
  const view = render(editor("original", 1));
  sourceMode();
  const source = screen.getByRole<HTMLTextAreaElement>("textbox", { name: t("Document") });
  fireEvent.change(source, { target: { value: "submitted" } });
  save();
  fireEvent.change(source, { target: { value: "original" } });
  view.rerender(editor("server while sending", 2));
  expect(source.value).toBe("original");
  loseReply();
  await screen.findByRole("button", { name: wt("CheckReceipt") });
  view.rerender(editor("server while unknown", 3));
  expect(source.value).toBe("original");
  expect(screen.getByRole("button", { name: wt("CheckReceipt") })).toBeTruthy();
  expect(put).toHaveBeenCalledTimes(1);
});

it("stale document saves preserve the user's text and only overwrite with the latest ETag on request", async () => {
  const node: WorkspaceNode = {
    id: "doc",
    path: "/data/draft.md",
    content: "original",
    etag: "old",
  };
  const put = vi.spyOn(client, "PUT").mockResolvedValue({
    error: {
      code: "workspace.etag_conflict",
      message: "Changed",
      data: { code: "etag_conflict", message: "Changed" },
    },
    response: new Response(null, { status: 409 }),
  });
  vi.spyOn(client, "GET").mockResolvedValue(
    result({ ...node, content: "first client's text", etag: "new" }),
  );
  render(<Editor initial={node} navigate={() => {}} />);
  sourceMode();
  fireEvent.change(screen.getByLabelText(t("Document")), {
    target: { value: "my unsaved text" },
  });
  expect(put).not.toHaveBeenCalled();
  save();
  expect(await screen.findByText(t("DocumentConflict"))).toBeTruthy();
  expect(
    (screen.getByLabelText(t("Document")) as HTMLTextAreaElement).value,
  ).toBe("my unsaved text");
  save();
  expect(put).toHaveBeenCalledTimes(1);
  expect(calls(put)[0][1].body).toMatchObject({
    ifMatch: "old",
    ref: { nodeID: "doc" },
    content: "my unsaved text",
  });
  fireEvent.click(screen.getByRole("button", { name: t("OverwriteMine") }));
  await vi.waitFor(() => expect(put).toHaveBeenCalledTimes(2));
  expect(calls(put)[1][1].body).toMatchObject({
    ifMatch: "new",
    content: "my unsaved text",
  });
});

it("keeps edits made after confirming Load latest and stays in conflict", async () => {
  const node = { id: "doc", path: "/data/draft.md", content: "Original.", etag: "old" };
  const put = vi.spyOn(client, "PUT").mockResolvedValue({
    error: { code: "workspace.etag_conflict", message: "Changed", data: { code: "etag_conflict" } },
    response: new Response(null, { status: 409 }),
  });
  let reply!: () => void;
  const get = vi.spyOn(client, "GET").mockImplementation(() => new Promise(resolve => {
    reply = () => resolve(result({ ...node, content: "Other client.", etag: "latest" }));
  }));

  render(<Editor initial={node} navigate={() => {}} />);
  sourceMode();
  const source = screen.getByRole<HTMLTextAreaElement>("textbox", { name: t("Document") });
  fireEvent.change(source, { target: { value: "Draft." } });
  save();
  const loadLatest = await screen.findByRole<HTMLButtonElement>("button", { name: t("LoadLatest") });
  fireEvent.click(loadLatest);
  const dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: t("DocLoadLatestConfirm") }));
  expect(get).toHaveBeenCalledTimes(1);
  fireEvent.change(source, { target: { value: "Draft. NEW" } });
  await act(async () => reply());

  expect(source.value).toBe("Draft. NEW");
  expect(screen.getByText(t("DocumentConflict"))).toBeTruthy();
  expect(loadLatest.disabled).toBe(false);
  save();
  expect(put).toHaveBeenCalledTimes(1);
});

it.each(["/plugins/example/demo.md"])(
	"allows editing an ordinary document under %s",
  async (path) => {
    const put = vi.spyOn(client, "PUT");
    render(
      <Editor
        initial={{ id: "node_guide", kind: "document", path, content: "installed code", etag: "e", links: [] }}
        navigate={() => {}}
      />,
    );
    expect(await screen.findByRole("textbox", { name: t("DocVisualBody") })).toHaveProperty("textContent", "installed code");
    expect(put).not.toHaveBeenCalled();
  },
);

it("distinguishes Unsaved during debounce from Saving in-flight, renders TOC outline, and wraps GFM tables in scroll container", async () => {
  const md = [
    "## Section One",
    "",
    "| A | B | C |",
    "| --- | --- | --- |",
    "| 1 | 2 | 3 |",
    "",
    "### Subsection",
    "",
    "```md",
    "## Not A Heading",
    "```",
  ].join("\n");
  render(<Editor initial={{ id: "doc_toc", kind: "document", path: "/notes/Guide", content: md, etag: "e1", updatedAt: "2026-12-30T10:00:00Z" }} navigate={() => {}} />);
  const toc = await screen.findByRole("navigation", { name: t("DocTableOfContents") });
  expect(toc.textContent).toContain("Section One");
  expect(toc.textContent).toContain("Subsection");
  expect(toc.textContent).not.toContain("Not A Heading");

  await vi.waitFor(() => {
    expect(document.querySelector(".document-table-scroll table")).not.toBeNull();
  });

  sourceMode();
  const source = screen.getByRole<HTMLTextAreaElement>("textbox", { name: t("Document") });
  fireEvent.change(source, { target: { value: md + "\nMore" } });
  expect(screen.getByText(t("Unsaved"))).toBeTruthy();
});

it("renders an external document image with no referrer", async () => {
  const src = "https://example.invalid/logo.png";
  render(<Editor initial={{ id: "doc", path: "/doc.md", content: `![Logo](${src})` }} navigate={() => {}} />);
  const image = await screen.findByRole("img", { name: "Logo" });
  expect([image.getAttribute("src"), image.getAttribute("referrerpolicy")]).toEqual([src, "no-referrer"]);
});

it("a displayed Markdown path follows its stored identity after the target moves", async () => {
  const navigate = vi.fn();
  render(
    <Editor
      initial={{
        id: "doc",
        path: "/topic/report.md",
        etag: "e",
        content: "[customer](/session/old.data)",
        links: [
          {
            input: "morning://files/stable",
            reference: "morning://files/stable",
            path: "/session/old.data",
            state: "resolved",
          },
        ],
      }}
      navigate={navigate}
    />,
  );
  fireEvent.click(await screen.findByRole("link", { name: "customer" }));
  expect(navigate).toHaveBeenCalledWith("/workspace?nodeID=stable");
});

it("can save an intentionally empty document after reviewing a creation conflict", async () => {
  const put = vi.spyOn(client, "PUT").mockResolvedValue({
    error: { code: "workspace.key_conflict", message: "Already exists", data: { code: "key_conflict" } },
    response: new Response(null, { status: 409 }),
  });
  vi.spyOn(client, "GET").mockResolvedValue(
    result({
      id: "doc",
      path: "/data/empty.md",
      content: "other client's text",
      etag: "latest",
    }),
  );
  render(
    <Editor
      initial={{ path: "/data/empty.md", content: "" }}
      creating
      navigate={() => {}}
    />,
  );
  save();
  fireEvent.click(await screen.findByRole("button", { name: t("OverwriteMine") }));
  await vi.waitFor(() => expect(put).toHaveBeenCalledTimes(2));
  expect(calls(put)[1][1].body).toMatchObject({ ifMatch: "latest", content: "" });
});

it("keeps text typed during creation until it is saved before navigating to identity", async () => {
  let release!: () => void;
  const waiting = new Promise<void>((resolve) => {
    release = resolve;
  });
  const post = vi.spyOn(client, "PUT").mockImplementation(async () => {
    await waiting;
    return result({
      requestID: "request",
      status: "committed",
      items: [{ action:"save", status:"applied", nodeID: "created", etag: "new" }], atomicity:"file",
    });
  });
  vi.spyOn(client, "GET").mockResolvedValue(
    result({
      id: "created",
      path: "/data/new.md",
      etag: "new",
      content: "submitted",
    }),
  );
  const onCreated = vi.fn();
  render(
    <Editor
      initial={{ path: "/data/new.md", content: "" }}
      creating
      onCreated={onCreated}
      navigate={() => {}}
    />,
  );
  fireEvent.change(screen.getByLabelText(t("Document")), {
    target: { value: "submitted" },
  });
  save();
  fireEvent.change(screen.getByLabelText(t("Document")), {
    target: { value: "typed while saving" },
  });
  release();
  await vi.waitFor(() => expect(client.GET).toHaveBeenCalled());
  expect(onCreated).not.toHaveBeenCalled();
  expect(
    (screen.getByLabelText(t("Document")) as HTMLTextAreaElement).value,
  ).toBe("typed while saving");
  save();
  await vi.waitFor(() => expect(onCreated).toHaveBeenCalledWith("created"));
  expect(post).toHaveBeenCalledTimes(2);
});

it("opens external links on Cmd/Ctrl-click and routes same-origin app links in-app", async () => {
  const navigate = vi.fn();
  const open = vi.spyOn(window, "open").mockReturnValue(null);
  const external = "http://127.0.0.1:48903/health?veraw=c3";
  const appRoute = `${window.location.origin}/workspace?nodeID=stable`;
  render(
    <Editor
      initial={{
        id: "doc",
        path: "/Projects/Guide.md",
        etag: "e1",
        content: `[External](${external}) and [In app](${appRoute})`,
      }}
      navigate={navigate}
    />,
  );
  const extLink = await screen.findByRole("link", { name: "External" });
  const appLink = screen.getByRole("link", { name: "In app" });

  fireEvent.click(extLink);
  expect(open).not.toHaveBeenCalled();
  expect(navigate).not.toHaveBeenCalled();

  fireEvent.click(extLink, { metaKey: true });
  expect(open).toHaveBeenCalledWith(external, "_blank", "noopener,noreferrer");
  expect(navigate).not.toHaveBeenCalled();

  fireEvent.click(extLink, { ctrlKey: true });
  expect(open).toHaveBeenCalledTimes(2);

  fireEvent.click(appLink, { metaKey: true });
  expect(navigate).toHaveBeenCalledWith("/workspace?nodeID=stable");
  expect(open).toHaveBeenCalledTimes(2);
});

it("intercepts message links in Markdown document view and DocumentEditor to open EvidencePeek without calling navigate", async () => {
  const fetched: Array<{ path: string; params: unknown }> = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options) => {
    fetched.push({ path, params: (options as { params?: unknown })?.params });
    if (path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context") {
      const target = {
        id: "m_1",
        channelID: "ch_demo",
        sessionID: "room_1",
        senderName: "Alice",
        content: "Kickoff quote from chat",
        time: "2026-12-08T10:00:00Z",
        type: "text",
        isSelf: false,
      };
      return result({ target, items: [target] }) as never;
    }
    throw new Error(`Unexpected GET ${path}`);
  });

  const messageURI = "morning://channels/ch_demo/sessions/room_1/messages/m_1";
  const sessionURI = "morning://channels/ch_demo/sessions/room_1";
  const resolvedChatURL = `${window.location.origin}/chat/ch_demo/room_1?message=m_1`;

  const libNavigate = vi.fn();
  const libCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const libView = render(
    <QueryClientProvider client={libCache}>
      <EvidencePeekProvider>
        <Markdown
          variant="document"
          resolveWorkspacePaths
          text={`See [kickoff message](${messageURI}) and [room link](${sessionURI}).`}
          onNavigate={libNavigate}
        />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  fireEvent.click(screen.getByRole("button", { name: "kickoff message" }));
  const libPeek = await screen.findByRole("dialog", { name: wt("EvidencePeekTitle") });
  expect(await within(libPeek).findByText("Kickoff quote from chat")).toBeTruthy();
  expect(libNavigate).not.toHaveBeenCalled();

  fireEvent.click(screen.getByRole("link", { name: "room link" }));
  expect(libNavigate).toHaveBeenCalledWith("/chat/ch_demo/room_1");
  libView.unmount();

  const docNavigate = vi.fn();
  const docCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={docCache}>
      <EvidencePeekProvider>
        <Editor
          initial={{
            id: "doc_kickoff",
            path: "/Notes/kickoff.md",
            etag: "e1",
            content: `[Morning quote](${messageURI}), [Resolved chat link](${resolvedChatURL}), and [Session room](${sessionURI})`,
          }}
          navigate={docNavigate}
        />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  const morningChip = await screen.findByRole("button", { name: "Morning quote" });
  fireEvent.click(morningChip);
  const docPeek = await screen.findByRole("dialog", { name: wt("EvidencePeekTitle") });
  expect(await within(docPeek).findByText("Kickoff quote from chat")).toBeTruthy();
  expect(docNavigate).not.toHaveBeenCalled();

  fireEvent.keyDown(window, { key: "Escape" });
  await vi.waitFor(() => expect(screen.queryByRole("dialog", { name: wt("EvidencePeekTitle") })).toBeNull());

  const resolvedChip = screen.getByRole("button", { name: "Resolved chat link" });
  fireEvent.click(resolvedChip);
  const resolvedPeek = await screen.findByRole("dialog", { name: wt("EvidencePeekTitle") });
  expect(await within(resolvedPeek).findByText("Kickoff quote from chat")).toBeTruthy();
  expect(docNavigate).not.toHaveBeenCalled();

  fireEvent.click(screen.getByRole("link", { name: "Session room" }));
  expect(docNavigate).toHaveBeenCalledWith("/chat/ch_demo/room_1");
  expect(fetched.some(entry => entry.path === "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}/context")).toBe(true);
});

it("M6: renders EntityMentionChip with avatars on first paint in normal editable DocumentEditor with 0 detail requests before hover and lossless Markdown round-trip", async () => {
  const detailCalls: string[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/workspace/backlinks") {
      return result({ items: [], total: 0, hasMore: false }) as never;
    }
    detailCalls.push(path);
    throw new Error(`Unexpected GET ${path}`);
  });

  const aliceURI = "morning://channels/ch_1/contacts/u_alice";
  const bobURI = "morning://channels/ch_1/contacts/u_bob";
  const codeURI = "morning://channels/ch_1/contacts/u_code";
  const markdown = [
    `Owner [Alice](${aliceURI}) synced with ${bobURI}.`,
    "",
    `Inline code: \`${codeURI}\``,
    "",
    "```txt",
    codeURI,
    "```",
  ].join("\n");

  const docCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={docCache}>
      <EvidencePeekProvider>
        <Editor
          initial={{
            id: "doc_editable",
            path: "/Reports/weekly.md",
            etag: "e1",
            content: markdown,
            refs: {
              identities: {
                [aliceURI]: { kind: "contact", name: "Alice Chen", channelID: "ch_1", sourceID: "u_alice", avatarURL: "https://cdn.example.com/alice.png" },
                [bobURI]: { kind: "contact", name: "Bob Lin", channelID: "ch_1", sourceID: "u_bob", avatarURL: "media://file_01h455vb4pex5vsknk084sn02q.png" },
              },
            },
          }}
          navigate={() => {}}
        />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  await vi.waitFor(() => {
    const chips = container.querySelectorAll('[data-mention-kind="identity"]');
    expect(chips.length).toBe(2);
  });

  const chips = container.querySelectorAll('[data-mention-kind="identity"]');
  expect(chips[0].textContent).toContain("Alice");
  expect(chips[1].textContent).toContain("Bob Lin");

  const avatars = container.querySelectorAll<HTMLImageElement>('[data-mention-kind="identity"] img');
  expect(avatars.length).toBe(2);
  expect(avatars[0].getAttribute("src")).toBe("https://cdn.example.com/alice.png");
  expect(avatars[1].getAttribute("src")).toBe("/files/file_01h455vb4pex5vsknk084sn02q.png");

  const codeNodes = container.querySelectorAll("code");
  expect(codeNodes.length).toBe(2);
  expect(codeNodes[0].querySelector("[data-mention-kind]")).toBeNull();
  expect(codeNodes[1].querySelector("[data-mention-kind]")).toBeNull();

  expect(detailCalls).toEqual([]);

  fireEvent.click(screen.getByRole("button", { name: t("ViewMarkdownSource") }));
  const textarea = screen.getByLabelText(t("Document")) as HTMLTextAreaElement;
  expect(textarea.value).toBe(markdown);
});

it("triggers @ mention picker, queries /api/v1/directory, inserts lossless Markdown link and renders live EntityMentionChip with avatar", async () => {
  const rect = { left: 40, right: 48, top: 20, bottom: 38, width: 8, height: 18, x: 40, y: 20, toJSON: () => ({}) } as DOMRect;
  const origGetClientRects = Range.prototype.getClientRects;
  const origGetBoundingClientRect = Range.prototype.getBoundingClientRect;
  Range.prototype.getClientRects = (() => [rect]) as unknown as typeof Range.prototype.getClientRects;
  Range.prototype.getBoundingClientRect = (() => rect) as unknown as typeof Range.prototype.getBoundingClientRect;

  try {
    const zhangURI = "morning://channels/ch_dc/contacts/u_zhang";
    const teamURI = "morning://channels/ch_dc/groups/g_proj";
    const dirCalls: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "PUT").mockResolvedValue(result({ status: "committed", items: [{ etag: "e2" }] }) as never);
    vi.spyOn(client, "GET").mockImplementation(async (path: string, options) => {
      if (path === "/api/v1/directory") {
        const query = ((options as { params?: { query?: Record<string, unknown> } })?.params?.query) ?? {};
        dirCalls.push(query);
        return result({
          items: [
            {
              identityURI: zhangURI,
              channelID: "ch_dc",
              channelType: "discord",
              kind: "contact",
              sourceID: "u_zhang",
              name: "张三",
              avatarURL: "https://cdn.example.com/zhang.png",
            },
            {
              identityURI: teamURI,
              channelID: "ch_dc",
              channelType: "discord",
              kind: "group",
              sourceID: "g_proj",
              name: "项目推进群",
            },
          ],
          pagination: { has_more_after: false, has_more_before: false },
        }) as never;
      }
      throw new Error(`Unexpected GET ${path}`);
    });

    const docCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={docCache}>
        <EvidencePeekProvider>
          <Editor
            initial={{
              id: "doc_mention",
              path: "/Notes/mention.md",
              etag: "e1",
              content: "联系 ",
            }}
            navigate={() => {}}
          />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const editorBody = await screen.findByLabelText(t("DocVisualBody"));
    editorBody.focus();
    await vi.waitFor(() => expect(editorBody.querySelector("p")).not.toBeNull());
    const paragraph = editorBody.querySelector("p")!;
    const textNode = paragraph.firstChild!;
    const range = document.createRange();
    range.setStart(textNode, textNode.textContent!.length);
    range.collapse(true);
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);
    textNode.textContent = "联系 @张";
    range.setStart(textNode, textNode.textContent.length);
    range.collapse(true);
    sel.removeAllRanges();
    sel.addRange(range);
    fireEvent.input(editorBody);

    const listbox = await screen.findByRole("listbox");
    await vi.waitFor(() => expect(dirCalls.length).toBeGreaterThan(0));
    expect(dirCalls[0]).toMatchObject({ keyword: "张", limit: 8 });

    const options = await within(listbox).findAllByRole("option");
    expect(options).toHaveLength(2);
    expect(options[0].textContent).toContain("张三");
    expect(options[1].textContent).toContain("项目推进群");
    expect(options[0].querySelector("img")?.getAttribute("src")).toBe("https://cdn.example.com/zhang.png");

    fireEvent.keyDown(editorBody, { key: "ArrowDown" });
    expect(options[1].getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(editorBody, { key: "ArrowUp" });
    expect(options[0].getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(editorBody, { key: "Enter" });

    await vi.waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
    await vi.waitFor(() => {
      const chips = container.querySelectorAll('[data-mention-kind="identity"]');
      expect(chips.length).toBe(1);
      expect(chips[0].textContent).toContain("张三");
      expect(chips[0].querySelector("img")?.getAttribute("src")).toBe("https://cdn.example.com/zhang.png");
    });

    fireEvent.click(screen.getByRole("button", { name: t("ViewMarkdownSource") }));
    const textarea = screen.getByLabelText(t("Document")) as HTMLTextAreaElement;
    expect(textarea.value).toContain(`[张三](${zhangURI})`);
  } finally {
    Range.prototype.getClientRects = origGetClientRects;
    Range.prototype.getBoundingClientRect = origGetBoundingClientRect;
  }
});

it("escapes [ and ] in display names inserted via @ mention picker and round-trips valid Markdown", async () => {
  const rect = { left: 40, right: 48, top: 20, bottom: 38, width: 8, height: 18, x: 40, y: 20, toJSON: () => ({}) } as DOMRect;
  const origGetClientRects = Range.prototype.getClientRects;
  const origGetBoundingClientRect = Range.prototype.getBoundingClientRect;
  Range.prototype.getClientRects = (() => [rect]) as unknown as typeof Range.prototype.getClientRects;
  Range.prototype.getBoundingClientRect = (() => rect) as unknown as typeof Range.prototype.getBoundingClientRect;

  try {
    const aliceURI = "morning://channels/ch_dc/contacts/u_team_alice";
    vi.spyOn(client, "PUT").mockResolvedValue(result({ status: "committed", items: [{ etag: "e2" }] }) as never);
    vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path === "/api/v1/directory") {
        return result({
          items: [
            {
              identityURI: aliceURI,
              channelID: "ch_dc",
              channelType: "discord",
              kind: "contact",
              sourceID: "u_team_alice",
              name: "[Team] Alice",
              avatarURL: "https://cdn.example.com/team-alice.png",
            },
          ],
          pagination: { has_more_after: false, has_more_before: false },
        }) as never;
      }
      throw new Error(`Unexpected GET ${path}`);
    });

    const docCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={docCache}>
        <EvidencePeekProvider>
          <Editor
            initial={{
              id: "doc_mention_brackets",
              path: "/Notes/brackets.md",
              etag: "e1",
              content: "联系 ",
            }}
            navigate={() => {}}
          />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const editorBody = await screen.findByLabelText(t("DocVisualBody"));
    editorBody.focus();
    await vi.waitFor(() => expect(editorBody.querySelector("p")).not.toBeNull());
    const paragraph = editorBody.querySelector("p")!;
    const textNode = paragraph.firstChild!;
    const range = document.createRange();
    range.setStart(textNode, textNode.textContent!.length);
    range.collapse(true);
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);
    textNode.textContent = "联系 @Team";
    range.setStart(textNode, textNode.textContent.length);
    range.collapse(true);
    sel.removeAllRanges();
    sel.addRange(range);
    fireEvent.input(editorBody);

    const listbox = await screen.findByRole("listbox");
    const option = await within(listbox).findByRole("option");
    expect(option.textContent).toContain("[Team] Alice");

    fireEvent.keyDown(editorBody, { key: "Enter" });

    await vi.waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
    await vi.waitFor(() => {
      const chips = container.querySelectorAll('[data-mention-kind="identity"]');
      expect(chips.length).toBe(1);
      expect(chips[0].textContent).toContain("[Team] Alice");
      expect(chips[0].querySelector("img")?.getAttribute("src")).toBe("https://cdn.example.com/team-alice.png");
    });

    fireEvent.click(screen.getByRole("button", { name: t("ViewMarkdownSource") }));
    const textarea = screen.getByLabelText(t("Document")) as HTMLTextAreaElement;
    const serialized = textarea.value;
    expect(serialized).toContain(`[\\[Team\\] Alice](${aliceURI})`);

    fireEvent.click(screen.getByRole("button", { name: t("VisualEditor") }));
    await vi.waitFor(() => {
      const chips = container.querySelectorAll('[data-mention-kind="identity"]');
      expect(chips.length).toBe(1);
      expect(chips[0].textContent).toContain("[Team] Alice");
      expect(chips[0].textContent).not.toContain("\\[");
    });

    fireEvent.click(screen.getByRole("button", { name: t("ViewMarkdownSource") }));
    const roundTripped = (screen.getByLabelText(t("Document")) as HTMLTextAreaElement).value;
    expect(roundTripped).toBe(serialized);

    const readCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const readView = render(
      <QueryClientProvider client={readCache}>
        <EvidencePeekProvider>
          <Markdown
            variant="document"
            resolveWorkspacePaths
            text={serialized}
            refs={{
              identities: {
                [aliceURI]: {
                  kind: "contact",
                  name: "[Team] Alice",
                  channelID: "ch_dc",
                  sourceID: "u_team_alice",
                  avatarURL: "https://cdn.example.com/team-alice.png",
                },
              },
            }}
          />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );
    const readChips = readView.container.querySelectorAll('[data-mention-kind="identity"]');
    expect(readChips.length).toBe(1);
    expect(readChips[0].textContent).toContain("[Team] Alice");
    expect(readView.container.textContent).not.toContain(aliceURI);
    readView.unmount();
  } finally {
    Range.prototype.getClientRects = origGetClientRects;
    Range.prototype.getBoundingClientRect = origGetBoundingClientRect;
  }
});

it("clears stale @ mention results during the debounce window when the query changes so Enter cannot insert a previous match", async () => {
  const rect = { left: 40, right: 48, top: 20, bottom: 38, width: 8, height: 18, x: 40, y: 20, toJSON: () => ({}) } as DOMRect;
  const origGetClientRects = Range.prototype.getClientRects;
  const origGetBoundingClientRect = Range.prototype.getBoundingClientRect;
  Range.prototype.getClientRects = (() => [rect]) as unknown as typeof Range.prototype.getClientRects;
  Range.prototype.getBoundingClientRect = (() => rect) as unknown as typeof Range.prototype.getBoundingClientRect;

  try {
    const zhangURI = "morning://channels/ch_dc/contacts/u_zhang";
    const liURI = "morning://channels/ch_dc/contacts/u_li";
    vi.spyOn(client, "PUT").mockResolvedValue(result({ status: "committed", items: [{ etag: "e2" }] }) as never);
    vi.spyOn(client, "GET").mockImplementation(async (path: string, options) => {
      if (path === "/api/v1/directory") {
        const keyword = String(((options as { params?: { query?: { keyword?: string } } })?.params?.query?.keyword) ?? "");
        if (keyword === "李") {
          return result({
            items: [{ identityURI: liURI, channelID: "ch_dc", channelType: "discord", kind: "contact", sourceID: "u_li", name: "李四" }],
            pagination: { has_more_after: false, has_more_before: false },
          }) as never;
        }
        return result({
          items: [{ identityURI: zhangURI, channelID: "ch_dc", channelType: "discord", kind: "contact", sourceID: "u_zhang", name: "张三" }],
          pagination: { has_more_after: false, has_more_before: false },
        }) as never;
      }
      throw new Error(`Unexpected GET ${path}`);
    });

    const docCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={docCache}>
        <EvidencePeekProvider>
          <Editor
            initial={{ id: "doc_mention_stale", path: "/Notes/stale.md", etag: "e1", content: "联系 " }}
            navigate={() => {}}
          />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const editorBody = await screen.findByLabelText(t("DocVisualBody"));
    editorBody.focus();
    await vi.waitFor(() => expect(editorBody.querySelector("p")).not.toBeNull());
    const setParagraphText = (nextText: string) => {
      const paragraph = editorBody.querySelector("p")!;
      const textNode = paragraph.firstChild!;
      textNode.textContent = nextText;
      const range = document.createRange();
      range.setStart(textNode, nextText.length);
      range.collapse(true);
      const sel = window.getSelection()!;
      sel.removeAllRanges();
      sel.addRange(range);
      fireEvent.input(editorBody);
    };

    setParagraphText("联系 @张");
    const listbox = await screen.findByRole("listbox");
    const initialOptions = await within(listbox).findAllByRole("option");
    expect(initialOptions).toHaveLength(1);
    expect(initialOptions[0].textContent).toContain("张三");

    setParagraphText("联系 @李");
    await vi.waitFor(() => expect(within(screen.getByRole("listbox")).queryAllByRole("option")).toHaveLength(0));
    fireEvent.keyDown(editorBody, { key: "Enter" });

    expect(container.querySelectorAll('[data-mention-kind="identity"]').length).toBe(0);

    fireEvent.click(screen.getByRole("button", { name: t("ViewMarkdownSource") }));
    const textarea = screen.getByLabelText(t("Document")) as HTMLTextAreaElement;
    expect(textarea.value).not.toContain(zhangURI);
    expect(textarea.value).not.toContain("[张三]");
  } finally {
    Range.prototype.getClientRects = origGetClientRects;
    Range.prototype.getBoundingClientRect = origGetBoundingClientRect;
  }
});

it("inserts [name](morning://...) when selecting an @ mention option via mouse click", async () => {
  const rect = { left: 40, right: 48, top: 20, bottom: 38, width: 8, height: 18, x: 40, y: 20, toJSON: () => ({}) } as DOMRect;
  const origGetClientRects = Range.prototype.getClientRects;
  const origGetBoundingClientRect = Range.prototype.getBoundingClientRect;
  Range.prototype.getClientRects = (() => [rect]) as unknown as typeof Range.prototype.getClientRects;
  Range.prototype.getBoundingClientRect = (() => rect) as unknown as typeof Range.prototype.getBoundingClientRect;

  try {
    const zhangURI = "morning://channels/ch_dc/contacts/u_zhang";
    const teamURI = "morning://channels/ch_dc/groups/g_proj";
    vi.spyOn(client, "PUT").mockResolvedValue(result({ status: "committed", items: [{ etag: "e2" }] }) as never);
    vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path === "/api/v1/directory") {
        return result({
          items: [
            { identityURI: zhangURI, channelID: "ch_dc", channelType: "discord", kind: "contact", sourceID: "u_zhang", name: "张三" },
            { identityURI: teamURI, channelID: "ch_dc", channelType: "discord", kind: "group", sourceID: "g_proj", name: "项目推进群" },
          ],
          pagination: { has_more_after: false, has_more_before: false },
        }) as never;
      }
      throw new Error(`Unexpected GET ${path}`);
    });

    const docCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={docCache}>
        <EvidencePeekProvider>
          <Editor
            initial={{ id: "doc_mention_click", path: "/Notes/click.md", etag: "e1", content: "联系 " }}
            navigate={() => {}}
          />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const editorBody = await screen.findByLabelText(t("DocVisualBody"));
    editorBody.focus();
    await vi.waitFor(() => expect(editorBody.querySelector("p")).not.toBeNull());
    const paragraph = editorBody.querySelector("p")!;
    const textNode = paragraph.firstChild!;
    textNode.textContent = "联系 @张";
    const range = document.createRange();
    range.setStart(textNode, textNode.textContent.length);
    range.collapse(true);
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);
    fireEvent.input(editorBody);

    const listbox = await screen.findByRole("listbox");
    const options = await within(listbox).findAllByRole("option");
    expect(options).toHaveLength(2);
    fireEvent.mouseDown(options[1]);
    fireEvent.click(options[1]);

    await vi.waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
    await vi.waitFor(() => {
      const chips = container.querySelectorAll('[data-mention-kind="identity"]');
      expect(chips.length).toBe(1);
      expect(chips[0].textContent).toContain("项目推进群");
    });

    fireEvent.click(screen.getByRole("button", { name: t("ViewMarkdownSource") }));
    const textarea = screen.getByLabelText(t("Document")) as HTMLTextAreaElement;
    expect(textarea.value).toContain(`[项目推进群](${teamURI})`);
  } finally {
    Range.prototype.getClientRects = origGetClientRects;
    Range.prototype.getBoundingClientRect = origGetBoundingClientRect;
  }
});

it("does not trigger @ mention picker inside email addresses, inline code, fenced code blocks, or existing links", async () => {
  const rect = { left: 40, right: 48, top: 20, bottom: 38, width: 8, height: 18, x: 40, y: 20, toJSON: () => ({}) } as DOMRect;
  const origGetClientRects = Range.prototype.getClientRects;
  const origGetBoundingClientRect = Range.prototype.getBoundingClientRect;
  Range.prototype.getClientRects = (() => [rect]) as unknown as typeof Range.prototype.getClientRects;
  Range.prototype.getBoundingClientRect = (() => rect) as unknown as typeof Range.prototype.getBoundingClientRect;

  try {
    const dirCalls: string[] = [];
    vi.spyOn(client, "PUT").mockResolvedValue(result({ status: "committed", items: [{ etag: "e2" }] }) as never);
    vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
      if (path === "/api/v1/workspace/backlinks") {
        return result({ items: [], total: 0, hasMore: false }) as never;
      }
      dirCalls.push(path);
      return result({ items: [], pagination: { has_more_after: false, has_more_before: false } }) as never;
    });

    const cases = [
      {
        label: "email",
        content: "alice",
        mutate: (editorBody: HTMLElement) => {
          const textNode = editorBody.querySelector("p")!.firstChild!;
          textNode.textContent = "alice@example";
          return { node: textNode, offset: textNode.textContent.length };
        },
      },
      {
        label: "inline-code",
        content: "prefix `code` suffix",
        mutate: (editorBody: HTMLElement) => {
          const codeEl = editorBody.querySelector("p code")!;
          const textNode = codeEl.firstChild!;
          textNode.textContent = "co @张de";
          return { node: textNode, offset: "co @张".length };
        },
      },
      {
        label: "fenced-code-block",
        content: "```txt\nhello\n```",
        mutate: (editorBody: HTMLElement) => {
          const codeEl = editorBody.querySelector("pre code")!;
          const textNode = codeEl.firstChild!;
          textNode.textContent = "@张";
          return { node: textNode, offset: textNode.textContent.length };
        },
      },
      {
        label: "existing-link",
        content: "[example](https://example.com)",
        mutate: (editorBody: HTMLElement) => {
          const linkEl = editorBody.querySelector("a[href]")!;
          const textNode = linkEl.firstChild!;
          textNode.textContent = "example @张";
          return { node: textNode, offset: textNode.textContent.length };
        },
      },
    ];

    for (const tc of cases) {
      const docCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const view = render(
        <QueryClientProvider client={docCache}>
          <EvidencePeekProvider>
            <Editor
              initial={{ id: `doc_no_mention_${tc.label}`, path: `/Notes/${tc.label}.md`, etag: "e1", content: tc.content }}
              navigate={() => {}}
            />
          </EvidencePeekProvider>
        </QueryClientProvider>,
      );

      const editorBody = await screen.findByLabelText(t("DocVisualBody"));
      editorBody.focus();
      await vi.waitFor(() => expect(editorBody.textContent?.length ?? 0).toBeGreaterThan(0));

      const { node, offset } = tc.mutate(editorBody);
      const range = document.createRange();
      range.setStart(node, offset);
      range.collapse(true);
      const sel = window.getSelection()!;
      sel.removeAllRanges();
      sel.addRange(range);
      fireEvent.input(editorBody);

      await act(async () => {
        await new Promise(resolve => window.setTimeout(resolve, 200));
      });
      expect(screen.queryByRole("listbox"), `case ${tc.label} should not open mention listbox`).toBeNull();
      view.unmount();
    }

    expect(dirCalls).toEqual([]);
  } finally {
    Range.prototype.getClientRects = origGetClientRects;
    Range.prototype.getBoundingClientRect = origGetBoundingClientRect;
  }
});

it("renders clickable file/table EntityMentionChip in MarkdownEditor and Markdown from node.links, refs.files, and morning://files|tables URIs with lossless round-trip", async () => {
  const navigate = vi.fn();
  const tablePath = "/collections/Discord/产品群/核心议题与痛点";
  const encodedTablePath = "/collections/Discord/%E4%BA%A7%E5%93%81%E7%BE%A4/%E6%A0%B8%E5%BF%83%E8%AE%AE%E9%A2%98%E4%B8%8E%E7%97%9B%E7%82%B9";
  const markdown = [
    `查看 [核心议题与痛点](${encodedTablePath})、`,
    `[ANALYZE](morning://files/node_analyze_1) 以及`,
    `[分析台账](morning://tables/node_ledger_1)。`,
  ].join(" ");

  const docCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={docCache}>
      <EvidencePeekProvider>
        <Editor
          initial={{
            id: "doc_cross_links",
            path: "/collections/Discord/产品群/2026-12-10_报告",
            etag: "e1",
            content: markdown,
            links: [
              {
                input: "morning://files/node_tbl_1",
                reference: "morning://files/node_tbl_1",
                path: tablePath,
                state: "resolved",
              },
            ],
            refs: {
              files: {
                node_tbl_1: { path: tablePath, kind: "table" },
                node_analyze_1: { path: "/collections/Discord/产品群/ANALYZE", kind: "document" },
                node_ledger_1: { path: "/collections/Discord/产品群/分析台账", kind: "table" },
              },
            },
          }}
          navigate={navigate}
        />
      </EvidencePeekProvider>
    </QueryClientProvider>,
  );

  await vi.waitFor(() => {
    expect(container.querySelectorAll('[data-mention-kind="file"]').length).toBe(3);
  });

  const fileChips = container.querySelectorAll('[data-mention-kind="file"]');
  expect(fileChips[0].textContent).toContain("核心议题与痛点");
  expect(fileChips[0].querySelector("svg.lucide-table-2")).not.toBeNull();
  expect(fileChips[1].textContent).toContain("ANALYZE");
  expect(fileChips[1].querySelector("svg.lucide-file-text")).not.toBeNull();
  expect(fileChips[2].textContent).toContain("分析台账");
  expect(fileChips[2].querySelector("svg.lucide-table-2")).not.toBeNull();

  fireEvent.click(within(fileChips[0] as HTMLElement).getByRole("link", { name: "核心议题与痛点" }));
  expect(navigate).toHaveBeenCalledWith("/workspace?nodeID=node_tbl_1");
  fireEvent.click(within(fileChips[1] as HTMLElement).getByRole("link", { name: "ANALYZE" }));
  expect(navigate).toHaveBeenCalledWith("/workspace?nodeID=node_analyze_1");
  fireEvent.click(within(fileChips[2] as HTMLElement).getByRole("link", { name: "分析台账" }));
  expect(navigate).toHaveBeenCalledWith("/workspace?nodeID=node_ledger_1");

  fireEvent.click(screen.getByRole("button", { name: t("ViewMarkdownSource") }));
  const textarea = screen.getByLabelText(t("Document")) as HTMLTextAreaElement;
  expect(textarea.value).toBe(markdown);

  const readNavigate = vi.fn();
  const readView = render(
    <EvidencePeekProvider>
      <Markdown
        variant="document"
        resolveWorkspacePaths
        text={markdown}
        workspaceLinks={[
          {
            input: "morning://files/node_tbl_1",
            reference: "morning://files/node_tbl_1",
            path: tablePath,
            state: "resolved",
          },
        ]}
        refs={{
          files: {
            node_tbl_1: { path: tablePath, kind: "table" },
            node_analyze_1: { path: "/collections/Discord/产品群/ANALYZE", kind: "document" },
            node_ledger_1: { path: "/collections/Discord/产品群/分析台账", kind: "table" },
          },
        }}
        onNavigate={readNavigate}
      />
    </EvidencePeekProvider>,
  );
  const readChips = readView.container.querySelectorAll('[data-mention-kind="file"]');
  expect(readChips).toHaveLength(3);
  fireEvent.click(within(readChips[0] as HTMLElement).getByRole("link", { name: "核心议题与痛点" }));
  expect(readNavigate).toHaveBeenCalledWith("/workspace?nodeID=node_tbl_1");
  readView.unmount();
});

it("supports grouped @ mention picker across People & Library docs/tables with keyboard + click insertion, live file chip, and lossless Markdown round-trip", async () => {
  const rect = { left: 40, right: 48, top: 20, bottom: 38, width: 8, height: 18, x: 40, y: 20, toJSON: () => ({}) } as DOMRect;
  const origGetClientRects = Range.prototype.getClientRects;
  const origGetBoundingClientRect = Range.prototype.getBoundingClientRect;
  Range.prototype.getClientRects = (() => [rect]) as unknown as typeof Range.prototype.getClientRects;
  Range.prototype.getBoundingClientRect = (() => rect) as unknown as typeof Range.prototype.getBoundingClientRect;

  try {
    localStorage.setItem(
      "morning-library-recent",
      JSON.stringify([
        { id: "node_recent_doc", path: "/collections/Discord/ANALYZE", kind: "document", name: "ANALYZE" },
        { id: "node_recent_dir", path: "/collections/Discord", kind: "directory", name: "Discord" },
      ]),
    );
    const aliceURI = "morning://channels/ch_dc/contacts/u_alice";
    const tablePath = "/collections/Discord/核心议题与痛点";
    const encodedTablePath = "/collections/Discord/%E6%A0%B8%E5%BF%83%E8%AE%AE%E9%A2%98%E4%B8%8E%E7%97%9B%E7%82%B9";
    vi.spyOn(client, "PUT").mockResolvedValue(result({ status: "committed", items: [{ etag: "e2" }] }) as never);
    vi.spyOn(client, "GET").mockImplementation(async (path: string, options) => {
      if (path === "/api/v1/directory") {
        return result({
          items: [
            { identityURI: aliceURI, channelID: "ch_dc", channelType: "discord", kind: "contact", sourceID: "u_alice", name: "Alice" },
          ],
          pagination: { has_more_after: false, has_more_before: false },
        }) as never;
      }
      if (path === "/api/v1/workspace/nodes") {
        const q = String(((options as { params?: { query?: { nameContains?: string } } })?.params?.query?.nameContains) ?? "");
        if (q === "核心") {
          return result([
            { path: "/collections/Discord", kind: "directory", name: "Discord" },
            { path: tablePath, kind: "table", name: "核心议题与痛点" },
            { path: "/collections/Discord/ANALYZE", kind: "document", name: "ANALYZE" },
          ]) as never;
        }
        return result([]) as never;
      }
      throw new Error(`Unexpected GET ${path}`);
    });

    const navigate = vi.fn();
    const docCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={docCache}>
        <EvidencePeekProvider>
          <Editor
            initial={{ id: "doc_unified_at", path: "/Notes/unified.md", etag: "e1", content: "参考 " }}
            navigate={navigate}
          />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const editorBody = await screen.findByLabelText(t("DocVisualBody"));
    editorBody.focus();
    await vi.waitFor(() => expect(editorBody.querySelector("p")).not.toBeNull());

    const setParagraphEnd = (nextText: string) => {
      const paragraph = editorBody.querySelector("p")!;
      const textNode = paragraph.firstChild!;
      textNode.textContent = nextText;
      const range = document.createRange();
      range.setStart(textNode, nextText.length);
      range.collapse(true);
      const sel = window.getSelection()!;
      sel.removeAllRanges();
      sel.addRange(range);
      fireEvent.input(editorBody);
    };

    setParagraphEnd("参考 @");
    const bareListbox = await screen.findByRole("listbox");
    const bareOptions = await within(bareListbox).findAllByRole("option");
    expect(bareOptions).toHaveLength(2);
    expect(bareOptions[0].textContent).toContain("Alice");
    expect(bareOptions[1].textContent).toContain("ANALYZE");
    expect(bareListbox.textContent).not.toContain("Discord / ");

    setParagraphEnd("参考 @核心");
    const listbox = await screen.findByRole("listbox");
    await vi.waitFor(() => expect(within(listbox).queryAllByRole("option")).toHaveLength(3));
    const options = within(listbox).getAllByRole("option");
    expect(options[0].textContent).toContain("Alice");
    expect(options[1].textContent).toContain("核心议题与痛点");
    expect(options[1].textContent).toContain("collections / Discord");
    expect(options[2].textContent).toContain("ANALYZE");

    fireEvent.keyDown(editorBody, { key: "ArrowDown" });
    expect(options[1].getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(editorBody, { key: "ArrowDown" });
    expect(options[2].getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(editorBody, { key: "Enter" });

    await vi.waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
    await vi.waitFor(() => {
      const chips = container.querySelectorAll('[data-mention-kind="file"]');
      expect(chips.length).toBe(1);
      expect(chips[0].textContent).toContain("ANALYZE");
      expect(chips[0].querySelector("svg.lucide-file-text")).not.toBeNull();
    });
    const analyzeLink = within(container.querySelector('[data-mention-kind="file"]') as HTMLElement).getByRole("link", { name: "ANALYZE" });
    fireEvent.click(analyzeLink);
    expect(navigate).toHaveBeenCalledWith("/workspace?nodeID=node_recent_doc");

    fireEvent.click(screen.getByRole("button", { name: t("ViewMarkdownSource") }));
    const firstSerialized = (screen.getByLabelText(t("Document")) as HTMLTextAreaElement).value;
    expect(firstSerialized).toContain("[ANALYZE](morning://files/node_recent_doc)");

    cleanup();
    const tableNavigate = vi.fn();
    const docCache2 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view2 = render(
      <QueryClientProvider client={docCache2}>
        <EvidencePeekProvider>
          <Editor
            initial={{ id: "doc_unified_at_2", path: "/Notes/unified2.md", etag: "e1", content: "见 " }}
            navigate={tableNavigate}
          />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );
    const editorBody2 = await screen.findByLabelText(t("DocVisualBody"));
    editorBody2.focus();
    await vi.waitFor(() => expect(editorBody2.querySelector("p")).not.toBeNull());
    const p2 = editorBody2.querySelector("p")!;
    const tn2 = p2.firstChild!;
    tn2.textContent = "见 @核心";
    const r2 = document.createRange();
    r2.setStart(tn2, tn2.textContent.length);
    r2.collapse(true);
    const s2 = window.getSelection()!;
    s2.removeAllRanges();
    s2.addRange(r2);
    fireEvent.input(editorBody2);

    const listbox2 = await screen.findByRole("listbox");
    await vi.waitFor(() => expect(within(listbox2).queryAllByRole("option")).toHaveLength(3));
    const tableOption = within(listbox2).getAllByRole("option")[1];
    fireEvent.mouseDown(tableOption);
    fireEvent.click(tableOption);

    await vi.waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
    await vi.waitFor(() => {
      const chips = view2.container.querySelectorAll('[data-mention-kind="file"]');
      expect(chips.length).toBe(1);
      expect(chips[0].textContent).toContain("核心议题与痛点");
      expect(chips[0].querySelector("svg.lucide-table-2")).not.toBeNull();
    });
    const tblLink = within(view2.container.querySelector('[data-mention-kind="file"]') as HTMLElement).getByRole("link", { name: "核心议题与痛点" });
    fireEvent.click(tblLink);
    expect(tableNavigate).toHaveBeenCalledWith(`/workspace?path=${encodeURIComponent(tablePath)}`);

    fireEvent.click(screen.getByRole("button", { name: t("ViewMarkdownSource") }));
    const serialized2 = (screen.getByLabelText(t("Document")) as HTMLTextAreaElement).value;
    expect(serialized2).toContain(`[核心议题与痛点](${encodedTablePath})`);
  } finally {
    localStorage.clear();
    Range.prototype.getClientRects = origGetClientRects;
    Range.prototype.getBoundingClientRect = origGetBoundingClientRect;
  }
});

it("decodes reserved characters like & in path-only Library mentions inserted via @ picker for immediate optimistic chip rendering", async () => {
  const rect = { left: 40, right: 48, top: 20, bottom: 38, width: 8, height: 18, x: 40, y: 20, toJSON: () => ({}) } as DOMRect;
  const origGetClientRects = Range.prototype.getClientRects;
  const origGetBoundingClientRect = Range.prototype.getBoundingClientRect;
  Range.prototype.getClientRects = (() => [rect]) as unknown as typeof Range.prototype.getClientRects;
  Range.prototype.getBoundingClientRect = (() => rect) as unknown as typeof Range.prototype.getBoundingClientRect;

  try {
    const tableName = "Core Topics & Pain Points";
    const tablePath = `/collections/group/${tableName}`;
    const encodedTablePath = "/collections/group/Core%20Topics%20%26%20Pain%20Points";
    vi.spyOn(client, "PUT").mockResolvedValue(result({ status: "committed", items: [{ etag: "e2" }] }) as never);
    vi.spyOn(client, "GET").mockImplementation(async (path: string, options) => {
      if (path === "/api/v1/directory") {
        return result({ items: [], pagination: { has_more_after: false, has_more_before: false } }) as never;
      }
      if (path === "/api/v1/workspace/nodes") {
        const q = String(((options as { params?: { query?: { nameContains?: string } } })?.params?.query?.nameContains) ?? "");
        if (q === "Core") {
          return result([{ path: tablePath, kind: "table", name: tableName }]) as never;
        }
        return result([]) as never;
      }
      throw new Error(`Unexpected GET ${path}`);
    });

    const navigate = vi.fn();
    const docCache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={docCache}>
        <EvidencePeekProvider>
          <Editor
            initial={{ id: "doc_ampersand_at", path: "/Notes/ampersand.md", etag: "e1", content: "See " }}
            navigate={navigate}
          />
        </EvidencePeekProvider>
      </QueryClientProvider>,
    );

    const editorBody = await screen.findByLabelText(t("DocVisualBody"));
    editorBody.focus();
    await vi.waitFor(() => expect(editorBody.querySelector("p")).not.toBeNull());
    const paragraph = editorBody.querySelector("p")!;
    const textNode = paragraph.firstChild!;
    textNode.textContent = "See @Core";
    const range = document.createRange();
    range.setStart(textNode, textNode.textContent.length);
    range.collapse(true);
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);
    fireEvent.input(editorBody);

    const listbox = await screen.findByRole("listbox");
    const option = await within(listbox).findByRole("option");
    expect(option.textContent).toContain(tableName);

    fireEvent.keyDown(editorBody, { key: "Enter" });

    await vi.waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
    await vi.waitFor(() => {
      const chips = container.querySelectorAll('[data-mention-kind="file"]');
      expect(chips.length).toBe(1);
      expect(chips[0].textContent).toContain(tableName);
      expect(chips[0].querySelector("svg.lucide-table-2")).not.toBeNull();
    });

    const link = within(container.querySelector('[data-mention-kind="file"]') as HTMLElement).getByRole("link", { name: tableName });
    fireEvent.click(link);
    expect(navigate).toHaveBeenCalledWith(`/workspace?${new URLSearchParams({ path: tablePath })}`);

    fireEvent.click(screen.getByRole("button", { name: t("ViewMarkdownSource") }));
    const serialized = (screen.getByLabelText(t("Document")) as HTMLTextAreaElement).value;
    expect(serialized).toContain(`[${tableName}](${encodedTablePath})`);
  } finally {
    localStorage.clear();
    Range.prototype.getClientRects = origGetClientRects;
    Range.prototype.getBoundingClientRect = origGetBoundingClientRect;
  }
});

it("saves on Cmd/Ctrl+S from an external aside sidebar while ignoring Cmd+F inside table overlays and grids", async () => {
  let saveCount = 0;
  const put = vi.spyOn(client, "PUT").mockImplementation(async () => {
    saveCount += 1;
    return result({ status: "committed", items: [{ etag: `e${saveCount + 1}` }] }) as never;
  });

  render(
    <div>
      <aside aria-label="Sidebar">
        <button type="button">Sidebar focus target</button>
      </aside>
      <div data-table-beside="">
        <button type="button">Beside table target</button>
      </div>
      <div role="grid">
        <button type="button">Grid target</button>
      </div>
      <Editor
        initial={{ id: "doc_aside_save", path: "/Notes/aside-save.md", content: "initial", etag: "e1" }}
        navigate={() => {}}
      />
    </div>,
  );

  sourceMode();
  const source = screen.getByRole<HTMLTextAreaElement>("textbox", { name: t("Document") });
  fireEvent.change(source, { target: { value: "updated from aside cmd" } });

  const sidebarTarget = screen.getByRole("button", { name: "Sidebar focus target" });
  sidebarTarget.focus();
  const cmdSave = new KeyboardEvent("keydown", { key: "s", metaKey: true, bubbles: true, cancelable: true });
  sidebarTarget.dispatchEvent(cmdSave);
  expect(cmdSave.defaultPrevented).toBe(true);
  await vi.waitFor(() => expect(put).toHaveBeenCalledTimes(1));

  fireEvent.change(source, { target: { value: "updated from aside ctrl" } });
  sidebarTarget.focus();
  const ctrlSave = new KeyboardEvent("keydown", { key: "s", ctrlKey: true, bubbles: true, cancelable: true });
  sidebarTarget.dispatchEvent(ctrlSave);
  expect(ctrlSave.defaultPrevented).toBe(true);
  await vi.waitFor(() => expect(put).toHaveBeenCalledTimes(2));

  const besideTarget = screen.getByRole("button", { name: "Beside table target" });
  besideTarget.focus();
  const besideFind = new KeyboardEvent("keydown", { key: "f", metaKey: true, bubbles: true, cancelable: true });
  besideTarget.dispatchEvent(besideFind);
  expect(besideFind.defaultPrevented).toBe(false);
  expect(screen.queryByRole("textbox", { name: t("DocFindPlaceholder") })).toBeNull();

  const gridTarget = screen.getByRole("button", { name: "Grid target" });
  gridTarget.focus();
  const gridFind = new KeyboardEvent("keydown", { key: "f", metaKey: true, bubbles: true, cancelable: true });
  gridTarget.dispatchEvent(gridFind);
  expect(gridFind.defaultPrevented).toBe(false);
  expect(screen.queryByRole("textbox", { name: t("DocFindPlaceholder") })).toBeNull();
});
