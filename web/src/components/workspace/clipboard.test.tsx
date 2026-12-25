import { expect, it } from "vitest";
import { copyTSV, formatPasteError, PasteError, parseTSV, planPaste } from "@/lib/workspace-clipboard";
import { type Row } from "@/lib/workspace-rows";
import { chooseLocale } from "@/locales/locale-state";
import { wt } from "@/locales/workspace";
import { rowField, tableFixture } from "@/test/row-fixtures";

it("exchanges a fixed TSV vector with the native grid without losing positions, text, option names or raw numbers", () => {
  const fields = [rowField("tags", "Tags", "multiSelect"), rowField("name", "Name", "text"), rowField("size", "Size", "number")];
  fields[0].config.options = [{ id: "b", name: "West, coast", color: "blue" }, { id: "a", name: "East", color: "default" }];
  const row = { rowID: "x", etag: "e", values: { tags: ["b", "a"], name: 'a\t"b"\r\nc  ', hidden: "SECRET" } };
  const tsv = '"[""West, coast"",""East""]"\t"a\t""b""\r\nc  "\t';
  expect(copyTSV([row], fields)).toBe(tsv);
  expect(parseTSV(tsv + "\r\n")).toEqual([['["West, coast","East"]', row.values.name, ""]]);
  expect(parseTSV('""\n\n')).toEqual([[""], [""]]);
  expect(parseTSV('a\r\n""')).toEqual([["a"], [""]]);
  const lastEmpty = copyTSV([row,{...row,values:{}}], [fields[1]]);
  expect(lastEmpty.endsWith('\n""')).toBe(true);
  expect(parseTSV(lastEmpty)).toEqual([[row.values.name],[""]]);
  const insert = planPaste(tableFixture, [], fields, [0,0], tsv);
  expect(insert.items).toEqual([{ kind: "table_insert", table: "orders", rows: [{ tags: ["b", "a"], name: row.values.name }] }]);
  const evidence = '{"id":9007199254740993}';
  const values = { evidence, time: "2026-01-02T03:04:05.123456789+08:00", ref: ["row_x","row_x"], msg: "morning://channels/ch_test/sessions/s/messages/m" };
  const copied = copyTSV([{ ...row, values }], [rowField("evidence","Text","text"), rowField("time","Created","createdAt"), rowField("ref","Links","relation"), rowField("msg","Message","url")]);
  expect(copied).toBe('"{""id"":9007199254740993}"\t2026-01-02T03:04:05.123456789+08:00\t"[""row_x"",""row_x""]"\tmorning://channels/ch_test/sessions/s/messages/m');
});

it("compares the whole rectangle, including unchanged rows, without touching outside fields or inventing old values", () => {
  const rows = [{ rowID: "a", etag: "a1", values: { name: "X", amount: 12, notes: "outside" } }, { rowID: "b", etag: "b1", values: { amount: 3 } }];
  expect(planPaste(tableFixture, rows, tableFixture.fields, [0,0], "X\t12\nY\t3").items).toEqual([{ kind: "table_update", table: "orders", updates: [
    { row: "a", set: { name: "X" }, expect: { name: "X", amount: 12 } },
    { row: "b", set: { name: "Y" }, expectMissing: ["name"], expect: { amount: 3 } },
  ] }]);
  const inputs = Array.from({length: 101}, (_, index) => `change ${index}`);
  const loaded = inputs.slice(0, 100).map((_, index) => ({ rowID: `r${index+1}`, etag: "old", values: { name: "old" } }));
  const paste = (rows: Row[], row: number, text: string) => planPaste(tableFixture, rows, tableFixture.fields, [row,0], text);
  expect(paste(loaded, 99, "A\nB").items).toEqual([{ kind: "table_update", table: "orders", updates: [{ row: "r100", set: { name: "A" }, expect: { name: "old" } }] }, { kind: "table_insert", table: "orders", rows: [{ name: "B" }] }]);
  expect(paste(loaded.slice(0,60), 0, inputs.slice(0,100).join("\n"))).toMatchObject({ updated: 60, appended: 40, items: [{ kind: "table_update" }, { kind: "table_insert" }] });
  expect(() => paste(loaded.slice(0,60), 0, inputs.join("\n"))).toThrow("101 / 100");
});

