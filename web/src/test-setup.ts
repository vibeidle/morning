import { configure } from "@testing-library/react";

configure({ asyncUtilTimeout: 5000 });

Object.defineProperty(navigator, "languages", { configurable: true, get: () => ["zh-CN"] });
// jsdom reports vendor as "Apple Computer, Inc.", which causes prosemirror-view to treat the
// test environment as Safari and drop Enter keydown events within 200ms of compositionend.
Object.defineProperty(navigator, "vendor", { configurable: true, get: () => "" });
