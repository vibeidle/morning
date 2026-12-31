// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { FilePreviewDrawer, fileOriginLabel } from "@/components/files/file-preview-drawer";
import type { FileItem } from "@/lib/api";
import { filesText } from "@/locales/files";
import { chooseLocale } from "@/locales/locale-state";

beforeEach(() => chooseLocale("en"));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  chooseLocale("");
});

it("shows the too-large preview state when the streamed text body exceeds the limit", async () => {
  const oversizedChunk = new Uint8Array(1024 * 1024 + 16);
  vi.stubGlobal("fetch", vi.fn(async () => new Response(oversizedChunk, {
    status: 200,
    headers: { "Content-Type": "text/plain" },
  })));
  const file: FileItem = {
    id: "file_big_txt",
    name: "big.txt",
    ext: ".txt",
    mimeType: "text/plain",
    status: "success",
  };
  render(<FilePreviewDrawer file={file} onClose={() => {}} onDelete={async () => {}} />);
  expect(await screen.findByText(filesText.fileTooLargeToPreview)).toBeTruthy();
  expect(screen.queryByText(filesText.previewUnavailable)).toBeNull();
});

it("ignores ArrowDown stepping when focus is inside a preformatted preview block", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => new Response("line 1\nline 2", {
    status: 200,
    headers: { "Content-Type": "text/plain" },
  })));
  const onStep = vi.fn();
  const file: FileItem = {
    id: "file_txt",
    name: "notes.txt",
    ext: ".txt",
    mimeType: "text/plain",
    status: "success",
  };
  render(<FilePreviewDrawer file={file} onClose={() => {}} onDelete={async () => {}} onStep={onStep} />);
  const pre = (await screen.findByText(/line 1/)).closest("pre")!;
  fireEvent.keyDown(pre, { key: "ArrowDown" });
  expect(onStep).not.toHaveBeenCalled();

  const drawer = screen.getByRole("region", { name: "notes.txt" });
  fireEvent.keyDown(drawer, { key: "ArrowDown" });
  expect(onStep).toHaveBeenCalledWith("next");
});

it("omits global delete controls when onDelete is not provided and supports onRemoveFromCell + gallery switching", () => {
  const onRemoveFromCell = vi.fn();
  const onSelectIndex = vi.fn();
  const items: FileItem[] = [
    { id: "file_1", name: "photo1.png", ext: ".png", mimeType: "image/png", size: 2048, status: "success" },
    { id: "file_2", name: "missing.pdf", ext: ".pdf", mimeType: "application/pdf", size: 0, status: "missing" as FileItem["status"] },
  ];

  const { rerender } = render(
    <FilePreviewDrawer
      file={items[0]}
      items={items}
      activeIndex={0}
      onSelectIndex={onSelectIndex}
      onRemoveFromCell={onRemoveFromCell}
      onClose={() => {}}
      overlay
    />,
  );

  expect(screen.queryByRole("button", { name: filesText.deleteMenu })).toBeNull();
  expect(screen.getByTestId("preview-gallery-counter").textContent).toBe("1 / 2");

  const drawer = screen.getByRole("region", { name: "photo1.png" });
  fireEvent.keyDown(drawer, { key: "ArrowRight" });
  expect(onSelectIndex).toHaveBeenCalledWith(1);

  fireEvent.click(screen.getByRole("button", { name: filesText.removeFromCell }));
  expect(onRemoveFromCell).toHaveBeenCalledTimes(1);

  rerender(
    <FilePreviewDrawer
      file={items[1]}
      items={items}
      activeIndex={1}
      onSelectIndex={onSelectIndex}
      onRemoveFromCell={onRemoveFromCell}
      onClose={() => {}}
      overlay
    />,
  );
  expect(screen.getByText(filesText.missingFilePreview)).toBeTruthy();
  expect(screen.queryByRole("button", { name: filesText.deleteMenu })).toBeNull();
});

it("resolves fileOriginLabel for local, channel, and legacy unknown rows and displays image pixel dimensions on load", () => {
  const channels = [{ id: "ch_feishu", name: "Feishu Ops", platform: "feishu" }] as never;
  expect(fileOriginLabel({ originKind: "local" }, channels)).toBe(filesText.sourceLocal);
  expect(fileOriginLabel({ originKind: "channel", originChannelID: "ch_feishu" }, channels)).toBe("Feishu Ops");
  expect(fileOriginLabel({ originKind: "" }, channels)).toBe(filesText.sourceUnknown);
  expect(fileOriginLabel({}, channels)).toBe(filesText.sourceUnknown);

  const imgFile: FileItem = {
    id: "file_img_dim",
    name: "banner.png",
    ext: ".png",
    mimeType: "image/png",
    size: 4096,
    status: "success",
    originKind: "channel",
    originChannelID: "ch_feishu",
    createdAt: "2026-12-31T08:00:00Z",
  };
  render(<FilePreviewDrawer file={imgFile} channels={channels} onClose={() => {}} />);

  expect(screen.getByText("Feishu Ops")).toBeTruthy();
  const img = screen.getByRole("img", { name: "banner.png" });
  Object.defineProperty(img, "naturalWidth", { configurable: true, value: 1920 });
  Object.defineProperty(img, "naturalHeight", { configurable: true, value: 1080 });
  fireEvent.load(img);
  expect(screen.getByText("1920 × 1080")).toBeTruthy();
  expect(screen.getByText(filesText.dimensions)).toBeTruthy();
});