it("round-trips distinct option IDs even when a label ends in U+FEFF", () => {
  const options = [
    { id: "plain", name: "Won", color: "blue" },
    { id: "with-bom", name: "Won\uFEFF", color: "blue" },
    { id: "accent", name: "Café", color: "blue" },
  ];
  const fields = [rowField("status", "Status", "select"), rowField("tags", "Tags", "multiSelect")];
  for (const field of fields) field.config.options = options;
  const source = { rowID: "source", etag: "one", values: { status: "with-bom", tags: ["with-bom", "accent"] } };
  const target = { rowID: "target", etag: "two", values: {} };
  const text = copyTSV([source], fields);
  expect(text).toBe('Won\uFEFF\t"[""Won\uFEFF"",""Café""]"');
  expect(planPaste(tableFixture, [target], fields, [0, 0], text).items).toEqual([{
    kind: "table_update", table: tableFixture.id, updates: [{ row: "target", set: source.values, expectMissing: ["status", "tags"] }],
  }]);
  expect(planPaste(tableFixture, [target], fields, [0, 0], "\u0085Cafe\u0301\u0085").items).toMatchObject([
    { updates: [{ set: { status: "accent" } }] },
  ]);
});

it("lists actual losses and preserves the difference between empty, absent and explicit null", () => {
  const fields = [rowField("name","Name","text"),rowField("amount","Amount","number"),rowField("status","Status","select")];
  const rows = [{ rowID: "r1", etag: "one", values: { name: "Customer A", amount:12, status:null } },{ rowID: "r2", etag: "two", values: { name: "" } }];
  const plan = planPaste(tableFixture, rows, fields, [0,0], "\t\t\n\t\t");
  expect(plan.losses).toEqual(['Customer A · r1 · Name: "Customer A" → ""', `Customer A · r1 · Amount: 12 → ${wt("NotSet")}`, `Customer A · r1 · Status: null → ${wt("NotSet")}`]);
  expect(plan.items).toEqual([{ kind: "table_update", table: "orders", updates: [
    { row: "r1", set: { name:"" }, unset: ["amount","status"], expect: rows[0].values },
    { row: "r2", set: { name:"" }, expect: { name:"" }, expectMissing: ["amount","status"] },
  ] }]);
  const falsy = [rowField("n","N","number"),rowField("b","B","checkbox"),rowField("s","S","multiSelect")];
  const clears = planPaste(tableFixture, [{rowID:"r",etag:"e",values:{n:0,b:false,s:[]}}], falsy, [0,0], "\t\t");
  expect(clears.losses).toEqual(["r · N: 0", "r · B: false", "r · S: []"].map((label) => `${label} → ${wt("NotSet")}`));
  expect(planPaste(tableFixture, [], fields, [0,0], "null\t\t\n \t\t").items).toEqual([{kind:"table_insert",table:"orders",rows:[{name:"null"},{name:" "}]}]);
});

