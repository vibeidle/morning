import { readFileSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath, URL } from "node:url";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";

// The Go server embeds this output; keep a single artifact location.
const outDir = fileURLToPath(new URL("../internal/morning/webui/dist", import.meta.url));
// Development proxies every server-owned prefix to a running morning instance.
// changeOrigin stays false so the same-origin Cookie and WebSocket checks see the dev host.
const target = process.env.MORNING_SERVER ?? "http://127.0.0.1:5031";
const proxied = ["/api", "/docs", "/health", "/files"];

export default defineConfig({
  plugins: [
    react(),
    tailwindcss(),
    {
      name: "morning-kit-raw-css",
      enforce: "pre",
      resolveId(source: string, importer?: string) {
        if (!source.endsWith(".css?raw") || !importer) return null;
        const target = resolve(dirname(importer), source.slice(0, -"?raw".length));
        if (!target.includes("/src/kit/styles/")) return null;
        return `\0morning-kit-raw:${target}.js`;
      },
      load(id: string) {
        if (!id.startsWith("\0morning-kit-raw:") || !id.endsWith(".js")) return null;
        const filePath = id.slice("\0morning-kit-raw:".length, -".js".length);
        return `export default ${JSON.stringify(readFileSync(filePath, "utf8"))};`;
      },
    },
    {
      // emptyOutDir removes the tracked placeholder; restore it so a clean checkout still satisfies go:embed.
      name: "keep-embed-placeholder",
      closeBundle() {
        writeFileSync(`${outDir}/.gitkeep`, "");
      },
    },
  ],
  resolve: {
    alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) },
  },
  server: {
    proxy: Object.fromEntries(proxied.map((path) => [path, { target, ws: path === "/api" }])),
  },
  build: {
    outDir,
    emptyOutDir: true,
    assetsDir: "assets",
    sourcemap: false,
    chunkSizeWarningLimit: 600,
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            { name: "vendor-react", test: /node_modules\/(react|react-dom|scheduler)\//, priority: 30 },
            { name: "vendor-tanstack", test: /node_modules\/@tanstack\//, priority: 20 },
            { name: "vendor-radix", test: /node_modules\/(@radix-ui|radix-ui)\//, priority: 15 },
          ],
        },
      },
    },
  },
  test: {
    environment: "jsdom",
    env: { TZ: "Asia/Shanghai", TSESTREE_SINGLE_RUN: "false" },
    setupFiles: ["./src/test-setup.ts"],
    include: ["src/**/*.test.{ts,tsx}"],
    testTimeout: 15_000,
  },
});
