// @vitest-environment jsdom
import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { shellText } from "@/locales/workspace";
import { ApiError, client } from "./api";
import { mediaTypeForMime, uploadDropError, uploadFile, useComposerUploadQueue } from "./file-upload";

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

  it("does not spin attaching or block drops while desktop chooseFiles is pending and aborts on unmount", async () => {
    const prevBridge = window.morningBridge;
    const toastErr = vi.spyOn(toast, "error").mockImplementation(() => "");
    let capturedSignal: AbortSignal | undefined;
    const chooseFiles = vi.fn((signal?: AbortSignal) => {
      capturedSignal = signal;
      return new Promise<{ files?: { handle: string; name: string; size: number }[]; error?: "app_moved" }>(() => {});
    });
    vi.spyOn(client, "POST").mockResolvedValue({
      data: {
        code: "ok",
        data: {
          ref: "media://file_0000000000e008000000000088",
          name: "pasted.png",
          mimeType: "image/png",
          size: 16,
        },
      },
      response: new Response(null, { status: 200 }),
    } as never);

    try {
      window.morningBridge = {
        version: 1,
        localAdministrator: true,
        chooseFiles,
        uploadBytes: vi.fn(async () => ({
          status: 200,
          statusText: "OK",
          headers: { "content-type": "application/json" },
          body: btoa(JSON.stringify({
            code: "ok",
            data: {
              ref: "media://file_0000000000e008000000000088",
              name: "pasted.png",
              mimeType: "image/png",
              size: 16,
            },
          })),
        })),
      } as unknown as typeof window.morningBridge;

      let enabled = true;
      const { result, unmount } = renderHook(() => useComposerUploadQueue(() => enabled, "[data-drop]"));

      act(() => {
        result.current.choose();
      });
      expect(chooseFiles).toHaveBeenCalledTimes(1);
      expect(result.current.attaching).toBe(false);
      expect(result.current.locked()).toBe(false);

      act(() => {
        result.current.choose();
      });
      expect(chooseFiles).toHaveBeenCalledTimes(1);

      const file = new File(["png"], "pasted.png", { type: "image/png" });
      act(() => {
        result.current.input.onChange({
          currentTarget: { files: [file], value: "pasted.png" },
        } as unknown as React.ChangeEvent<HTMLInputElement>);
      });
      await waitFor(() => expect(result.current.readyMedia).toHaveLength(1));

      expect(capturedSignal?.aborted).toBe(false);
      enabled = false;
      unmount();
      expect(capturedSignal?.aborted).toBe(true);
      expect(toastErr).not.toHaveBeenCalled();
    } finally {
      window.morningBridge = prevBridge;
    }
  });

  it("maps app_moved error from desktop chooseFiles to a localized restart message and remains reusable", async () => {
    const prevBridge = window.morningBridge;
    const toastErr = vi.spyOn(toast, "error").mockImplementation(() => "");
    const chooseFiles = vi.fn(async () => ({ error: "app_moved" as const }));
    try {
      expect(uploadDropError("app_moved")).toBe(shellText("DesktopAppMoved"));
      window.morningBridge = {
        version: 1,
        localAdministrator: true,
        chooseFiles,
      } as unknown as typeof window.morningBridge;

      const { result } = renderHook(() => useComposerUploadQueue(true, "[data-drop]"));
      act(() => {
        result.current.choose();
      });
      await waitFor(() => expect(toastErr).toHaveBeenCalledTimes(1));
      expect(result.current.attaching).toBe(false);

      act(() => {
        result.current.choose();
      });
      await waitFor(() => expect(chooseFiles).toHaveBeenCalledTimes(2));
    } finally {
      window.morningBridge = prevBridge;
    }
  });

  it("marks failed desktop one-time handle uploads non-retryable and removes only submitted IDs with removeMany", async () => {
    const prevBridge = window.morningBridge;
    vi.spyOn(toast, "error").mockImplementation(() => "");
    const uploadFileMock = vi.fn(async () => {});
    let attempt = 0;
    try {
      window.morningBridge = {
        version: 1,
        localAdministrator: true,
        channel: <T,>() => {
          attempt += 1;
          const currentAttempt = attempt;
          let emitted = false;
          return {
            close: vi.fn(),
            async *[Symbol.asyncIterator]() {
              if (emitted) return;
              emitted = true;
              if (currentAttempt === 1) {
                yield {
                  progress: 12,
                  total: 12,
                  response: {
                    status: 503,
                    statusText: "Service Unavailable",
                    headers: { "content-type": "application/json" },
                    body: btoa('{"code":"common.unavailable","message":"try again"}'),
                  },
                } as T;
                return;
              }
              yield {
                progress: 12,
                total: 12,
                response: {
                  status: 200,
                  statusText: "OK",
                  headers: { "content-type": "application/json" },
                  body: btoa(JSON.stringify({
                    code: "ok",
                    data: {
                      ref: `media://file_0000000000e00800000000000${currentAttempt}`,
                      name: `ok-${currentAttempt}.txt`,
                      mimeType: "text/plain",
                      size: 12,
                    },
                  })),
                },
              } as T;
            },
          };
        },
        chooseFiles: vi.fn()
          .mockResolvedValueOnce({ files: [{ handle: "h_once", name: "fail.png", size: 12 }] })
          .mockResolvedValueOnce({ files: [{ handle: "h_ok_1", name: "ok-2.txt", size: 12 }, { handle: "h_ok_2", name: "ok-3.txt", size: 12 }] }),
        uploadFile: uploadFileMock,
      } as unknown as typeof window.morningBridge;

      const { result } = renderHook(() => useComposerUploadQueue(true, "[data-drop]"));

      act(() => {
        result.current.choose();
      });
      await waitFor(() => expect(result.current.items).toHaveLength(1));
      await waitFor(() => expect(result.current.items[0].status).toBe("error"));
      expect(result.current.items[0].retryable).toBe(false);

      act(() => {
        result.current.retry(result.current.items[0].localID);
      });
      expect(uploadFileMock).toHaveBeenCalledTimes(1);

      act(() => {
        result.current.remove(result.current.items[0].localID);
      });
      act(() => {
        result.current.choose();
      });
      await waitFor(() => expect(result.current.readyMedia).toHaveLength(2));
      const [firstID, secondID] = result.current.items.map((item) => item.localID);
      act(() => {
        result.current.removeMany([firstID]);
      });
      expect(result.current.items.map((item) => item.localID)).toEqual([secondID]);
    } finally {
      window.morningBridge = prevBridge;
    }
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