it("allows sparse rows but rejects invalid source, targets, partial dictionaries and lossy typed input", () => {
  const parse = (kind: string, value: string, config = {}) => planPaste(tableFixture, [], [{ ...rowField("value","Value",kind), config }], [0,0], `"${value.replaceAll('"', '""')}"`);
  for (const source of ['"open', "one\ttwo\nthree", '"a"junk']) expect(() => parseTSV(source)).toThrow(/1|2/);
  for (const kind of ["number", "date", "checkbox", "relation", "file", "createdBy"]) expect(() => parse(kind, "about 12")).toThrow(`${wt("Row")} 1 · Value:`);
  expect(() => planPaste(tableFixture,[],[rowField("name","Name","text"),rowField("other","Other","createdAt")], [0,0],"prefix\tsecond")).toThrow(`${wt("Row")} 1 · Other: read_only_field`);
  for (const input of ["9007199254740993","0.10000000000000001", "1e-400", " 12", "+12"]) expect(() => parse("number",input)).toThrow("invalid_number");
  expect(() => parse("number","3.50",{format:"integer"})).toThrow("invalid_number");
  expect(() => parse("date","2025-02-29T00:00:00Z",{withTime:true})).toThrow("invalid_date");
  expect(() => parse("multiSelect","a,b")).toThrow("invalid_array");
  expect(() => parse("multiSelect",'["a","a"]')).toThrow("duplicate_value");
  expect(() => planPaste(tableFixture, [], [rowField("value", "Value", "text")], [0,0], "one\ttwo")).toThrow("2 / 1");
  expect(planPaste(tableFixture,[],[tableFixture.fields[1]],[0,0],"12").items).toEqual([
    { kind: "table_insert", table: tableFixture.id, rows: [{ amount: 12 }] },
  ]);
  expect(() => planPaste(tableFixture,[],[{...rowField("s","Status","select"), optionsPage:{offset:0,total:2,complete:false},config:{options:[]}}],[0,0],"Other")).toThrow(wt("PartialOptions"));
  const date = "2024-02-29T23:59:59.123456789-04:00";
  expect(parse("date",date,{withTime:true}).items).toMatchObject([{rows:[{value:date}]}]);
  const id = "row_01arz3ndekesv9rrffq69g5fav";
  expect(parse("relation",JSON.stringify([id,id]),{multiple:true}).items).toMatchObject([{rows:[{value:[id,id]}]}]);
  const suffix = id.slice(4), file = `node_${suffix}`;
  expect(parse("file", JSON.stringify([file,file]),{multiple:true}).items).toMatchObject([{rows:[{value:[file,file]}]}]);
  for (const [kind, value] of [["file","/data/leads"],["file",`morning://files/node_${suffix}`],["relation",`morning://tables/node_${suffix}/rows/${id}`],["relation",'{"key":{"Name":"X"}}']]) {
    expect(() => parse(kind,value)).toThrow(`${wt("Row")} 1 · Value: invalid_reference`);
  }
  expect(() => parse("relation",`["${id}",{"key":{"Name":"X"}}]`,{multiple:true})).toThrow("invalid_reference");
});

it("parses CR, CRLF and LF multi-script TSV and formats localized paste errors without raw codes", () => {
  const sample = "b2中文\tEnglish-α\n第二行\tvalue-2\nlast中文\tEN-3";
  const expected = [["b2中文", "English-α"], ["第二行", "value-2"], ["last中文", "EN-3"]];
  expect(parseTSV(sample)).toEqual(expected);
  expect(parseTSV(sample.replaceAll("\n", "\r\n"))).toEqual(expected);
  expect(parseTSV(sample.replaceAll("\n", "\r"))).toEqual(expected);

  const rawCodes = /limit_exceeded|invalid_tsv|read_only_field|invalid_number|invalid_date|invalid_reference|invalid_array|duplicate_value|unknown_option|invalid_value/;
  const cases: (() => unknown)[] = [
    () => planPaste(tableFixture, [], tableFixture.fields, [0, 0], Array.from({ length: 114 }, (_, i) => `r${i}`).join("\n")),
    () => planPaste(tableFixture, [], [rowField("name", "Name", "text")], [0, 0], "a\tb"),
    () => planPaste(tableFixture, [], [rowField("created", "Created", "createdAt")], [0, 0], "x"),
    () => planPaste(tableFixture, [], [rowField("amount", "Amount", "number")], [0, 0], "oops"),
    () => planPaste(tableFixture, [], [rowField("when", "When", "date")], [0, 0], "not-a-date"),
    () => planPaste(tableFixture, [], [rowField("link", "Link", "relation")], [0, 0], "/bad/path"),
    () => planPaste(tableFixture, [], [rowField("tags", "Tags", "multiSelect")], [0, 0], "a,b"),
    () => parseTSV('"a"junk'),
  ];
  try {
    for (const locale of ["en", "zh-Hans"] as const) {
      chooseLocale(locale);
      for (const run of cases) {
        let caught: unknown;
        try { run(); } catch (err) { caught = err; }
        expect(caught).toBeInstanceOf(PasteError);
        const formatted = formatPasteError((caught as PasteError).detail);
        expect(formatted.length).toBeGreaterThan(0);
        expect(formatted).not.toMatch(rawCodes);
      }
      const limitDetail = { code: "paste_rows_limit" as const, row: 9, field: "A", actual: 114, limit: 100 };
      const limitText = formatPasteError(limitDetail);
      expect(limitText).toContain("100");
      expect(limitText).toContain("114");
      expect(limitText).not.toMatch(rawCodes);
    }
  } finally {
    chooseLocale("");
  }
});
