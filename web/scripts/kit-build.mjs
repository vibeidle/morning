import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { copyFileSync, mkdtempSync, readdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { gzipSync } from "node:zlib";
import { transform as transformCss } from "lightningcss";
import { rolldown } from "rolldown";

const __dirname = dirname(fileURLToPath(import.meta.url));
const webRoot = resolve(__dirname, "..");
const repoRoot = resolve(webRoot, "..");
const kitSrcDir = join(webRoot, "src", "kit");
const stylesDir = join(kitSrcDir, "styles");
const pluginviewDir = join(repoRoot, "internal", "base", "pluginview");
const outKitJS = join(pluginviewDir, "kit.js");
const outKitCSS = join(pluginviewDir, "kit.css");
const outDevHarnessJS = join(pluginviewDir, "morning-dev-harness.js");

const MAX_MINIFIED_BYTES = 524_288;
const MAX_GZIP_BYTES = 196_608;
const HAZARD_RE = /<script|<\/script|<\/style/i;

const LICENSE_BANNER = [
  "/*!",
  " * morning-kit runtime — https://github.com/vibeidle/morning",
  " * Includes icon geometry from Lucide v1.52.0 (ISC License, portions MIT Feather Icons).",
  " * Includes Marked v18.4.0 (MIT License; portions Markdown BSD-3-Clause).",
  " * See web/src/kit/THIRD_PARTY.md for full license text.",
  " */",
  "",
].join("\n");

const BASE_PRIMER_CSS_FRAGMENTS = [
  "kit-primer.css",
];

const KIT_CSS_FRAGMENTS = [
  "kit-surfaces.css",
  "kit-layout.css",
  "kit-controls.css",
  "kit-feedback.css",
  "kit-overlays.css",
  "kit-menu.css",
  "kit-states.css",
  "kit-markdown.css",
  "kit-scroll-view.css",
];

function collectKitInputs(dir, out = []) {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) {
      collectKitInputs(full, out);
    } else if (/\.(ts|css)$/.test(entry.name) && !entry.name.endsWith(".test.ts")) {
      out.push(full);
    }
  }
  return out;
}

function computeBuildHash() {
  const inputs = [
    ...collectKitInputs(kitSrcDir),
    join(webRoot, "src", "lib", "url-policy.ts"),
    join(pluginviewDir, "morning-client.ts"),
  ].sort();
  const hash = createHash("sha256");
  for (const file of inputs) {
    hash.update(relative(repoRoot, file).replaceAll("\\", "/"));
    hash.update("\0");
    hash.update(readFileSync(file));
    hash.update("\0");
  }
  return hash.digest("hex").slice(0, 8);
}

function assembleKitCSS() {
  const primerParts = BASE_PRIMER_CSS_FRAGMENTS.map((name) => readFileSync(join(stylesDir, name), "utf8").trimEnd());
  const kitParts = KIT_CSS_FRAGMENTS.map((name) => readFileSync(join(stylesDir, name), "utf8").trimEnd());
  return `@layer morning-base {\n${primerParts.join("\n\n")}\n}\n\n@layer morning-kit {\n${kitParts.join("\n\n")}\n}\n`;
}

function minifyRawCss(css, filePath) {
  const { code } = transformCss({
    filename: filePath,
    code: Buffer.from(css, "utf8"),
    minify: true,
  });
  return code.toString("utf8");
}

function rawCssPlugin() {
  return {
    name: "morning-kit-raw-css",
    resolveId(source, importer) {
      if (!source.endsWith(".css?raw") || !importer) return null;
      const clean = source.slice(0, -"?raw".length);
      return `${resolve(dirname(importer), clean)}?raw`;
    },
    load(id) {
      if (!id.endsWith(".css?raw")) return null;
      const filePath = id.slice(0, -"?raw".length);
      const css = minifyRawCss(readFileSync(filePath, "utf8"), filePath);
      return `export default ${JSON.stringify(css)};`;
    },
  };
}

