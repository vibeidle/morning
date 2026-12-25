// @vitest-environment jsdom
import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, client, type Message } from "./api";
import { mediaTypeForMime, uploadFile, useComposerAttachments, useComposerUploadQueue } from "./file-upload";

afterEach(() => {
  vi.restoreAllMocks();
});

describe("mediaTypeForMime", () => {
  it("maps MIME types to backend media categories", () => {
    expect(mediaTypeForMime("image/png")).toBe("image");
    expect(mediaTypeForMime("IMAGE/JPEG")).toBe("image");
    expect(mediaTypeForMime("image/webp; charset=utf-8")).toBe("image");
    expect(mediaTypeForMime("audio/mpeg")).toBe("voice");
    expect(mediaTypeForMime("audio/ogg; codecs=opus")).toBe("voice");
    expect(mediaTypeForMime("video/mp4")).toBe("video");
    expect(mediaTypeForMime("application/pdf")).toBe("file");
    expect(mediaTypeForMime("text/plain")).toBe("file");
    expect(mediaTypeForMime("")).toBe("file");
    expect(mediaTypeForMime(undefined)).toBe("file");
  });
});

describe("chat attachment upload media types", () => {
  it("sets media.type by MIME in useComposerUploadQueue", async () => {
    const cases: Array<{ name: string; mimeType: string; wantType: string }> = [
      { name: "photo.png", mimeType: "image/png", wantType: "image" },
      { name: "clip.mp3", mimeType: "audio/mpeg", wantType: "voice" },
      { name: "video.mp4", mimeType: "video/mp4", wantType: "video" },
      { name: "doc.pdf", mimeType: "application/pdf", wantType: "file" },
    ];
    let index = 0;
    vi.spyOn(client, "POST").mockImplementation((async () => {
      const current = cases[index++];
      return {
        data: {
          code: "ok",
          data: {
            ref: `media://file_0000000000e00800000000000${index}`,
            name: current.name,
            mimeType: current.mimeType,
            size: 12,
          },
        },
        response: new Response(null, { status: 200 }),
      };
    }) as never);

    const { result } = renderHook(() => useComposerUploadQueue(true, "[data-drop]"));

    for (const current of cases) {
      const file = new File(["payload"], current.name, { type: current.mimeType });
      act(() => {
        result.current.input.onChange({
          currentTarget: { files: [file], value: current.name },
        } as unknown as React.ChangeEvent<HTMLInputElement>);
      });
    }

    await waitFor(() => expect(result.current.readyMedia).toHaveLength(cases.length));
    expect(result.current.readyMedia.map((m) => [m.name, m.type])).toEqual(
      cases.map((c) => [c.name, c.wantType]),
    );
  });

  it("sets media.type by MIME in useComposerAttachments", async () => {
    vi.spyOn(client, "POST").mockResolvedValue({
      data: {
        code: "ok",
        data: {
          ref: "media://file_0000000000e008000000000099",
          name: "shot.jpg",
          mimeType: "image/jpeg",
          size: 32,
        },
      },
      response: new Response(null, { status: 200 }),
    } as never);

    let media: Message["media"] = [];
    const setMedia: React.Dispatch<React.SetStateAction<Message["media"]>> = (updater) => {
      media = typeof updater === "function" ? updater(media) : updater;
    };
    const { result } = renderHook(() => useComposerAttachments(true, setMedia, "[data-drop]"));

    const file = new File(["jpg"], "shot.jpg", { type: "image/jpeg" });
    act(() => {
      result.current.input.onChange({
        currentTarget: { files: [file], value: "shot.jpg" },
      } as unknown as React.ChangeEvent<HTMLInputElement>);
    });

    await waitFor(() => expect(media).toHaveLength(1));
    expect(media?.[0]?.type).toBe("image");
  });
});

describe("uploadFile error handling", () => {
  it("converts proxy HTML 413 response into ApiError instead of SyntaxError", async () => {
    vi.spyOn(client, "POST").mockResolvedValue({
      error: "<html><body>413 Request Entity Too Large</body></html>",
      response: new Response("<html><body>413 Request Entity Too Large</body></html>", {
        status: 413,
        statusText: "Payload Too Large",
        headers: { "Content-Type": "text/html" },
      }),
    } as never);
    const controller = new AbortController();
    const file = new File(["payload"], "huge.bin", { type: "application/octet-stream" });
    await expect(uploadFile(file, controller.signal)).rejects.toSatisfy((err: unknown) => {
      expect(err).toBeInstanceOf(ApiError);
      expect((err as ApiError).status).toBe(413);
      return true;
    });
  });

  it("converts desktop bridge HTML 413 response into ApiError and preserves AbortError", async () => {
    const prevBridge = window.morningBridge;
    try {
      window.morningBridge = {
        version: 1,
        localAdministrator: true,
        uploadBytes: vi.fn().mockResolvedValue({
          status: 413,
          statusText: "Payload Too Large",
          headers: { "content-type": "text/html" },
          body: btoa("<html>413 Request Entity Too Large</html>"),
        }),
      } as unknown as typeof window.morningBridge;
      const controller = new AbortController();
      const file = new File(["payload"], "huge.bin", { type: "application/octet-stream" });
      await expect(uploadFile(file, controller.signal)).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiError);
        expect((err as ApiError).status).toBe(413);
        return true;
      });

      const abortErr = new DOMException("Aborted", "AbortError");
      window.morningBridge = {
        version: 1,
        localAdministrator: true,
        uploadBytes: vi.fn().mockRejectedValue(abortErr),
      } as unknown as typeof window.morningBridge;
      await expect(uploadFile(file, controller.signal)).rejects.toBe(abortErr);
    } finally {
      window.morningBridge = prevBridge;
    }
  });
});
