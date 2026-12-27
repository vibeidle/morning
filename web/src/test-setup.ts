import { configure } from "@testing-library/react";

configure({ asyncUtilTimeout: 5000 });

Object.defineProperty(navigator, "languages", { configurable: true, get: () => ["zh-CN"] });