async function bundleKitJS(buildHash) {
  const bundle = await rolldown({
    input: join(kitSrcDir, "index.ts"),
    cwd: webRoot,
    plugins: [rawCssPlugin()],
    transform: {
      target: ["safari16.4", "chrome111", "firefox128"],
      define: {
        __MORNING_KIT_BUILD__: JSON.stringify(buildHash),
      },
    },
    onwarn(warning) {
      throw new Error(`Rolldown warning while building morning-kit: ${warning.message}`);
    },
  });
  try {
    const result = await bundle.generate({
      format: "iife",
      minify: true,
      sourcemap: false,
      comments: false,
      postBanner: LICENSE_BANNER,
    });
    if (result.output.length !== 1 || result.output[0].type !== "chunk") {
      throw new Error(`Expected single chunk output, got ${result.output.length}`);
    }
    return result.output[0].code;
  } finally {
    await bundle.close();
  }
}

async function bundleDevHarnessJS(buildHash) {
  const bundle = await rolldown({
    input: join(kitSrcDir, "dev-harness.ts"),
    cwd: webRoot,
    plugins: [rawCssPlugin()],
    transform: {
      target: ["safari16.4", "chrome111", "firefox128"],
      define: {
        __MORNING_KIT_BUILD__: JSON.stringify(buildHash),
      },
    },
    onwarn(warning) {
      throw new Error(`Rolldown warning while building morning-dev-harness: ${warning.message}`);
    },
  });
  try {
    const result = await bundle.generate({
      format: "es",
      minify: true,
      sourcemap: false,
      comments: false,
      postBanner: LICENSE_BANNER,
    });
    if (result.output.length !== 1 || result.output[0].type !== "chunk") {
      throw new Error(`Expected single chunk output for dev-harness, got ${result.output.length}`);
    }
    return result.output[0].code;
  } finally {
    await bundle.close();
  }
}

function runTscRaw(args, cwd = webRoot) {
  const tscBin = join(webRoot, "node_modules", ".bin", "tsc");
  return spawnSync(tscBin, args, { cwd, encoding: "utf8" });
}

function runTsc(args, cwd = webRoot) {
  const res = runTscRaw(args, cwd);
  if (res.status !== 0) {
    const detail = [res.stdout, res.stderr].filter(Boolean).join("\n").trim();
    throw new Error(`tsc ${args.join(" ")} failed:\n${detail}`);
  }
}

function assertTscFails(args, expectedSubstring, label, cwd = webRoot) {
  const res = runTscRaw(args, cwd);
  const detail = [res.stdout, res.stderr].filter(Boolean).join("\n").trim();
  if (res.status === 0) {
    throw new Error(`Expected negative tsc check (${label}) to fail, but it succeeded`);
  }
  if (expectedSubstring && !detail.includes(expectedSubstring)) {
    throw new Error(
      `Negative tsc check (${label}) failed without expected error ${JSON.stringify(expectedSubstring)}:\n${detail}`,
    );
  }
}

