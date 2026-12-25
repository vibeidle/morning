import { relative, sep } from "node:path";

const guidance = {
  "react-hooks/rules-of-hooks": "Call React hooks at the top level of the component or custom hook that owns the state.",
  "@typescript-eslint/ban-ts-comment": "Fix the type at its owner. Use a described @ts-expect-error only in a negative typecheck fixture.",
  "@typescript-eslint/no-explicit-any": "Let the hook in web/src/lib/query.ts infer the type, or narrow unknown at the input owner.",
};

export default function format(results, { cwd }) {
  const counts = new Map();
  const diagnostics = [];
  for (const { filePath, messages } of results) {
    const parts = relative(cwd, filePath).split(sep);
    const root = parts.slice(0, parts[2] === "src" ? 3 : 2).join("/");
    counts.set(root, (counts.get(root) ?? 0) + 1);
    for (const { line, column, message, ruleId } of messages) {
      const hint = guidance[ruleId];
      diagnostics.push(`${parts.join("/")}:${line ?? 1}:${column ?? 1} ${message}${ruleId ? ` (${ruleId})` : ""}${hint ? `\n  ${hint}` : ""}`);
    }
  }
  const coverage = Array.from(counts, ([root, count]) => `${root}: ${count}`).join(", ");
  return [...diagnostics, `ESLint checked ${results.length} files (${coverage}), ${diagnostics.length} findings.`].join("\n");
}
