// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { MediaView } from "./conversation/media/media-view";

afterEach(() => {
  cleanup();
});

describe("MediaView video lightbox dimensions", () => {
  it("reserves known width, height, preload, and aspect ratio on <video> before loadedmetadata", () => {
    render(
      <MediaView
        media={{
          url: "media://file_0000000000e008000000000000.mp4",
          type: "video",
          name: "compressed.mp4",
          width: 1920,
          height: 1080,
        }}
      />,
    );

    fireEvent.click(screen.getByRole("button"));

    const video = document.querySelector("video");
    expect(video).not.toBeNull();
    expect(video?.getAttribute("width")).toBe("1920");
    expect(video?.getAttribute("height")).toBe("1080");
    expect(video?.getAttribute("preload")).toBe("auto");
    expect(video?.style.aspectRatio).toBe("1920 / 1080");
    expect(video?.style.width).toContain("min(");
    expect(video?.style.width).toContain("1920px");

    const closeBtn = screen.getByRole("button", { name: /^(关闭|Close)$/ });
    expect(closeBtn.style.right).toBe("calc(1rem + var(--mygo-titlebar-inset-right, 0px))");
  });

  it("degrades cleanly when video dimensions are missing or non-positive", () => {
    render(
      <MediaView
        media={{
          url: "media://file_0000000000e008000000000001.mp4",
          type: "video",
          name: "unknown-dim.mp4",
          width: 0,
          height: 0,
        }}
      />,
    );

    fireEvent.click(screen.getByRole("button"));

    const video = document.querySelector("video");
    expect(video).not.toBeNull();
    expect(video?.getAttribute("width")).toBeNull();
    expect(video?.getAttribute("height")).toBeNull();
    expect(video?.getAttribute("preload")).toBe("auto");
    expect(video?.style.aspectRatio).toBe("");
  });
});