function runThreeFrameworkTypeMatrix() {
  const tmpRoot = mkdtempSync(join(tmpdir(), "morning-kit-tsc-matrix-"));
  try {
    runTsc(["-p", "tsconfig.kit.json", "--noEmit"]);
    runTsc(["-p", "tsconfig.pluginview.json", "--noEmit"]);

    symlinkSync(join(webRoot, "node_modules"), join(tmpRoot, "node_modules"), "dir");
    const dtsPath = join(tmpRoot, "morning.d.ts");
    const reactDtsPath = join(tmpRoot, "morning-jsx-react.d.ts");
    const preactDtsPath = join(tmpRoot, "morning-jsx-preact.d.ts");
    const harnessDtsPath = join(tmpRoot, "morning-dev-harness.d.ts");
    copyFileSync(join(pluginviewDir, "morning.d.ts"), dtsPath);
    copyFileSync(join(pluginviewDir, "morning-jsx-react.d.ts"), reactDtsPath);
    copyFileSync(join(pluginviewDir, "morning-jsx-preact.d.ts"), preactDtsPath);
    copyFileSync(join(pluginviewDir, "morning-dev-harness.d.ts"), harnessDtsPath);

    const vanillaFile = join(tmpRoot, "vanilla-check.ts");
    writeFileSync(
      join(tmpRoot, "tsconfig.vanilla.json"),
      JSON.stringify({
        compilerOptions: {
          target: "ES2022",
          lib: ["ES2023", "DOM", "DOM.Iterable"],
          module: "ESNext",
          moduleResolution: "bundler",
          strict: true,
          noEmit: true,
          skipLibCheck: false,
          types: [],
        },
        files: [dtsPath, vanillaFile],
      }),
    );
    writeFileSync(
      vanillaFile,
      [
        `const build: string = window.morningKit.build;`,
        `const hasIcon: boolean = window.morningKit.has("mk-icon");`,
        `const hasMarkdown: boolean = window.morningKit.has("mk-markdown");`,
        `const hasMedia: boolean = window.morningKit.has("mk-media");`,
        `const hasAvatar: boolean = window.morningKit.has("mk-avatar");`,
        `const hasSplitPane: boolean = window.morningKit.has("mk-split-pane");`,
        `const hasScrollView: boolean = window.morningKit.has("mk-scroll-view");`,
        `const hasComposer: boolean = window.morningKit.has("mk-composer");`,
        `const hasDrawer: boolean = window.morningKit.has("mk-drawer");`,
        `const hasLightbox: boolean = window.morningKit.has("mk-lightbox");`,
        `const hasMenu: boolean = window.morningKit.has("mk-menu");`,
        `const hasPopover: boolean = window.morningKit.has("mk-popover");`,
        `const iconEl: MkIconElement = document.createElement("mk-icon");`,
        `iconEl.name = "search";`,
        `iconEl.size = 16;`,
        `iconEl.strokeWidth = 1.75;`,
        `iconEl.icon = { path: "M0 0h24v24H0z", mode: "stroke" };`,
        `const timeEl: MkTimeElement = document.createElement("mk-time");`,
        `timeEl.value = Date.now();`,
        `timeEl.mode = "relative";`,
        `timeEl.seconds = true;`,
        `const mdEl: MkMarkdownElement = document.createElement("mk-markdown");`,
        `mdEl.content = "**hello**";`,
        `mdEl.mode = "im";`,
        `mdEl.defaultMediaKind = "image";`,
        `mdEl.mediaItems = [{ url: "https://example.com/a.png", type: "image" }];`,
        `const mediaEl: MkMediaElement = document.createElement("mk-media");`,
        `mediaEl.src = "https://example.com/a.png";`,
        `mediaEl.kind = "image";`,
        `mediaEl.compact = true;`,
        `mediaEl.noLightbox = false;`,
        `mediaEl.retry();`,
        `mediaEl.openPreview();`,
        `const avatarEl: MkAvatarElement = document.createElement("mk-avatar");`,
        `avatarEl.src = "https://example.com/a.png";`,
        `avatarEl.name = "Alice";`,
        `avatarEl.seed = "u_1";`,
        `avatarEl.size = 40;`,
        `avatarEl.shape = "rounded";`,
        `const splitEl: MkSplitPaneElement = document.createElement("mk-split-pane");`,
        `splitEl.sidebarWidth = "260px";`,
        `splitEl.minSidebarWidth = 180;`,
        `splitEl.maxSidebarWidth = 420;`,
        `splitEl.asideWidth = "320px";`,
        `splitEl.resizable = true;`,
        `splitEl.sidebarOpen = true;`,
        `splitEl.asideOpen = false;`,
        `splitEl.dockBreakpoint = 960;`,
        `splitEl.syncSubnav = true;`,
        `splitEl.setSidebarOpen(false);`,
        `splitEl.setAsideOpen(true);`,
        `splitEl.resetSidebarWidth();`,
        `const scrollEl: MkScrollViewElement = document.createElement("mk-scroll-view");`,
        `scrollEl.anchor = "bottom";`,
        `scrollEl.preloadMargin = 800;`,
        `scrollEl.stickThreshold = 80;`,
        `scrollEl.atEnd = true;`,
        `scrollEl.highlightDuration = 1800;`,
        `const isStuck: boolean = scrollEl.stuckToEnd;`,
        `const isDetached: boolean = scrollEl.detached;`,
        `const foundRow: boolean = scrollEl.scrollToKey("row-1", { align: "center", highlight: true, behavior: "auto" });`,
        `scrollEl.scrollToStart();`,
        `scrollEl.scrollToEnd({ stick: true });`,
        `const composerEl: MkComposerElement = document.createElement("mk-composer");`,
        `composerEl.value = "hello";`,
        `composerEl.placeholder = "Write...";`,
        `composerEl.disabled = false;`,
        `composerEl.submitting = false;`,
        `composerEl.attachments = true;`,
        `composerEl.accept = "image/*";`,
        `composerEl.multiple = true;`,
        `composerEl.acceptDraftInsert = true;`,
        `composerEl.acceptDrops = true;`,
        `composerEl.maxRows = 8;`,
        `composerEl.submitLabel = "Send";`,
        `const isUploading: boolean = composerEl.uploading;`,
        `const readyFiles: readonly MkUploadedFile[] = composerEl.readyFiles;`,
        `const canSubmit: boolean = composerEl.canSubmit;`,
        `composerEl.focus();`,
        `composerEl.insertText("!");`,
        `void composerEl.openFilePicker("image/*");`,
        `composerEl.clearAttachments();`,
        `composerEl.reset();`,
        `const drawerEl: MkDrawerElement = document.createElement("mk-drawer");`,
        `drawerEl.open = true;`,
        `drawerEl.side = "right";`,
        `drawerEl.size = "400px";`,
        `drawerEl.dismissOnBackdrop = true;`,
        `drawerEl.dismissOnEscape = true;`,
        `drawerEl.show();`,
        `drawerEl.close("api");`,
        `const lightboxEl: MkLightboxElement = document.createElement("mk-lightbox");`,
        `lightboxEl.items = [{ src: "https://example.com/a.png", kind: "image", alt: "A" }];`,
        `lightboxEl.show(0);`,
        `lightboxEl.zoomIn();`,
        `lightboxEl.next();`,
        `lightboxEl.close();`,
        `const mdLoad: MkMediaLoadState = mdEl.loadState;`,
        `const mediaLoad: MkMediaLoadState = mediaEl.loadState;`,
        `mediaEl.pause();`,
        `const paused: number = window.morningKit.pauseAllMedia(document);`,
        `const cleanHtml: string = window.morningKit.sanitizeHTML("<p>ok</p>");`,
        `const menuEl: MkMenuElement = document.createElement("mk-menu");`,
        `menuEl.open = false;`,
        `menuEl.side = "bottom";`,
        `menuEl.align = "end";`,
        `menuEl.offset = 4;`,
        `menuEl.actionPlacement = "message.menu";`,
        `menuEl.items = [{ id: "copy", label: "Copy", icon: "copy" }, { type: "separator" }];`,
        `menuEl.actionPayload = { sessionID: "s1", messageID: "m1" };`,
        `menuEl.contextRevision = 1;`,
        `menuEl.show();`,
        `menuEl.openAt(100, 120);`,
        `menuEl.close();`,
        `const popoverEl: MkPopoverElement = document.createElement("mk-popover");`,
        `popoverEl.open = false;`,
        `popoverEl.side = "top";`,
        `popoverEl.align = "start";`,
        `popoverEl.offset = 6;`,
        `popoverEl.dismissOnOutside = true;`,
        `popoverEl.dismissOnEscape = true;`,
        `popoverEl.returnFocus = true;`,
        `popoverEl.matchAnchorWidth = false;`,
        `popoverEl.anchor = { x: 10, y: 20, width: 40, height: 24 };`,
        `popoverEl.show();`,
        `popoverEl.reposition();`,
        `popoverEl.toggle();`,
        `popoverEl.hide();`,
        `window.morningKit.openLightbox({ src: "https://example.com/a.png", kind: "image", alt: "Preview" });`,
        `const dlg = document.createElement("dialog");`,
        `const ctrl: MorningKitDialogController = window.morningKit.bindDialog(dlg, { closeOnBackdrop: true });`,
        `ctrl.open(iconEl);`,
        `ctrl.close();`,
        `ctrl.dispose();`,
        `const formatted: string = window.morningKit.formatTime(Date.now(), { mode: "day", locale: "en" });`,
        `void [build, hasIcon, hasMarkdown, hasMedia, hasAvatar, hasSplitPane, hasScrollView, hasComposer, hasDrawer, hasLightbox, hasMenu, hasPopover, isStuck, isDetached, foundRow, isUploading, readyFiles, canSubmit, mdLoad, mediaLoad, paused, cleanHtml, formatted, window.morningKit.client.available];`,
      ].join("\n"),
    );
    runTsc(["-p", join(tmpRoot, "tsconfig.vanilla.json"), "--noEmit"]);

    const reactCommonOpts = {
      target: "ES2022",
      lib: ["ES2023", "DOM", "DOM.Iterable"],
      module: "ESNext",
      moduleResolution: "bundler",
      jsx: "react-jsx",
      strict: true,
      noEmit: true,
      skipLibCheck: false,
      types: ["react", "react-dom"],
    };
    const reactFile = join(tmpRoot, "react-check.tsx");
    writeFileSync(
      join(tmpRoot, "tsconfig.react.json"),
      JSON.stringify({ compilerOptions: reactCommonOpts, files: [dtsPath, reactDtsPath, reactFile] }),
    );
    writeFileSync(
      reactFile,
      [
        `import { useRef } from "react";`,
        `export function ReactView() {`,
        `  const iconRef = useRef<MkIconElement | null>(null);`,
        `  const timeRef = useRef<MkTimeElement | null>(null);`,
        `  const mdRef = useRef<MkMarkdownElement | null>(null);`,
        `  const mediaRef = useRef<MkMediaElement | null>(null);`,
        `  const avatarRef = useRef<MkAvatarElement | null>(null);`,
        `  const splitRef = useRef<MkSplitPaneElement | null>(null);`,
        `  const scrollRef = useRef<MkScrollViewElement | null>(null);`,
        `  const composerRef = useRef<MkComposerElement | null>(null);`,
        `  const menuRef = useRef<MkMenuElement | null>(null);`,
        `  const popoverRef = useRef<MkPopoverElement | null>(null);`,
        `  return (`,
        `    <div className="mk-row">`,
        `      <mk-icon ref={iconRef} name="search" size="24" stroke-width={1.75} strokeWidth="2" label="Search" icon={{ path: "M0 0" }} />`,
        `      <mk-time ref={timeRef} value="2026-12-06T12:00:00Z" mode="day" seconds locale="en" />`,
        `      <mk-markdown ref={mdRef} content="hi" mode="im" default-media-kind="image" mediaItems={[{ url: "https://example.com/a.png" }]} onmk-link-click={(e) => void e.detail.href} />`,
        `      <mk-media ref={mediaRef} src="https://example.com/a.png" kind="image" size="1024" width="320" height={240} duration-ms="5000" compact no-lightbox onmk-load={(e) => void e.detail.src} onmk-error={(e) => void e.detail.status} onmk-save={(e) => void e.detail.name} />`,
        `      <mk-avatar ref={avatarRef} src="https://example.com/a.png" name="Alice" seed="u_1" size="36" shape="rounded" onmk-error={(e) => void e.detail.src} />`,
        `      <mk-split-pane ref={splitRef} sidebar-width="240px" minSidebarWidth="180" max-sidebar-width={420} asideWidth="300px" resizable sidebarOpen aside-open={false} dockBreakpoint="960" syncSubnav onmk-sidebar-change={(e) => void [e.detail.open, e.detail.docked, e.detail.source]} onmk-aside-change={(e) => void [e.detail.open, e.detail.source]} onmk-resize={(e) => void e.detail.sidebarWidth}>`,
        `        <mk-scroll-view ref={scrollRef} anchor="bottom" preloadMargin="800" stick-threshold={80} atEnd highlight-duration="1800" onmk-reach-start={(e) => void e.detail.scrollTop} onmk-reach-end={(e) => void e.detail.distanceFromEnd} onmk-stick-change={(e) => void [e.detail.stuckToEnd, e.detail.detached]} />`,
        `      </mk-split-pane>`,
        `      <mk-composer ref={composerRef} value="hi" placeholder="Write" attachments multiple={false} acceptDraftInsert={false} accept-draft-insert="false" acceptDrops={false} accept-drops="false" max-rows="8" submitLabel="Send" onmk-input={(e) => void e.detail.value} onmk-keydown={(e) => void e.detail.key} onmk-submit={(e) => { void [e.detail.text, e.detail.files]; e.detail.reset(); }} onmk-escape={() => {}} onmk-attachments-change={(e) => void [e.detail.items, e.detail.uploading]} onmk-files-selected={(e) => void e.detail.files} />`,
        `      <mk-drawer open side="right" size="360px" dismissOnBackdrop dismissOnEscape onmk-open-change={(e) => void e.detail.reason} />`,
        `      <mk-lightbox open src="https://example.com/a.png" kind="image" onmk-open-change={(e) => void e.detail.open} onmk-index-change={(e) => void e.detail.index} onmk-download={(e) => void e.detail.item} />`,
        `      <mk-menu ref={menuRef} side="bottom" align="end" offset="4" action-placement="message.menu" items={[{ id: "copy", label: "Copy" }]} actionPayload={{ sessionID: "s1", messageID: "m1" }} onmk-select={(e) => void [e.detail.id, e.detail.source]} onmk-open-change={(e) => void e.detail.open} />`,
        `      <mk-popover ref={popoverRef} side="top" align="start" offset={6} dismissOnOutside={false} dismiss-on-outside="false" dismissOnEscape={false} dismiss-on-escape="false" returnFocus={false} return-focus="false" match-anchor-width anchor={{ x: 10, y: 20 }} onmk-open-change={(e) => void [e.detail.open, e.detail.reason]} />`,
        `    </div>`,
        `  );`,
        `}`,
      ].join("\n"),
    );
    runTsc(["-p", join(tmpRoot, "tsconfig.react.json"), "--noEmit"]);

    const reactNegFile = join(tmpRoot, "react-neg.tsx");
    writeFileSync(
      join(tmpRoot, "tsconfig.react-neg.json"),
      JSON.stringify({ compilerOptions: reactCommonOpts, files: [dtsPath, reactDtsPath, reactNegFile] }),
    );
    writeFileSync(
      reactNegFile,
      `export function BadReactView() { return <mk-time mode="invalid" />; }\n`,
    );
    assertTscFails(["-p", join(tmpRoot, "tsconfig.react-neg.json"), "--noEmit"], "TS2322", "React 19 invalid mk-time mode");

    writeFileSync(
      reactNegFile,
      `export function BadReactBoolAttr() { return <mk-split-pane sidebar-open={false} sync-subnav={false}><mk-scroll-view at-end={false} /><mk-composer accept-draft-insert={false} accept-drops={false} /><mk-popover dismiss-on-outside={false} dismiss-on-escape={false} return-focus={false} /></mk-split-pane>; }\n`,
    );
    assertTscFails(["-p", join(tmpRoot, "tsconfig.react-neg.json"), "--noEmit"], "TS2322", "React 19 boolean false on default-true hyphenated attrs");

    const preactCommonOpts = {
      target: "ES2022",
      lib: ["ES2023", "DOM", "DOM.Iterable"],
      module: "ESNext",
      moduleResolution: "bundler",
      jsx: "react-jsx",
      jsxImportSource: "preact",
      strict: true,
      noEmit: true,
      skipLibCheck: false,
      types: [],
    };
    const preactFile = join(tmpRoot, "preact-check.tsx");
    writeFileSync(
      join(tmpRoot, "tsconfig.preact.json"),
      JSON.stringify({ compilerOptions: preactCommonOpts, files: [dtsPath, preactDtsPath, preactFile] }),
    );
    writeFileSync(
      preactFile,
      [
        `import { createRef } from "preact";`,
        `export function PreactView() {`,
        `  const iconRef = createRef<MkIconElement>();`,
        `  const timeRef = createRef<MkTimeElement>();`,
        `  const mdRef = createRef<MkMarkdownElement>();`,
        `  const mediaRef = createRef<MkMediaElement>();`,
        `  const avatarRef = createRef<MkAvatarElement>();`,
        `  const splitRef = createRef<MkSplitPaneElement>();`,
        `  const scrollRef = createRef<MkScrollViewElement>();`,
        `  const composerRef = createRef<MkComposerElement>();`,
        `  const menuRef = createRef<MkMenuElement>();`,
        `  const popoverRef = createRef<MkPopoverElement>();`,
        `  return (`,
        `    <div class="mk-row">`,
        `      <mk-icon ref={iconRef} name="search" size="24" stroke-width={1.75} strokeWidth="2" label="Search" icon={{ path: "M0 0" }} />`,
        `      <mk-time ref={timeRef} value={1733443200000} mode="day" seconds locale="en" />`,
        `      <mk-markdown ref={mdRef} content="hi" mode="doc" defaultMediaKind="image" mediaItems={[{ url: "https://example.com/a.png" }]} onmk-link-click={(e) => void e.detail.kind} />`,
        `      <mk-media ref={mediaRef} src="https://example.com/a.png" kind="video" width="640" height="360" durationMs={1500} onmk-load={(e) => void e.detail.kind} onmk-error={(e) => void e.detail.status} onmk-save={(e) => void e.detail.src} />`,
        `      <mk-avatar ref={avatarRef} src="https://example.com/a.png" name="Alice" seed="u_1" size={40} shape="circle" onmk-error={(e) => void e.detail.src} />`,
        `      <mk-split-pane ref={splitRef} sidebarWidth="240px" min-sidebar-width="180" maxSidebarWidth={420} aside-width="300px" resizable sidebar-open="true" asideOpen={false} dock-breakpoint={960} sync-subnav="true" onmk-sidebar-change={(e) => void e.detail.source} onmk-aside-change={(e) => void e.detail.open} onmk-resize={(e) => void e.detail.sidebarWidth}>`,
        `        <mk-scroll-view ref={scrollRef} anchor="bottom" preload-margin={800} stickThreshold="80" at-end="true" highlightDuration={1800} onmk-reach-start={(e) => void e.detail.scrollTop} onmk-reach-end={(e) => void e.detail.distanceFromEnd} onmk-stick-change={(e) => void e.detail.detached} />`,
        `      </mk-split-pane>`,
        `      <mk-composer ref={composerRef} value="hi" placeholder="Write" attachments multiple={false} acceptDraftInsert={false} accept-draft-insert="false" acceptDrops={false} accept-drops="false" maxRows={8} submit-label="Send" onmk-input={(e) => void e.detail.value} onmk-keydown={(e) => void e.detail.key} onmk-submit={(e) => { void e.detail.text; e.detail.reset(); }} onmk-escape={() => {}} onmk-attachments-change={(e) => void e.detail.uploading} onmk-files-selected={(e) => void e.detail.files} />`,
        `      <mk-drawer open side="right" size="360px" dismissOnBackdrop dismissOnEscape onmk-open-change={(e) => void e.detail.reason} />`,
        `      <mk-lightbox open src="https://example.com/a.png" kind="image" onmk-open-change={(e) => void e.detail.open} onmk-index-change={(e) => void e.detail.index} onmk-download={(e) => void e.detail.item} />`,
        `      <mk-menu ref={menuRef} side="bottom" align="end" offset={4} actionPlacement="message.menu" items={[{ id: "copy", label: "Copy" }]} actionPayload={{ sessionID: "s1", messageID: "m1" }} onmk-select={(e) => void e.detail.id} onmk-open-change={(e) => void e.detail.open} />`,
        `      <mk-popover ref={popoverRef} side="top" align="start" offset="6" dismissOnOutside={false} dismiss-on-outside="false" dismissOnEscape={false} dismiss-on-escape="false" returnFocus={false} return-focus="false" matchAnchorWidth anchor={{ x: 10, y: 20 }} onmk-open-change={(e) => void e.detail.reason} />`,
        `    </div>`,
        `  );`,
        `}`,
      ].join("\n"),
    );
    runTsc(["-p", join(tmpRoot, "tsconfig.preact.json"), "--noEmit"]);

    const preactNegFile = join(tmpRoot, "preact-neg.tsx");
    writeFileSync(
      join(tmpRoot, "tsconfig.preact-neg.json"),
      JSON.stringify({ compilerOptions: preactCommonOpts, files: [dtsPath, preactDtsPath, preactNegFile] }),
    );
    writeFileSync(
      preactNegFile,
      `export function BadPreactView() { return <mk-time mode="invalid" />; }\n`,
    );
    assertTscFails(["-p", join(tmpRoot, "tsconfig.preact-neg.json"), "--noEmit"], "TS2322", "Preact invalid mk-time mode");

    writeFileSync(
      preactNegFile,
      `export function BadPreactBoolAttr() { return <mk-split-pane sidebar-open={false} sync-subnav={false}><mk-scroll-view at-end={false} /><mk-composer accept-draft-insert={false} accept-drops={false} /><mk-popover dismiss-on-outside={false} dismiss-on-escape={false} return-focus={false} /></mk-split-pane>; }\n`,
    );
    assertTscFails(["-p", join(tmpRoot, "tsconfig.preact-neg.json"), "--noEmit"], "TS2322", "Preact boolean false on default-true hyphenated attrs");
  } finally {
    rmSync(tmpRoot, { recursive: true, force: true });
  }
}

