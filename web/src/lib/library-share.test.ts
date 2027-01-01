import { describe, expect, it } from "vitest";
import {
  isInternalDesktopOrigin,
  libraryLink,
  shareableFileURL,
  shareableLibraryURL,
} from "./library";

describe("desktop canonical morning:// shareable links", () => {
  it("detects embedded desktop origins while keeping normal web origins unchanged", () => {
    expect(isInternalDesktopOrigin("mygo://localhost")).toBe(true);
    expect(isInternalDesktopOrigin("http://mygo.localhost")).toBe(true);
    expect(isInternalDesktopOrigin("MYGO://LOCALHOST")).toBe(true);
    expect(isInternalDesktopOrigin("https://morning.example.com")).toBe(false);
    expect(isInternalDesktopOrigin("http://localhost:5173")).toBe(false);
  });

  it("emits canonical morning:// URIs on desktop origins and round-trips through libraryLink", () => {
    for (const desktopOrigin of ["mygo://localhost", "http://mygo.localhost"]) {
      const docURI = shareableLibraryURL({ id: "doc_1", kind: "document", path: "/Notes/Spec.md" }, desktopOrigin);
      expect(docURI).toBe("morning://files/doc_1");
      expect(docURI).not.toContain("mygo://");
      expect(libraryLink(docURI)).toBe("/library?nodeID=doc_1");

      const tableURI = shareableLibraryURL({ id: "tbl_1", kind: "table" }, desktopOrigin);
      expect(tableURI).toBe("morning://tables/tbl_1");
      expect(libraryLink(tableURI)).toBe("/library?nodeID=tbl_1");

      const viewURI = shareableLibraryURL({ id: "tbl_1", kind: "table", view: "view_sales" }, desktopOrigin);
      expect(viewURI).toBe("morning://tables/tbl_1/views/view_sales");
      expect(libraryLink(viewURI)).toBe("/library?nodeID=tbl_1&view=view_sales");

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

    expect(libraryLink("morning://library?nodeID=tbl_1&view=v2&ignored=evil")).toBe("/library?nodeID=tbl_1&view=v2");
    expect(libraryLink("morning://library?ignored=only")).toBeUndefined();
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
