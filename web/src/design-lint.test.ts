// @vitest-environment node
import { fileURLToPath } from "node:url";
import { ESLint } from "eslint";
import { describe, expect, it, vi } from "vitest";

vi.setConfig({ testTimeout: 30_000 });

const eslint = new ESLint({ cwd: fileURLToPath(new URL("../..", import.meta.url)), overrideConfigFile: "web/eslint.config.cjs" });

async function lintRule(source: string, filePath: string, ruleId: string) {
  const [result] = await eslint.lintText(source, { filePath });
  const fatal = result.messages.filter((m) => m.fatal);
  expect(fatal, `fatal parse error for ${filePath}`).toEqual([]);
  return result.messages.filter((m) => m.ruleId === ruleId);
}

describe("morning design & router ESLint rules", () => {
  it("morning/no-raw-colors blocks Tailwind palette and arbitrary color utilities outside allowlisted files", async () => {
    const ruleId = "morning/no-raw-colors";
    const bad = [
      'export const a = "bg-neutral-900 text-red-500";',
      'export const b = "hover:border-blue-600/50";',
      'export const c = "bg-[#123456]";',
      'export const d = "text-[rgb(1,2,3)]";',
      'export const e = "border-[hsl(0,0%,50%)]";',
      'export const f = "fill-[oklch(0.5_0.1_120)]";',
      'export const g = (x: string) => `p-2 bg-emerald-500 ${x}`;',
    ].join("\n");
    const messages = await lintRule(bad, "web/src/components/common.tsx", ruleId);
    expect(messages.map((m) => m.line)).toEqual([1, 2, 3, 4, 5, 6, 7]);

    const good = [
      'export const a = "bg-muted text-destructive border-border";',
      'export const b = "bg-black/50 text-white";',
      'export const c = `oklch(0.9 0.05 ${120})`;',
    ].join("\n");
    expect(await lintRule(good, "web/src/components/common.tsx", ruleId)).toEqual([]);

    for (const allowedFile of [
      "web/src/components/channel-icon.tsx",
      "web/src/lib/view-bridge/types.ts",
      "web/src/kit/core/tokens.ts",
    ]) {
      expect(await lintRule('export const a = "bg-red-500";', allowedFile, ruleId)).toEqual([]);
    }
  });

  it("morning/no-native-dialogs blocks global browser dialogs while allowing lexical bindings", async () => {
    const ruleId = "morning/no-native-dialogs";
    const bad = [
      "export function demo() {",
      '  alert("a");',
      '  confirm("b");',
      '  prompt("c");',
      '  window.alert("d");',
      '  globalThis.confirm("e");',
      '  self.prompt("f");',
      "  const ask = window.prompt;",
      '  ask("g");',
      "  const { confirm: askConfirm } = window;",
      '  askConfirm("h");',
      "}",
    ].join("\n");
    const messages = await lintRule(bad, "web/src/lib/utils.ts", ruleId);
    expect(messages.map((m) => m.line)).toEqual([2, 3, 4, 5, 6, 7, 9, 11]);

    const good = [
      "export function Row({ confirm }: { confirm: (v: string) => void }) {",
      '  confirm("ok");',
      '  const prompt = (v: string) => v;',
      '  prompt("local");',
      '  const dialog = { alert: (_v: string) => {} };',
      '  dialog.alert("custom");',
      "}",
    ].join("\n");
    expect(await lintRule(good, "web/src/lib/utils.ts", ruleId)).toEqual([]);
  });

  it("morning/no-raw-h1 blocks raw <h1> outside the three owning files", async () => {
    const ruleId = "morning/no-raw-h1";
    const sample = "export function View() { return <h1>Title</h1>; }";
    expect((await lintRule(sample, "web/src/pages/tools.tsx", ruleId)).map((m) => m.line)).toEqual([1]);
    expect((await lintRule(sample, "web/src/components/common.tsx", ruleId)).map((m) => m.line)).toEqual([1]);

    for (const owner of [
      "web/src/components/layout/page.tsx",
      "web/src/pages/login.tsx",
      "web/src/pages/library.tsx",
    ]) {
      expect(await lintRule(sample, owner, ruleId)).toEqual([]);
    }
  });

  it("morning/icon-button-aria-label requires aria-label or aria-labelledby on icon Buttons", async () => {
    const ruleId = "morning/icon-button-aria-label";
    const bad = [
      "export function Toolbar({ Button, X }: { Button: any; X: any }) {",
      '  return (<>',
      '    <Button size="icon"><X /></Button>',
      '    <Button size="icon-sm" title="Close"><X /></Button>',
      '    <Button size="icon-sm" aria-label=""><X /></Button>',
      '    <Button asChild size="icon-sm"><a href="/x"><X /></a></Button>',
      "  </>);",
      "}",
    ].join("\n");
    const messages = await lintRule(bad, "web/src/components/common.tsx", ruleId);
    expect(messages.map((m) => m.line)).toEqual([3, 4, 5, 6]);

    const good = [
      "export function Toolbar({ Button, X }: { Button: any; X: any }) {",
      "  return (<>",
      '    <Button size="icon" aria-label="Close"><X /></Button>',
      '    <Button size="icon-sm" aria-labelledby="close-id"><X /></Button>',
      '    <Button asChild size="icon-sm"><a href="/x" aria-label="Open"><X /></a></Button>',
      '    <Button size="sm">Save</Button>',
      "  </>);",
      "}",
    ].join("\n");
    expect(await lintRule(good, "web/src/components/common.tsx", ruleId)).toEqual([]);

    const uiWrapper = 'export function IconBtn({ Button, ...props }: any) { return <Button size="icon-sm" {...props} />; }';
    expect(await lintRule(uiWrapper, "web/src/components/ui/button.tsx", ruleId)).toEqual([]);
  });

  it("morning/no-route-path-concat blocks dynamic template literals in Link to and navigate", async () => {
    const ruleId = "morning/no-route-path-concat";
    const bad = [
      "export function Nav({ Link, navigate, router, id }: any) {",
      "  navigate({ to: `/channels/${id}` });",
      "  router.navigate({ to: `/runs/${id}` });",
      "  return <Link to={`/channels/${id}`} />;",
      "}",
    ].join("\n");
    const messages = await lintRule(bad, "web/src/components/common.tsx", ruleId);
    expect(messages.map((m) => m.line)).toEqual([2, 3, 4]);

    const good = [
      "export function Nav({ Link, navigate, id }: any) {",
      '  navigate({ to: "/channels/$channelID", params: { channelID: id } });',
      "  navigate({ to: `/channels` });",
      '  return (<><Link to="/channels/$channelID" params={{ channelID: id }} /><a href={`https://example.com/${id}`} /></>);',
      "}",
    ].join("\n");
    expect(await lintRule(good, "web/src/components/common.tsx", ruleId)).toEqual([]);
  });

  it("morning/table-chrome-nowrap requires whitespace-nowrap on raw <th> outside grid.tsx", async () => {
    const ruleId = "morning/table-chrome-nowrap";
    const bad = [
      "export function Header({ flag }: { flag: boolean }) {",
      "  return (<tr>",
      "    <th>Name</th>",
      '    <th className="px-3">Role</th>',
      '    <th className={flag ? "whitespace-nowrap" : "px-3"}>Status</th>',
      "  </tr>);",
      "}",
    ].join("\n");
    const messages = await lintRule(bad, "web/src/components/common.tsx", ruleId);
    expect(messages.map((m) => m.line)).toEqual([3, 4, 5]);

    const good = [
      'export function Header({ cn, Th, className }: any) {',
      "  return (<tr>",
      '    <th className="px-3 whitespace-nowrap">Name</th>',
      '    <th className={cn("h-9 whitespace-nowrap", className)}>Role</th>',
      "    <Th>Status</Th>",
      "  </tr>);",
      "}",
    ].join("\n");
    expect(await lintRule(good, "web/src/components/common.tsx", ruleId)).toEqual([]);
    expect(await lintRule("export function Grid() { return <th className=\"px-1\" />; }", "web/src/components/table/grid.tsx", ruleId)).toEqual([]);
  });

  it("morning/no-field-id-override rejects overriding generated Field id when spreading props", async () => {
    const ruleId = "morning/no-field-id-override";
    const bad = [
      "export function Form({ Field, Input, customId }: any) {",
      "  return (<>",
      '    <Field label="A">{(props: any) => <Input {...props} id="custom" />}</Field>',
      '    <Field label="B">{(props: any) => <Input id="custom" {...props} />}</Field>',
      '    <Field label="C">{(p: any) => <Input {...p} id={customId} />}</Field>',
      '    <Field label="D">{({ id, ...rest }: any) => <Input {...rest} id="other" />}</Field>',
      "  </>);",
      "}",
    ].join("\n");
    const messages = await lintRule(bad, "web/src/components/common.tsx", ruleId);
    expect(messages.map((m) => m.line)).toEqual([3, 4, 5, 6]);

    const good = [
      "export function Form({ Field, Input, SkillPicker }: any) {",
      "  return (<>",
      '    <Field label="A">{(props: any) => <Input {...props} />}</Field>',
      '    <Field label="B">{(props: any) => <Input {...props} id={props.id} />}</Field>',
      '    <Field label="C">{(p: any) => <SkillPicker id={p.id} />}</Field>',
      '    <Field label="D">{(p: any) => <><Input {...p} list="urls" /><datalist id="urls" /></>}</Field>',
      '    <Field label="E">{({ id, ...rest }: any) => <Input {...rest} id={id} />}</Field>',
      "  </>);",
      "}",
    ].join("\n");
    expect(await lintRule(good, "web/src/components/common.tsx", ruleId)).toEqual([]);
  });

  it("morning/no-conditional-live-region blocks conditionally mounted aria-live polite/assertive containers", async () => {
    const ruleId = "morning/no-conditional-live-region";
    const bad = [
      "export function Status({ busy, err, ready, idle }: any) {",
      "  return (<>",
      '    {busy && <p aria-live="polite">Working</p>}',
      '    {err && <div aria-live="assertive">Failed</div>}',
      '    {ready ? <span aria-live="polite">Saved</span> : null}',
      '    {idle ? false : <span aria-live="polite">Saved</span>}',
      '    {ready ? <span aria-live="assertive">Alert</span> : undefined}',
      '    {ready ? <span aria-live="polite">Saved</span> : <></>}',
      '    {ready ? <span aria-live="polite">Saved</span> : ""}',
      "  </>);",
      "}",
    ].join("\n");
    const messages = await lintRule(bad, "web/src/components/common.tsx", ruleId);
    expect(messages.map((m) => m.line)).toEqual([3, 4, 5, 6, 7, 8, 9]);

    const good = [
      "export function Status({ busy, err, loading, info }: any) {",
      "  return (<>",
      '    <p aria-live="polite">{busy ? "Working" : ""}</p>',
      '    <div aria-live="assertive">{err && <span>{err}</span>}</div>',
      '    {busy ? <span aria-live="polite">Working</span> : <span aria-live="polite">Idle</span>}',
      '    {err && <div role="alert">{err}</div>}',
      '    {loading && <p role="status">Loading</p>}',
      '    {info && <p aria-live="off">Muted</p>}',
      "  </>);",
      "}",
    ].join("\n");
    expect(await lintRule(good, "web/src/components/common.tsx", ruleId)).toEqual([]);
  });

  it("morning/no-raw-share-origin blocks concatenating location.origin with /library or /files/ while allowing safe URL usage and library.ts", async () => {
    const ruleId = "morning/no-raw-share-origin";
    const bad = [
      "export function share(id: string) {",
      "  const a = `${window.location.origin}/library?nodeID=${id}`;",
      "  const b = `${location.origin}/files/${id}`;",
      "  const c = `${globalThis.location.origin}/library`;",
      "  const d = `${self.location.origin}/files/abc`;",
      '  const e = window.location.origin + "/library?nodeID=" + id;',
      '  const f = location.origin + "/files/" + id;',
      "  const origin = window.location.origin;",
      "  const g = `${origin}/library?path=%2FNotes`;",
      "  return [a, b, c, d, e, f, g];",
      "}",
    ].join("\n");
    const messages = await lintRule(bad, "web/src/pages/library.tsx", ruleId);
    expect(messages.map((m) => m.line)).toEqual([2, 3, 4, 5, 6, 7, 9]);

    const good = [
      "export function ok(href: string, id: string) {",
      "  const parsed = new URL(href, window.location.origin);",
      "  const same = parsed.origin === window.location.origin;",
      "  const webhook = `${window.location.origin}/api/v1/webhooks/${id}`;",
      '  const local = ((location: { origin: string }) => `${location.origin}/library?nodeID=${id}`)({ origin: "https://example.com" });',
      "  return { same, webhook, local };",
      "}",
    ].join("\n");
    expect(await lintRule(good, "web/src/pages/library.tsx", ruleId)).toEqual([]);

    expect(
      await lintRule('export const u = (id: string) => `${window.location.origin}/files/${id}`;', "web/src/lib/library.ts", ruleId),
    ).toEqual([]);
  });
});
