// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FilePreviewDrawer } from "@/components/files/file-preview-drawer";
import { BacklinksSection, buildBacklinkHref } from "@/components/workspace/backlinks-section";
import { DocumentEditor } from "@/components/workspace/document";
import { client, type FileItem } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { shellText } from "@/locales/workspace";

function ok(data: unknown) {
  return {
    data: { code: "ok", data },
    response: new Response(JSON.stringify({ code: "ok", data }), {
      status: 200,
      headers: { "content-type": "application/json" },
    }),
  } as never;
}

function makeQueryClient() {
  return new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
}

describe("Wave 3 BacklinksSection and Document/File integrations", () => {
  beforeEach(() => {
    chooseLocale("en");
    vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  });

  afterEach(() => {
    cleanup();
    chooseLocale("");
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("loads paginated backlinks, collapses/expands, and navigates to documents and table rows", async () => {
    expect(buildBacklinkHref({ sourceKind: "document", sourceNodeID: "node_doc1" })).toBe("/workspace?nodeID=node_doc1");
    expect(buildBacklinkHref({ sourceKind: "row", sourceNodeID: "node_tbl1", sourceRowID: "row_1" })).toBe(
      "/workspace?nodeID=node_tbl1&row=row_1",
    );

    const requests: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "GET").mockImplementation(async (endpoint, options) => {
      if (endpoint === "/api/v1/workspace/backlinks") {
        const q = ((options as { params?: { query?: Record<string, unknown> } } | undefined)?.params?.query ?? {}) as Record<string, unknown>;
        requests.push(q);
        if (q.after === "cur_1") {
          return ok({
            items: [
              {
                sourceKind: "row",
                sourceNodeID: "node_tasks",
                sourcePath: "/Ops/Tasks",
                sourceTitle: "Tasks",
                sourceRowID: "row_99",
                sourceRowTitle: "Ship Wave 3",
                sourceFieldName: "Spec",
                referenceKind: "relation",
                excerpt: "Status: Active",
                updatedAt: "2026-12-30T10:00:00Z",
              },
            ],
            total: 2,
            hasMore: false,
          });
        }
        return ok({
          items: [
            {
              sourceKind: "document",
              sourceNodeID: "node_overview",
              sourcePath: "/Wiki/Overview",
              sourceTitle: "Overview",
              referenceKind: "link",
              excerpt: "Links directly to the architecture spec.",
              updatedAt: "2026-12-31T08:00:00Z",
            },
          ],
          total: 2,
          hasMore: true,
          nextAfter: "cur_1",
        });
      }
      return ok({});
    });

    const navigated: string[] = [];
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <BacklinksSection targetKind="node" targetID="node_target" onNavigate={(href) => navigated.push(href)} />
      </QueryClientProvider>,
    );

    const section = await screen.findByRole("region", { name: shellText("Backlinks") });
    await waitFor(() => expect(within(section).getByText("· 2")).toBeTruthy());
    expect(within(section).getByText("Overview")).toBeTruthy();
    expect(within(section).getByText("Links directly to the architecture spec.")).toBeTruthy();

    fireEvent.click(within(section).getByRole("button", { name: /Overview/ }));
    expect(navigated).toEqual(["/workspace?nodeID=node_overview"]);

    fireEvent.click(within(section).getByRole("button", { name: shellText("More") }));
    await waitFor(() => expect(within(section).getByText("Ship Wave 3 · Tasks")).toBeTruthy());
    expect(within(section).getByText(`${shellText("BacklinksRefRelation")} · Spec`)).toBeTruthy();

    fireEvent.click(within(section).getByRole("button", { name: /Ship Wave 3 · Tasks/ }));
    expect(navigated).toEqual(["/workspace?nodeID=node_overview", "/workspace?nodeID=node_tasks&row=row_99"]);

    const toggleBtn = within(section).getByRole("button", { name: new RegExp(shellText("Backlinks")) });
    fireEvent.click(toggleBtn);
    expect(within(section).queryByText("Overview")).toBeNull();
    fireEvent.click(toggleBtn);
    expect(within(section).getByText("Overview")).toBeTruthy();
    expect(requests).toHaveLength(2);
    expect(requests[1].after).toBe("cur_1");
  });

  it("shows error retry state when backlinks request fails and recovers on retry", async () => {
    let attempts = 0;
    vi.spyOn(client, "GET").mockImplementation(async (endpoint) => {
      if (endpoint === "/api/v1/workspace/backlinks") {
        attempts++;
        if (attempts === 1) {
          return {
            error: { message: "Temporary error" },
            response: new Response(JSON.stringify({ message: "Temporary error" }), { status: 500 }),
          } as never;
        }
        return ok({ items: [], total: 0, hasMore: false });
      }
      return ok({});
    });

    render(
      <QueryClientProvider client={makeQueryClient()}>
        <BacklinksSection targetKind="node" targetID="node_err" />
      </QueryClientProvider>,
    );

    expect(await screen.findByText(shellText("BacklinksLoadError"))).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: shellText("Retry") }));
    expect(await screen.findByText(shellText("NoBacklinks"))).toBeTruthy();
    expect(attempts).toBe(2);
  });

  it("renders BacklinksSection inside DocumentEditor and FilePreviewDrawer", async () => {
    const requestedKinds: string[] = [];
    vi.spyOn(client, "GET").mockImplementation(async (endpoint, options) => {
      if (endpoint === "/api/v1/workspace/backlinks") {
        const q = ((options as { params?: { query?: Record<string, unknown> } } | undefined)?.params?.query ?? {}) as Record<string, unknown>;
        requestedKinds.push(`${String(q.targetKind)}:${String(q.targetID)}`);
        if (q.targetKind === "file") {
          return ok({
            items: [
              {
                sourceKind: "row",
                sourceNodeID: "node_assets",
                sourcePath: "/Media/Assets",
                sourceTitle: "Assets",
                sourceRowID: "row_5",
                sourceRowTitle: "Hero Banner",
                sourceFieldName: "Attachments",
                referenceKind: "attachment",
                excerpt: "Attachments",
                updatedAt: "2026-12-31T08:00:00Z",
              },
            ],
            total: 1,
            hasMore: false,
          });
        }
        return ok({
          items: [
            {
              sourceKind: "document",
              sourceNodeID: "node_ref",
              sourcePath: "/Docs/Ref",
              sourceTitle: "Ref Doc",
              referenceKind: "link",
              excerpt: "Mentioned here.",
              updatedAt: "2026-12-31T08:00:00Z",
            },
          ],
          total: 1,
          hasMore: false,
        });
      }
      return ok({});
    });

    const qc = makeQueryClient();
    const { unmount } = render(
      <QueryClientProvider client={qc}>
        <DocumentEditor
          initial={{
            id: "node_doc_target",
            path: "/Docs/Target",
            kind: "document",
            etag: "etag_1",
            content: "# Target\n",
            description: "",
            tags: [],
            updatedAt: "2026-12-31T08:00:00Z",
          }}
          readOnly
          renderHeader={() => null}
          navigate={() => {}}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Ref Doc")).toBeTruthy();
    expect(requestedKinds).toContain("node:node_doc_target");
    unmount();

    const file: FileItem = {
      id: "file_banner_1",
      name: "banner.png",
      ext: ".png",
      mimeType: "image/png",
      size: 2048,
      status: "success",
      originKind: "local",
      createdAt: "2026-12-31T08:00:00Z",
    };
    render(
      <QueryClientProvider client={makeQueryClient()}>
        <FilePreviewDrawer file={file} onClose={() => {}} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Hero Banner · Assets")).toBeTruthy();
    expect(requestedKinds).toContain("file:file_banner_1");
  });
});
