import { describe, expect, it } from "vitest";
import {
  ATTACHMENT_MODALITY_ORDER,
  DEFAULT_ASSUMED_REASONING_LEVELS,
  REASONING_LEVEL_ORDER,
  attachmentModalityFor,
  effectiveInputModalities,
  isAttachmentReadableByModel,
  nearestReasoningLevel,
  normalizeModelReasoningLevels,
} from "./model-capabilities";

describe("model-capabilities", () => {
  describe("REASONING_LEVEL_ORDER and nearestReasoningLevel", () => {
    it("exports canonical 7-level wire order without ultra or persistent", () => {
      expect(REASONING_LEVEL_ORDER).toEqual(["off", "minimal", "low", "medium", "high", "xhigh", "max"]);
      expect(DEFAULT_ASSUMED_REASONING_LEVELS).toEqual(["off", "low", "medium", "high"]);
    });

    it("returns exact match when supported", () => {
      expect(nearestReasoningLevel("high", ["low", "medium", "high"])).toBe("high");
      expect(nearestReasoningLevel("off", ["off", "high"])).toBe("off");
      expect(nearestReasoningLevel("max", ["low", "medium", "high", "xhigh", "max"])).toBe("max");
    });

    it("fits to nearest supported rank and breaks ties toward HIGHER rank", () => {
      expect(nearestReasoningLevel("max", ["low", "medium", "high"])).toBe("high");
      expect(nearestReasoningLevel("xhigh", ["low", "medium", "high"])).toBe("high");
      expect(nearestReasoningLevel("medium", ["low", "high"])).toBe("high");
      expect(nearestReasoningLevel("high", ["medium", "xhigh"])).toBe("xhigh");
      expect(nearestReasoningLevel("minimal", ["off", "low", "medium", "high"])).toBe("low");
      expect(nearestReasoningLevel("off", ["low", "medium", "high"])).toBe("low");
    });

    it("never auto-downgrades non-off preference to off and returns empty when no non-off candidate exists", () => {
      expect(nearestReasoningLevel("minimal", ["off"])).toBe("");
      expect(nearestReasoningLevel("low", ["off"])).toBe("");
      expect(nearestReasoningLevel("high", ["off"])).toBe("");
      expect(nearestReasoningLevel("high", [])).toBe("");
      expect(nearestReasoningLevel("", ["low", "high"])).toBe("");
      expect(nearestReasoningLevel("ultra", ["low", "high", "max"])).toBe("");
      expect(nearestReasoningLevel("persistent", ["low", "high", "max"])).toBe("");
    });
  });

  describe("normalizeModelReasoningLevels", () => {
    it("returns empty for non-thinking or missing models", () => {
      expect(normalizeModelReasoningLevels(null)).toEqual([]);
      expect(normalizeModelReasoningLevels(undefined)).toEqual([]);
      expect(normalizeModelReasoningLevels({ thinking: false, reasoningLevels: ["low", "high"] })).toEqual([]);
    });

    it("sorts, deduplicates, drops invalid values, and falls back to assumed 4 levels when thinking model has empty list", () => {
      expect(
        normalizeModelReasoningLevels({
          thinking: true,
          reasoningLevels: ["max", "low", "ultra", "xhigh", "low", "persistent"],
        }),
      ).toEqual(["low", "xhigh", "max"]);
      expect(normalizeModelReasoningLevels({ thinking: true, reasoningLevels: [] })).toEqual([
        "off",
        "low",
        "medium",
        "high",
      ]);
    });
  });

  describe("effectiveInputModalities", () => {
    it("excludes text, orders canonically, and detects assumed inputModalities", () => {
      expect(ATTACHMENT_MODALITY_ORDER).toEqual(["image", "file", "audio", "video"]);
      expect(
        effectiveInputModalities({
          inputModalities: ["text", "video", "image", "file", "audio"],
          assumed: [],
        }),
      ).toEqual({
        modalities: ["image", "file", "audio", "video"],
        assumed: false,
      });

      expect(
        effectiveInputModalities({
          inputModalities: ["text"],
          assumed: ["inputModalities"],
        }),
      ).toEqual({
        modalities: [],
        assumed: true,
      });

      expect(effectiveInputModalities(null)).toEqual({
        modalities: [],
        assumed: true,
      });
    });

    it("strips audio and video for anthropic-messages protocol matching backend media.go", () => {
      expect(
        effectiveInputModalities(
          {
            inputModalities: ["text", "image", "file", "audio", "video"],
            assumed: [],
          },
          "anthropic-messages",
        ),
      ).toEqual({
        modalities: ["image", "file"],
        assumed: false,
      });

      expect(
        effectiveInputModalities(
          {
            inputModalities: ["text", "image", "file", "audio", "video"],
            assumed: [],
          },
          "google-gemini",
        ),
      ).toEqual({
        modalities: ["image", "file", "audio", "video"],
        assumed: false,
      });
    });
  });

  describe("attachmentModalityFor and isAttachmentReadableByModel", () => {
    it("maps MIME types and media types, normalizing case and MIME parameters", () => {
      expect(attachmentModalityFor({ mimeType: "image/png" })).toBe("image");
      expect(attachmentModalityFor({ mimeType: "IMAGE/WEBP; charset=binary" })).toBe("image");
      expect(attachmentModalityFor({ type: "image" })).toBe("image");
      expect(attachmentModalityFor({ type: "sticker" })).toBe("image");
      expect(attachmentModalityFor({ mimeType: "application/pdf" })).toBe("file");
      expect(attachmentModalityFor({ mimeType: "APPLICATION/PDF; name=report.pdf" })).toBe("file");
      expect(attachmentModalityFor({ mimeType: "audio/mpeg" })).toBe("audio");
      expect(attachmentModalityFor({ type: "voice" })).toBe("audio");
      expect(attachmentModalityFor({ mimeType: "video/mp4" })).toBe("video");
      expect(attachmentModalityFor({ type: "video" })).toBe("video");
      expect(attachmentModalityFor({ media: { type: "image", mimeType: "image/jpeg" } })).toBe("image");

      expect(attachmentModalityFor({ mimeType: "text/plain" })).toBeNull();
      expect(attachmentModalityFor({ mimeType: "text/csv" })).toBeNull();
      expect(attachmentModalityFor({ mimeType: "application/zip" })).toBeNull();
      expect(attachmentModalityFor({ mimeType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document" })).toBeNull();
      expect(attachmentModalityFor({ type: "file", mimeType: "" })).toBeNull();
      expect(attachmentModalityFor({})).toBeNull();
    });

    it("reports readability and exact unread reason across model capabilities and protocols", () => {
      const visionPdfModel = { inputModalities: ["text", "image", "file"], assumed: [] };
      const textOnlyModel = { inputModalities: ["text"], assumed: [] };
      const unconfiguredModel = { inputModalities: ["text"], assumed: ["inputModalities"] };
      const omniModel = { inputModalities: ["text", "image", "file", "audio", "video"], assumed: [] };

      expect(isAttachmentReadableByModel({ mimeType: "image/png" }, visionPdfModel)).toEqual({
        readable: true,
        modality: "image",
        reason: null,
      });
      expect(isAttachmentReadableByModel({ mimeType: "application/pdf" }, visionPdfModel)).toEqual({
        readable: true,
        modality: "file",
        reason: null,
      });
      expect(isAttachmentReadableByModel({ mimeType: "audio/mp3" }, visionPdfModel)).toEqual({
        readable: false,
        modality: "audio",
        reason: "unsupported_modality",
      });
      expect(isAttachmentReadableByModel({ mimeType: "text/plain" }, visionPdfModel)).toEqual({
        readable: false,
        modality: null,
        reason: "unsupported_file_type",
      });

      expect(isAttachmentReadableByModel({ mimeType: "image/png" }, textOnlyModel)).toEqual({
        readable: false,
        modality: "image",
        reason: "unsupported_modality",
      });

      expect(isAttachmentReadableByModel({ mimeType: "image/png" }, unconfiguredModel)).toEqual({
        readable: false,
        modality: "image",
        reason: "unconfigured",
      });
      expect(isAttachmentReadableByModel({ mimeType: "text/plain" }, unconfiguredModel)).toEqual({
        readable: false,
        modality: null,
        reason: "unsupported_file_type",
      });

      expect(isAttachmentReadableByModel({ mimeType: "audio/wav" }, omniModel, "anthropic-messages")).toEqual({
        readable: false,
        modality: "audio",
        reason: "unsupported_modality",
      });
      expect(isAttachmentReadableByModel({ mimeType: "video/mp4" }, omniModel, "anthropic-messages")).toEqual({
        readable: false,
        modality: "video",
        reason: "unsupported_modality",
      });
      expect(isAttachmentReadableByModel({ mimeType: "audio/wav" }, omniModel, "google-gemini")).toEqual({
        readable: true,
        modality: "audio",
        reason: null,
      });
    });
  });
});
