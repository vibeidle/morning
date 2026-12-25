import { describe, expect, it } from "vitest";
import { parseFileReference } from "./file-reference";
const file = "file_0000000000e008000000000000";
const channel = "ch_0000000000000";
describe("media identity", () => {
  it("ignores display metadata independently of storage", () => {
    for (const base of [`media://${file}`]) {
      for (const suffix of ["", ".jpg", ".tar.gz", ".vnd_test+zip", ".pdf?x=1&x=2", ".jpg/cover.png?x=1", "/standard.jpg", "/report.v2.pdf", "/thumb.jpg?width=180&custom=hello%20world", "/%E5%9B%BE%E7%89%87.png"]) {
        const parsed = parseFileReference(base + suffix);
        expect(parsed?.fileID).toBe(file);
        expect(parsed?.path).toBe((base + suffix).slice("media://".length));
      }
    }
  });
  it("rejects ambiguous or malformed references", () => {
    for (const raw of [`media://${channel}/${file}`, `media://channel/${file}`, "media://med_x", `media://${file}/a/b`, `media://${file}/a%2Fb`, `media://${file}/%00`, `media://${file}/..`, `media://${file}?x=%00`, `media://${file}?bad=%xx`, `media://${file}#`, `media://${file}?`, `media://user@${file}`, `media://${channel}`, `media://${channel}/${file}/a.jpg?x=%ff`, `http://${file}`, `media://${file}junk`, `media://${file}.`, `media://${file}..`, `media://${file}.a%2fb`, `media://${file}.a:b`, `media://${file}.a@b`, `media://${file}.图片`, `media://${file}.a%20b`, `media://${channel}/${file}.jpg/a/b`]) {
      expect(parseFileReference(raw), raw).toBeUndefined();
    }
  });
});
