import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { shellText as t } from "@/locales/workspace";
import Markdown from "@/components/markdown";
import { DocumentFile } from "./document-file";

const id = "file_0000000000e008000000000000";
const ref = (name: string) => `media://${id}/${encodeURIComponent(name)}`;

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("renders a standalone file card but keeps prose links inline in read views", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(null, { status: 404 })));
  const url = ref("Q4 review.pdf");
  render(<Markdown text={`See [the source](${url}).\n\n[Q4 review.pdf](${url})\n\n![Cover](${ref("cover.png")})`} variant="document" resolveWorkspacePaths onNavigate={() => {}} />);
  expect(screen.getByRole("link", { name: "the source" }).getAttribute("href")).toBe(`/files/${id}/Q4%20review.pdf`);
  expect(await screen.findByText(`${t("DocFileUnavailable")} · Q4 review.pdf`)).toBeTruthy();
  expect(await screen.findByText(`${t("DocFileUnavailable")} · Cover`)).toBeTruthy();
  expect(screen.queryByRole("img")).toBeNull();
});

it("uses Open and Download when the PDF request redirects instead of following it in a frame", async () => {
  const fetch = vi.fn().mockResolvedValueOnce(new Response(null, { headers: { "Content-Type": "application/pdf", "Content-Length": "96" } }))
    .mockResolvedValueOnce(Response.redirect("https://objects.example.test/signed"));
  vi.stubGlobal("fetch", fetch);
  const { container } = render(<DocumentFile reference={ref("review.pdf")} label="Review" />);
  fireEvent.click(await screen.findByRole("button", { name: t("Preview") }));
  expect((await screen.findByRole("link", { name: t("DocOpenFile") })).getAttribute("href")).toBe(`/files/${id}/review.pdf`);
  expect(screen.getByRole("link", { name: t("DocDownload") }).getAttribute("download")).toBe("review.pdf");
  expect(container.querySelector("iframe")).toBeNull();
  expect(fetch.mock.calls[1]).toEqual([`/files/${id}?disposition=inline`, expect.objectContaining({ redirect: "manual", headers: { Range: "bytes=0-0" } })]);
});

it("reads CSV as text and limits preview to 200 logical records", async () => {
  const csv = ['"two\nlines",first', ...Array.from({ length: 201 }, (_, index) => `record-${index + 2},${index + 2}`)].join("\n");
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(new Response(null, { headers: { "Content-Type": "text/csv; charset=utf-8", "Content-Length": String(csv.length) } })).mockResolvedValueOnce(new Response(csv)));
  const { container } = render(<DocumentFile reference={ref("sheet.csv")} label="Sheet" />);
  fireEvent.click(await screen.findByRole("button", { name: t("Preview") }));
  expect(await screen.findByText(/record-200,200/)).toBeTruthy();
  expect(container.querySelector("pre")?.textContent).toContain('"two\nlines",first');
  expect(container.querySelector("pre")?.textContent).not.toContain("record-201");
});

it("does not fetch or preview text over one MiB", async () => {
  const fetch = vi.fn().mockResolvedValue(new Response(null, { headers: { "Content-Type": "text/plain", "Content-Length": String(1024 ** 2 + 1) } }));
  vi.stubGlobal("fetch", fetch);
  render(<DocumentFile reference={ref("long.txt")} label="Long text" />);
  expect(await screen.findByText("text/plain · 1.0 MB")).toBeTruthy();
  expect(screen.queryByRole("button", { name: t("Preview") })).toBeNull();
  expect(fetch).toHaveBeenCalledTimes(1);
});

it.each(["audio", "video"])("expands a native %s player", async kind => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(new Response(null, { headers: { "Content-Type": `${kind}/mp4`, "Content-Length": "1" } })).mockResolvedValueOnce(new Response(null, { headers: { "Content-Type": `${kind}/mp4` } })));
  const { container } = render(<DocumentFile reference={ref("track.mp4")} label="Track" />);
  fireEvent.click(await screen.findByRole("button", { name: t("Preview") }));
  await screen.findByLabelText("track.mp4");
  expect(container.querySelector(`${kind}[controls]`)?.getAttribute("src")).toBe(`/files/${id}/track.mp4`);
});

it.each(["audio", "video"])("uses Open and Download when a %s GET redirects", async kind => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(new Response(null, { headers: { "Content-Type": `${kind}/mp4`, "Content-Length": "1" } }))
    .mockResolvedValueOnce(new Response(null, { status: 302, headers: { Location: "https://objects.example.test/playable" } })));
  const { container } = render(<DocumentFile reference={ref("track.mp4")} label="Track" />);
  fireEvent.click(await screen.findByRole("button", { name: t("Preview") }));
  expect(await screen.findByRole("link", { name: t("DocOpenFile") })).toBeTruthy();
  expect(screen.getByRole("link", { name: t("DocDownload") })).toBeTruthy();
  expect(container.querySelector(`${kind}[src]`)).toBeNull();
});

it("recognizes PDF MIME prefix with charset parameters and shows truncation / size notices", async () => {
  const fetchMock = vi.fn()
    .mockResolvedValueOnce(new Response(null, { headers: { "Content-Type": "application/pdf; charset=binary", "Content-Length": "128" } }))
    .mockResolvedValueOnce(new Response(null, { headers: { "Content-Type": "application/pdf; charset=binary", "Content-Disposition": "inline" } }));
  vi.stubGlobal("fetch", fetchMock);
  const { container } = render(<DocumentFile reference={ref("spec.pdf")} label="Spec" />);
  expect(await screen.findByText(`${t("DocPDF")} · 128 B`)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: t("Preview") }));
  expect(await screen.findByTitle("spec.pdf")).toBeTruthy();
  expect(container.querySelector("iframe")?.getAttribute("src")).toBe(`/files/${id}?disposition=inline`);
});

it("shows CSV 200-row truncation notice and >1 MiB text preview limit notice", async () => {
  const csv = Array.from({ length: 205 }, (_, i) => `row-${i + 1},${i + 1}`).join("\n");
  vi.stubGlobal("fetch", vi.fn()
    .mockResolvedValueOnce(new Response(null, { headers: { "Content-Type": "text/csv", "Content-Length": String(csv.length) } }))
    .mockResolvedValueOnce(new Response(csv)));
  render(<DocumentFile reference={ref("big.csv")} label="Big CSV" />);
  fireEvent.click(await screen.findByRole("button", { name: t("Preview") }));
  expect(await screen.findByText(t("DocCsvTruncated"))).toBeTruthy();
  cleanup();

  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(null, { headers: { "Content-Type": "text/plain", "Content-Length": String(1024 * 1024 + 50) } })));
  render(<DocumentFile reference={ref("huge.txt")} label="Huge" />);
  expect(await screen.findByText(t("DocFileTooLargePreview"))).toBeTruthy();
});
