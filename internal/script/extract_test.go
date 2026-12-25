package script

import (
	"testing"
)

func TestExtractCodeBlock(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		doc      string
		wantCode string
		wantFile string
		wantErr  bool
	}{
		{
			name:     "ts block after prose and json",
			doc:      "# Guide\n\n```json\n{\"a\":1}\n```\n\n```ts\nexport default (x: any) => ({ ok: true })\n```\n",
			wantCode: "export default (x: any) => ({ ok: true })",
			wantFile: "script.ts",
		},
		{
			name:     "javascript block with extra info",
			doc:      "Intro\n~~~javascript title=\"demo\"\nexport default () => 42\n~~~\n",
			wantCode: "export default () => 42",
			wantFile: "script.js",
		},
		{
			name:    "missing script block",
			doc:     "# Just text\n```python\nprint(1)\n```\n",
			wantErr: true,
		},
		{
			name:    "unclosed fence",
			doc:     "```ts\nexport default () => 1\n",
			wantErr: true,
		},
		{
			name:    "empty code block",
			doc:     "```js\n   \n```\n",
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, file, err := ExtractCodeBlock(tc.doc)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got code=%q file=%q", code, file)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if code != tc.wantCode || file != tc.wantFile {
				t.Fatalf("got (%q, %q), want (%q, %q)", code, file, tc.wantCode, tc.wantFile)
			}
		})
	}
}