function verifyArtifacts(jsCode, cssCode, harnessCode, isCheck) {
  const jsBytes = Buffer.byteLength(jsCode, "utf8");
  const gzBytes = gzipSync(Buffer.from(jsCode, "utf8"), { level: 9 }).length;

  if (jsBytes > MAX_MINIFIED_BYTES) {
    throw new Error(`kit.js minified size ${jsBytes} B exceeds hard cap ${MAX_MINIFIED_BYTES} B`);
  }
  if (gzBytes > MAX_GZIP_BYTES) {
    throw new Error(`kit.js gzip size ${gzBytes} B exceeds hard cap ${MAX_GZIP_BYTES} B`);
  }
  if (!jsCode.startsWith("/*!") || !jsCode.includes("Lucide") || !jsCode.includes("ISC")) {
    throw new Error("kit.js is missing the preserved Lucide ISC license banner");
  }
  if (!/marked/i.test(jsCode.slice(0, 600)) || !jsCode.slice(0, 600).includes("MIT")) {
    throw new Error("kit.js is missing the preserved marked MIT license banner");
  }
  const hazardMatch = HAZARD_RE.exec(jsCode);
  if (hazardMatch) {
    throw new Error(`kit.js contains forbidden HTML parser hazard sequence: ${JSON.stringify(hazardMatch[0])}`);
  }

  if (isCheck) {
    const committedJS = readFileSync(outKitJS, "utf8");
    const committedCSS = readFileSync(outKitCSS, "utf8");
    const committedHarness = readFileSync(outDevHarnessJS, "utf8");
    if (committedJS !== jsCode) {
      throw new Error("internal/base/pluginview/kit.js is out of date. Run: npm --prefix web run build:kit");
    }
    if (committedCSS !== cssCode) {
      throw new Error("internal/base/pluginview/kit.css is out of date. Run: npm --prefix web run build:kit");
    }
    if (committedHarness !== harnessCode) {
      throw new Error("internal/base/pluginview/morning-dev-harness.js is out of date. Run: npm --prefix web run build:kit");
    }
  }
  return { jsBytes, gzBytes, cssBytes: Buffer.byteLength(cssCode, "utf8"), harnessBytes: Buffer.byteLength(harnessCode, "utf8") };
}

