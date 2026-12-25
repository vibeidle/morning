package model

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestWorkspacePatchMatching(t *testing.T) {
	for _, tc := range []struct {
		name, body, chunks, want, level, code string
	}{
		{"retained hard break", "标题  \r\nold\n尾\r", "@@\n 标题\n-old\n+new", "标题  \r\nnew\r\n尾\r", "trim_end", ""},
		{"deletion stays exact", "标题\nold  \n尾\n", "@@\n 标题\n-old\n+new", "", "", "context_not_found"},
		{"ambiguous first level", "a\nx\na\nx\n a\nx\n", "@@\n a\n-x\n+y", "", "", "ambiguous_context"},
		{"punctuation context", "“Hi”—世界\nold\n", "@@\n \"Hi\"-世界\n-old\n+new", "“Hi”—世界\nnew\n", "normalized", ""},
		{"later chunk fails", "a\nx\n", "@@\n a\n-x\n+y\n@@\n-missing\n+z", "", "", "context_not_found"},
		{"no final newline", "a\nx", "@@\n a\n-x\n+y", "a\ny", "exact", ""},
		{"EOF insertion", "a", "@@\n+b\n*** End of File", "a\nb", "exact", ""},
		{"unanchored insertion", "a\n", "@@\n+b", "", "", "context_required"},
		{"EOF remains EOF", "a\nx\ntail\n", "@@\n a\n-x\n+y\n*** End of File", "", "", "context_not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ParseWorkspacePatch("*** Begin Patch\n*** Request ID: 019abcde-1234-7000-8000-000000000001\n*** Update File: /data/a.md\n*** If Match: etag\n" + tc.chunks + "\n*** End Patch\n")
			if err != nil {
				t.Fatal(err)
			}
			out, err := p.Sections[0].Apply(tc.body)
			if tc.code != "" {
				if err == nil || err.Code != tc.code {
					t.Fatalf("wanted %s, got %+v", tc.code, err)
				}
				if out.Content != "" {
					t.Fatalf("failed section exposed partial document: %q", out.Content)
				}
				return
			}
			if err != nil || out.Content != tc.want || out.MatchLevel != tc.level {
				t.Fatalf("got %+v, %v; want %q (%s)", out, err, tc.want, tc.level)
			}
		})
	}
}

func TestWorkspacePatchGrammar(t *testing.T) {
	const header = "*** Begin Patch\n*** Request ID: 019abcde-1234-7000-8000-000000000001\n"
	for _, body := range []string{
		"*** Atomic: file\n*** Atomic: patch\n*** Add File: /data/a.md\n+x\n",
		"*** Add File: data/a\n+x\n",
		"*** Add File: /data/../a.md\n+x\n",
		"*** Update File: /data/a.md\n@@\n-x\n+y\n",
		"*** Add File: /data/a.md\n+x\n*** Request ID: x\n",
		"*** Add File: /data/a.md\n+x\n*** Add File: /data/a.md\n+y\n",
		"*** Add Directory: /data/new\n*** Add File: /data/new/a.md\n+x\n",
		"*** Move Directory: /data/a\n*** If Match: x\n*** Move to: /data/a/b\n",
	} {
		if _, err := ParseWorkspacePatch(header + body + "*** End Patch\n"); err == nil {
			t.Fatalf("accepted invalid patch: %s", body)
		}
	}
	if p, err := ParseWorkspacePatch(header + "*** Add File: /data/a\n+x\n*** End Patch\n"); err != nil || len(p.Sections) != 1 || p.Sections[0].Path != "/data/a" {
		t.Fatalf("suffixless document patch: %+v %v", p, err)
	}
	p, err := ParseWorkspacePatch(header + "*** Atomic: patch\n*** Add Directory: /data/new\n*** Add File: /data/new/a.md\n+x\n*** End Patch\n")
	if err != nil || len(p.Sections) != 2 {
		t.Fatalf("atomic directory creation: %+v %v", p, err)
	}
	if _, err := ParseWorkspacePatch(header + strings.Repeat("x", 1<<20)); err == nil || err.Code != "limit_exceeded" {
		t.Fatalf("oversize: %v", err)
	}
}

func TestWorkspacePatchCandidateBudget(t *testing.T) {
	line := strings.Repeat("中", 1000)
	section := WorkspacePatchSection{Chunks: []WorkspacePatchChunk{{Line: 5, Lines: []string{" " + line, "-old", "+new"}}}}
	_, err := section.Apply(strings.Repeat(line+"\nold\n", 5))
	if err == nil || err.Code != "ambiguous_context" || len(err.Candidates) != 3 {
		t.Fatalf("missing bounded candidates: %+v", err)
	}
	for i, c := range err.Candidates {
		if c.Line != i*2+1 || len(c.Snippet) > 2<<10 || !utf8.ValidString(c.Snippet) {
			t.Fatalf("invalid diagnostic: %+v", c)
		}
	}
}
