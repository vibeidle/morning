# Design handbook

This handbook explains how we design and ship the Library and the Database. It is synthetic test content, long enough to scroll.

## 1. Principles

1. **Content first.** The page is the document; chrome stays quiet.
2. **One way to do a thing.** A command lives in one menu and has one shortcut.
3. *Keyboard and mouse are equal.* Every action has a pointer path and a key path.

> Design is not just what it looks like. Design is how it works.

## 2. Layout

The window has three regions:

- The **sidebar** with the app navigation and the Library tree
- The **page** with its header, breadcrumb and body
- An optional **side peek** for a row or a file

### 2.1 Spacing

We use a 4 px grid. Groups are separated by 24 px; controls inside a group by 8 px.

| Token | Value | Use |
| --- | ---: | --- |
| `space-1` | 4 px | Icon gaps |
| `space-2` | 8 px | Controls in a group |
| `space-6` | 24 px | Between groups |
| `space-8` | 32 px | Page blocks |

### 2.2 Type

Body text is 15 px in documents and 14 px in the interface. Headings use weight 600.

## 3. Tables

A table cell has three states: **idle**, **selected** and **editing**. Typing in a selected cell replaces its value; Enter edits at the end.

```ts
type CellState =
  | { kind: "idle" }
  | { kind: "selected"; row: string; field: string }
  | { kind: "editing"; row: string; field: string; draft: string };

function onKey(state: CellState, key: string): CellState {
  if (state.kind === "selected" && key.length === 1) {
    return { ...state, kind: "editing", draft: key };
  }
  return state;
}
```

### 3.1 Checklist

- [x] Typing `Dune` saves `Dune`
- [x] Tab moves right
- [ ] Shift+Enter adds a row
- [ ] Esc cancels the edit

## 4. Files

Images, PDF and audio preview in place. Plain text shows as text. Other files offer a download.

![Roadmap chart](https://example.invalid/roadmap-chart.png)

## 5. Writing

Use the user's words. Say `2 rows added`, not `insert committed`. Links like [the Notion help centre](https://www.notion.com/help) open in a new tab.

---

### 5.1 Long section for scrolling

Lorem ipsum dolor sit amet, consectetur adipiscing elit. Sed do eiusmod tempor incididunt ut labore et dolore magna aliqua. Ut enim ad minim veniam, quis nostrud exercitation ullamco laboris nisi ut aliquip ex ea commodo consequat.

中文段落：资料库是团队共享的虚拟文件系统，可以存放文件夹、Markdown 文档和表格。文档以 Markdown 保存，编辑时所见即所得，保存后的源码保持可读。

Duis aute irure dolor in reprehenderit in voluptate velit esse cillum dolore eu fugiat nulla pariatur. Excepteur sint occaecat cupidatat non proident, sunt in culpa qui officia deserunt mollit anim id est laborum.

### 5.2 Nested lists

- Library
  - Tree
    - Expand and collapse
    - Drag to move
  - Page header
- Database
  - Table view
  - Side peek

## 6. Appendix

Final words. End of the handbook.
