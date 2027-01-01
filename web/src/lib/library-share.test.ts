import { describe, expect, it } from "vitest";
import {
  isInternalDesktopOrigin,
  libraryLink,
  shareableFileURL,
  shareableHeadingAnchorURL,
  shareableLibraryURL,
} from "./library";
import { extractMorningURIs, findBareMorningURIs } from "./library-refs";

describe("desktop canonical morning:// shareable links", () => {
  it("detects embedded desktop origins while keeping normal web origins unchanged", () => {
    expect(isInternalDesktopOrigin("mygo://localhost")).toBe(true);
    expect(isInternalDesktopOrigin("http://mygo.localhost")).toBe(true);
    expect(isInternalDesktopOrigin("MYGO://LOCALHOST")).toBe(true);
    expect(isInternalDesktopOrigin("https://morning.example.com")).toBe(false);
    expect(isInternalDesktopOrigin("http://localhost:5173")).toBe(false);
  });

  it("emits canonical morning:// URIs on desktop origins (using morning://files for table nodes) and round-trips through libraryLink", () => {
    for (const desktopOrigin of ["mygo://localhost", "http://mygo.localhost"]) {
      const docURI = shareableLibraryURL({ id: "doc_1", kind: "document", path: "/Notes/Spec.md" }, desktopOrigin);
      expect(docURI).toBe("morning://files/doc_1");
      expect(docURI).not.toContain("mygo://");
      expect(libraryLink(docURI)).toBe("/library?nodeID=doc_1");

      const tableURI = shareableLibraryURL({ id: "tbl_1", kind: "table" }, desktopOrigin);
      expect(tableURI).toBe("morning://files/tbl_1");
      expect(libraryLink(tableURI)).toBe("/library?nodeID=tbl_1");

      const viewURI = shareableLibraryURL({ id: "tbl_1", kind: "table", view: "view_sales" }, desktopOrigin);
      expect(viewURI).toBe("morning://library?nodeID=tbl_1&view=view_sales");
      expect(viewURI).not.toContain("morning://tables/");
      expect(libraryLink(viewURI)).toBe("/library?nodeID=tbl_1&view=view_sales");
      expect(findBareMorningURIs(`See ${viewURI}`).map((item) => item.uri)).toEqual([viewURI]);

      const viewHashURI = shareableLibraryURL({ id: "tbl_1", kind: "table", view: "view_sales", hash: "sec-1" }, desktopOrigin);
      expect(viewHashURI).toBe("morning://library?nodeID=tbl_1&view=view_sales#sec-1");
      expect(libraryLink(viewHashURI)).toBe("/library?nodeID=tbl_1&view=view_sales#sec-1");
      expect(findBareMorningURIs(`See ${viewHashURI}`).map((item) => item.uri)).toEqual([viewHashURI]);

      const rowURI = shareableLibraryURL({ id: "tbl_1", kind: "table", row: "row_42" }, desktopOrigin);
      expect(rowURI).toBe("morning://tables/tbl_1/rows/row_42");
      expect(libraryLink(rowURI)).toBe("/library?nodeID=tbl_1&row=row_42");

      const pathURI = shareableLibraryURL({ path: "/Notes/Q4 Plan.md" }, desktopOrigin);
      expect(pathURI).toBe("morning://library?path=%2FNotes%2FQ4+Plan.md");
      expect(libraryLink(pathURI)).toBe("/library?path=%2FNotes%2FQ4+Plan.md");

      const fileURI = shareableFileURL("file_abc", desktopOrigin);
      expect(fileURI).toBe("morning://uploads/file_abc");
      expect(fileURI).not.toContain("mygo://");
      expect(libraryLink(fileURI)).toBe("/files/file_abc");
    }

    expect(libraryLink("morning://tables/tbl_1")).toBe("/library?nodeID=tbl_1");
    expect(libraryLink("morning://tables/tbl_1/views/view_sales")).toBe("/library?nodeID=tbl_1&view=view_sales");
    expect(libraryLink("morning://library?nodeID=tbl_1&view=v2&ignored=evil")).toBe("/library?nodeID=tbl_1&view=v2");
    expect(libraryLink("morning://library?ignored=only")).toBeUndefined();
  });

  it("formats heading anchors as morning://library?...#<hash> on desktop origins, preserves hashes, and rejects unsafe app paths", () => {
    for (const desktopOrigin of ["mygo://localhost", "http://mygo.localhost"]) {
      const docAnchor = shareableHeadingAnchorURL("doc-h-0", `${desktopOrigin}/library?nodeID=doc_1`);
      expect(docAnchor).toBe("morning://library?nodeID=doc_1#doc-h-0");
      expect(docAnchor).not.toContain("mygo://");
      expect(docAnchor).not.toContain("morning://files/");
      expect(libraryLink(docAnchor)).toBe("/library?nodeID=doc_1#doc-h-0");
      expect(findBareMorningURIs(`See ${docAnchor}`).map((item) => item.uri)).toEqual([docAnchor]);

      const viewAnchor = shareableHeadingAnchorURL("doc-h-2", `${desktopOrigin}/library?nodeID=tbl_1&view=v1`);
      expect(viewAnchor).toBe("morning://library?nodeID=tbl_1&view=v1#doc-h-2");
      expect(libraryLink(viewAnchor)).toBe("/library?nodeID=tbl_1&view=v1#doc-h-2");

      const pathAnchor = shareableHeadingAnchorURL("doc-h-3", `${desktopOrigin}/library?path=%2FNotes%2FSpec.md`);
      expect(pathAnchor).toBe("morning://library?path=%2FNotes%2FSpec.md#doc-h-3");
      expect(libraryLink(pathAnchor)).toBe("/library?path=%2FNotes%2FSpec.md#doc-h-3");

      const runAnchor = shareableHeadingAnchorURL("doc-h-1", `${desktopOrigin}/runs/run_123?tab=report`);
      expect(runAnchor).toBe("morning://app/runs/run_123?tab=report#doc-h-1");
      expect(runAnchor).not.toContain("mygo://");
      expect(libraryLink(runAnchor)).toBe("/runs/run_123?tab=report#doc-h-1");
    }

    expect(
      shareableHeadingAnchorURL("doc-h-1", "https://morning.example.com/runs/run_123?tab=report"),
    ).toBe("https://morning.example.com/runs/run_123?tab=report#doc-h-1");

    expect(libraryLink("morning://app/../etc/passwd")).toBeUndefined();
    expect(libraryLink("morning://app/%2e%2e/etc/passwd")).toBeUndefined();
    expect(libraryLink("morning://app//evil.com/path")).toBeUndefined();
    expect(libraryLink("morning://app/")).toBeUndefined();
  });

  it("scans bare view, library, upload, and app morning:// URIs for linkification without polluting /api/v1/refs", () => {
    const sample = [
      "View: morning://tables/tbl_1/views/v1",
      "Library: morning://library?path=%2FNotes%2FA.md",
      "Node: morning://library?nodeID=doc_1#doc-h-0",
      "Upload: morning://uploads/file_abc",
      "App: morning://app/runs/run_1#doc-h-2",
      "File: morning://files/doc_2",
    ].join(" ");

    const found = findBareMorningURIs(sample).map((item) => item.uri);
    expect(found).toEqual([
      "morning://tables/tbl_1/views/v1",
      "morning://library?path=%2FNotes%2FA.md",
      "morning://library?nodeID=doc_1#doc-h-0",
      "morning://uploads/file_abc",
      "morning://app/runs/run_1#doc-h-2",
      "morning://files/doc_2",
    ]);

    expect(extractMorningURIs([sample])).toEqual(["morning://files/doc_2"]);
  });

  it("preserves full HTTP(S) shareable URLs on real Web origins", () => {
    const webOrigin = "https://morning.example.com";
    expect(shareableLibraryURL({ id: "doc_1", kind: "document" }, webOrigin)).toBe(
      "https://morning.example.com/library?nodeID=doc_1",
    );
    expect(shareableLibraryURL({ id: "tbl_1", kind: "table", view: "v1" }, webOrigin)).toBe(
      "https://morning.example.com/library?nodeID=tbl_1&view=v1",
    );
    expect(shareableLibraryURL({ id: "tbl_1", kind: "table", row: "r1" }, webOrigin)).toBe(
      "https://morning.example.com/library?nodeID=tbl_1&row=r1",
    );
    expect(shareableLibraryURL({ path: "/Notes/Spec.md" }, webOrigin)).toBe(
      "https://morning.example.com/library?path=%2FNotes%2FSpec.md",
    );
    expect(shareableFileURL("file_abc", webOrigin)).toBe(
      "https://morning.example.com/files/file_abc",
    );
  });
});
