import { afterEach, describe, expect, it } from "vitest";
import { ApiError, errorMessage } from "@/lib/api";
import { chooseLocale } from "./locale-state";
import { errorsChinese, errorsEnglish, translateApiError, translateWorkspaceError } from "./errors";

afterEach(() => {
  chooseLocale("");
});

describe("domain API error translation", () => {
  it("translates known domain codes in English and Simplified Chinese", () => {
    chooseLocale("en");
    expect(translateApiError("auth.key_disabled", undefined, "API key is disabled.")).toBe(errorsEnglish["auth.key_disabled"]);
    expect(translateApiError("auth.invalid_credentials", undefined, "Invalid API key.")).toBe(errorsEnglish["auth.invalid_credentials"]);
    expect(translateApiError("workspace.etag_conflict", undefined, "ETag mismatch")).toBe(errorsEnglish["workspace.etag_conflict"]);
    expect(translateApiError("file.too_large", { maxBytes: 1048576 }, "File exceeds 1048576 bytes.")).toBe("File exceeds the 1.0 MB limit.");
    expect(translateApiError("file.too_large", { maxBytes: 2147483648 }, "File exceeds 2147483648 bytes.")).toBe("File exceeds the 2.0 GB limit.");

    chooseLocale("zh-Hans");
    expect(translateApiError("auth.key_disabled", undefined, "API key is disabled.")).toBe(errorsChinese["auth.key_disabled"]);
    expect(translateApiError("auth.invalid_credentials", undefined, "Invalid API key.")).toBe(errorsChinese["auth.invalid_credentials"]);
    expect(translateApiError("workspace.etag_conflict", undefined, "ETag mismatch")).toBe(errorsChinese["workspace.etag_conflict"]);
    expect(translateApiError("file.too_large", { maxBytes: 1048576 }, "File exceeds 1048576 bytes.")).toBe("文件大小超过 1.0 MB 上限。");
    expect(translateApiError("file.too_large", { maxBytes: 2147483648 }, "File exceeds 2147483648 bytes.")).toBe("文件大小超过 2.0 GB 上限。");
  });

  it("retains outcome-unknown and no-retry guidance for plugin.updated across locales", () => {
    const err = new ApiError(
      499,
      "Canceled because the plugin was updated; outcome unknown; no retry",
      "req_upd",
      undefined,
      "plugin.updated",
    );

    chooseLocale("en");
    const en = errorMessage(err);
    expect(en).toMatch(/canceled/i);
    expect(en).toMatch(/outcome unknown/i);
    expect(en).toMatch(/no retry/i);
    expect(en).toMatch(/receipt/i);

    chooseLocale("zh-Hans");
    const zh = errorMessage(err);
    expect(zh).toContain("取消");
    expect(zh).toContain("结果未知");
    expect(zh).toContain("请勿重试");
    expect(zh).toContain("回执");
  });

  it("distinguishes storage.not_found (missing backend) from common.not_found (missing file)", () => {
    const backendMissing = new ApiError(503, "storage not found", "req_st", undefined, "storage.not_found");
    const fileMissing = new ApiError(404, "Uploaded object not found in storage.", "req_obj", undefined, "common.not_found");

    chooseLocale("en");
    expect(errorMessage(backendMissing)).toBe("Storage backend not found.");
    expect(errorMessage(fileMissing)).toBe("Uploaded object not found in storage.");

    chooseLocale("zh-Hans");
    expect(errorMessage(backendMissing)).toBe("未找到指定的存储后端。");
    expect(errorMessage(fileMissing)).toBe("Uploaded object not found in storage.");
  });

  it("translates fixed workspace state/conflict codes and preserves server diagnostics for diagnostic workspace codes", () => {
    const expired = new ApiError(400, "Request ID is too old", "req_exp", undefined, "workspace.expired_request");
    const invalidField = new ApiError(
      400,
      "groupByFieldID must reference a single-value select field",
      "req_fld",
      undefined,
      "workspace.invalid_field",
    );
    const limitExceeded = new ApiError(400, "List limit must be 1..100", "req_lim", undefined, "workspace.limit_exceeded");

    chooseLocale("en");
    expect(errorMessage(expired)).toBe(errorsEnglish["workspace.expired_request"]);
    expect(errorsEnglish["workspace.expired_request"]).not.toMatch(/start a new request|try again/i);
    expect(translateWorkspaceError("etag_conflict", "ETag mismatch")).toBe(errorsEnglish["workspace.etag_conflict"]);
    expect(translateWorkspaceError("permission_denied", "No access")).toBe(errorsEnglish["workspace.permission_denied"]);
    expect(translateWorkspaceError("ambiguous_match", "Too many rows")).toBe(errorsEnglish["workspace.ambiguous_match"]);
    expect(errorMessage(invalidField)).toBe("groupByFieldID must reference a single-value select field");
    expect(errorMessage(limitExceeded)).toBe("List limit must be 1..100");
    expect(translateWorkspaceError("invalid_field", "Date field binding must reference a date field")).toBe(
      "Date field binding must reference a date field",
    );
    expect(translateWorkspaceError("unknown_field", "Field no longer exists")).toBe("Field no longer exists");
    expect(translateWorkspaceError("invalid_cursor", "Invalid cursor")).toBe("Invalid cursor");
    expect(translateWorkspaceError("out_of_range", "Range invalid")).toBe("Range invalid");
    expect(translateWorkspaceError("unsupported_operation", "/notes/a.png is not a Markdown document")).toBe(
      "/notes/a.png is not a Markdown document",
    );
    expect(translateWorkspaceError("invalid_number", "Not a number")).toBe("Not a number");
    expect(translateWorkspaceError("unknown_option", "Option missing")).toBe("Option missing");
    expect(translateWorkspaceError("not_found", "Target path is missing")).toBe("Target path is missing");

    chooseLocale("zh-Hans");
    expect(errorMessage(expired)).toBe(errorsChinese["workspace.expired_request"]);
    expect(errorsChinese["workspace.expired_request"]).not.toContain("重新发起");
    expect(translateWorkspaceError("etag_conflict", "ETag mismatch")).toBe(errorsChinese["workspace.etag_conflict"]);
    expect(translateWorkspaceError("permission_denied", "No access")).toBe(errorsChinese["workspace.permission_denied"]);
    expect(translateWorkspaceError("ambiguous_match", "Too many rows")).toBe(errorsChinese["workspace.ambiguous_match"]);
    expect(errorMessage(invalidField)).toBe("groupByFieldID must reference a single-value select field");
    expect(errorMessage(limitExceeded)).toBe("List limit must be 1..100");
    expect(translateWorkspaceError("invalid_field", "Date field binding must reference a date field")).toBe(
      "Date field binding must reference a date field",
    );
    expect(translateWorkspaceError("unknown_field", "Field no longer exists")).toBe("Field no longer exists");
    expect(translateWorkspaceError("invalid_cursor", "Invalid cursor")).toBe("Invalid cursor");
    expect(translateWorkspaceError("out_of_range", "Range invalid")).toBe("Range invalid");
    expect(translateWorkspaceError("unsupported_operation", "/notes/a.png is not a Markdown document")).toBe(
      "/notes/a.png is not a Markdown document",
    );
    expect(translateWorkspaceError("invalid_number", "Not a number")).toBe("Not a number");
    expect(translateWorkspaceError("unknown_option", "Option missing")).toBe("Option missing");
    expect(translateWorkspaceError("not_found", "Target path is missing")).toBe("Target path is missing");
  });

  it("never renders raw placeholders when messageParams are missing", () => {
    chooseLocale("zh-Hans");
    expect(translateApiError("file.too_large", undefined, "File exceeds 2147483648 bytes.")).toBe("File exceeds 2147483648 bytes.");
    expect(translateApiError("file.too_large", {}, "File exceeds 2147483648 bytes.")).toBe("File exceeds 2147483648 bytes.");
    expect(translateApiError("file.too_large", undefined, "")).toBe("file.too_large");

    chooseLocale("en");
    expect(translateApiError("file.too_large", undefined, "")).toBe("file.too_large");
  });

  it("returns exact server English message for common.* and unknown codes", () => {
    for (const locale of ["en", "zh-Hans"] as const) {
      chooseLocale(locale);
      expect(translateApiError("common.invalid_argument", undefined, "Field 'limit' must be between 1 and 500.")).toBe(
        "Field 'limit' must be between 1 and 500.",
      );
      expect(translateApiError("common.conflict", undefined, "Channel binding already active.")).toBe(
        "Channel binding already active.",
      );
      expect(translateApiError("custom.unregistered_code", undefined, "Detailed server reason.")).toBe(
        "Detailed server reason.",
      );
    }
  });

  it("wires ApiError translation through errorMessage and supports workspace short codes", () => {
    const err = new ApiError(413, "File exceeds 4096 bytes.", "req_1", undefined, "file.too_large", { maxBytes: 4096 });
    chooseLocale("en");
    expect(errorMessage(err)).toBe("File exceeds the 4.0 KB limit.");
    expect(translateWorkspaceError("etag_conflict", "ETag mismatch")).toBe(errorsEnglish["workspace.etag_conflict"]);
    expect(translateWorkspaceError("workspace.cell_conflict", "Cell conflict")).toBe(errorsEnglish["workspace.cell_conflict"]);
    expect(translateWorkspaceError("unknown_short", "Original detail")).toBe("Original detail");

    chooseLocale("zh-Hans");
    expect(errorMessage(err)).toBe("文件大小超过 4.0 KB 上限。");
    expect(translateWorkspaceError("etag_conflict", "ETag mismatch")).toBe(errorsChinese["workspace.etag_conflict"]);
  });
});