function verifyThirdPartyNotices() {
  const pkg = JSON.parse(readFileSync(join(webRoot, "package.json"), "utf8"));
  const notice = readFileSync(join(kitSrcDir, "THIRD_PARTY.md"), "utf8");
  const expected = [
    ["lucide-react", pkg.dependencies?.["lucide-react"]],
    ["marked", pkg.devDependencies?.marked],
  ];
  for (const [name, pkgVersion] of expected) {
    if (!pkgVersion) {
      throw new Error(`web/package.json is missing pinned version for ${name}`);
    }
    const pattern = new RegExp(`\`${name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}@([^\`]+)\``);
    const match = pattern.exec(notice);
    if (!match) {
      throw new Error(`web/src/kit/THIRD_PARTY.md is missing pinned baseline entry for ${name}@<version>`);
    }
    if (match[1] !== pkgVersion) {
      throw new Error(
        `web/src/kit/THIRD_PARTY.md pins ${name}@${match[1]}, but web/package.json pins ${name}@${pkgVersion}`,
      );
    }
  }
}

async function main() {
  const isCheck = process.argv.includes("--check");
  const buildHash = computeBuildHash();
  const cssCode = assembleKitCSS();
  const jsCode = await bundleKitJS(buildHash);
  const harnessCode = await bundleDevHarnessJS(buildHash);

  if (isCheck) {
    verifyThirdPartyNotices();
    runThreeFrameworkTypeMatrix();
    const stats = verifyArtifacts(jsCode, cssCode, harnessCode, true);
    console.log(
      `check:kit OK (build=${buildHash}, kit.js=${stats.jsBytes} B min / ${stats.gzBytes} B gzip, kit.css=${stats.cssBytes} B, harness=${stats.harnessBytes} B, tsc matrix: vanilla/react19/preact PASS)`,
    );
    return;
  }

  const stats = verifyArtifacts(jsCode, cssCode, harnessCode, false);
  writeFileSync(outKitCSS, cssCode, "utf8");
  writeFileSync(outKitJS, jsCode, "utf8");
  writeFileSync(outDevHarnessJS, harnessCode, "utf8");
  console.log(
    `build:kit OK (build=${buildHash}, kit.js=${stats.jsBytes} B min / ${stats.gzBytes} B gzip, kit.css=${stats.cssBytes} B, harness=${stats.harnessBytes} B)`,
  );
}

main().catch((err) => {
  console.error(err instanceof Error ? err.message : String(err));
  process.exit(1);
});
