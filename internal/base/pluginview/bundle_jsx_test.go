package pluginview

import (
	"regexp"
	"strings"
	"testing"
)

func TestBundleTSXCounterDirectEntryWithBuiltinPreactRuntime(t *testing.T) {
	t.Parallel()
	counterTSX := `import { useState } from "react";
import { useEffect } from "preact/hooks";

export default function Counter() {
  const [count, setCount] = useState(0);
  useEffect(() => {
    document.title = "Count: " + count;
  }, [count]);
  return (
    <main className="mk-page">
      <section className="mk-card">
        <h1>Counter: {count}</h1>
        <button id="inc" onClick={() => setCount((c) => c + 1)}>
          Increment
        </button>
      </section>
    </main>
  );
}
`
	doc, err := BundleWeb(t.Context(), Snapshot{
		Entry: "src/counter.tsx",
		Files: map[string][]byte{
			"src/counter.tsx": []byte(counterTSX),
		},
	})
	if err != nil {
		t.Fatalf("BundleWeb failed for direct .tsx entry: %v", err)
	}
	respBytes, _ := renderPreparedResponse(t, doc, "NONCE3DCOUNTER123456", SchemeLight)
	resp := string(respBytes)

	if !strings.Contains(resp, `<div id="root"></div>`) {
		t.Fatalf("missing auto-generated #root mount container in shell HTML")
	}
	if !strings.Contains(resp, `Counter: `) || !strings.Contains(resp, `Increment`) {
		t.Fatalf("bundled counter component output missing expected strings")
	}
	for _, bareImport := range []string{
		`from "react"`,
		`from "preact"`,
		`from "preact/hooks"`,
		`from "preact/jsx-runtime"`,
		`from "react-dom/client"`,
	} {
		if strings.Contains(resp, bareImport) {
			t.Fatalf("bundled output must not contain unresolved bare import %s", bareImport)
		}
	}
}

func TestBundleDirectTSEntryWithoutDefaultExportAndReactDOMClient(t *testing.T) {
	t.Parallel()
	manualTSX := `import { createRoot } from "react-dom/client";
import { Fragment } from "preact";

function App() {
  return (
    <Fragment>
      <p>Manual Mount</p>
    </Fragment>
  );
}

const el = document.getElementById("root");
if (el) {
  createRoot(el).render(<App />);
}
`
	doc, err := BundleWeb(t.Context(), Snapshot{
		Entry: "view/manual.tsx",
		Files: map[string][]byte{
			"view/manual.tsx": []byte(manualTSX),
		},
	})
	if err != nil {
		t.Fatalf("BundleWeb failed for react-dom/client manual mount: %v", err)
	}
	respBytes, _ := renderPreparedResponse(t, doc, "NONCE3DMANUAL123456", SchemeDark)
	resp := string(respBytes)
	if !strings.Contains(resp, "Manual Mount") {
		t.Fatalf("missing manual mount output")
	}
	if strings.Contains(resp, `from "react-dom/client"`) {
		t.Fatalf("unresolved react-dom/client bare import remained in bundle")
	}

	plainTS := `const el = document.getElementById("root");
if (el) {
  el.textContent = "Plain TS Entry";
}
`
	docTS, err := BundleWeb(t.Context(), Snapshot{
		Entry: "view/plain.ts",
		Files: map[string][]byte{
			"view/plain.ts": []byte(plainTS),
		},
	})
	if err != nil {
		t.Fatalf("BundleWeb failed for plain .ts entry: %v", err)
	}
	respTSBytes, _ := renderPreparedResponse(t, docTS, "NONCE3DPLAIN123456", SchemeLight)
	if !strings.Contains(string(respTSBytes), "Plain TS Entry") {
		t.Fatalf("missing plain .ts entry output")
	}
}

func TestBundleRejectsUnknownBarePackageImport(t *testing.T) {
	t.Parallel()
	_, err := BundleWeb(t.Context(), Snapshot{
		Entry: "src/app.tsx",
		Files: map[string][]byte{
			"src/app.tsx": []byte(`import _ from "lodash"; export default function App() { return <div>{String(_)}</div>; }`),
		},
	})
	if err == nil {
		t.Fatal("expected error for unknown bare import lodash")
	}
	if !strings.Contains(err.Error(), "lodash") {
		t.Fatalf("expected error to name lodash, got: %v", err)
	}
	if !strings.Contains(err.Error(), "src/app.tsx:1:") {
		t.Fatalf("expected file:line:col in bare import error, got: %v", err)
	}
}

func TestBundleWebSyntaxErrorIncludesFileLineCol(t *testing.T) {
	t.Parallel()
	brokenTSX := strings.Join([]string{
		`import { useState } from "react";`,
		`export default function Broken() {`,
		`  const [x, setX] = useState(0);`,
		`  const bad = ;`,
		`  return <div>{x}</div>;`,
		`}`,
	}, "\n")
	_, err := BundleWeb(t.Context(), Snapshot{
		Entry: "src/broken.tsx",
		Files: map[string][]byte{
			"src/broken.tsx": []byte(brokenTSX),
		},
	})
	if err == nil {
		t.Fatal("expected syntax error for broken.tsx")
	}
	locPattern := regexp.MustCompile(`src/broken\.tsx:4:\d+:`)
	if !locPattern.MatchString(err.Error()) {
		t.Fatalf("expected error to contain src/broken.tsx:4:<col>:, got: %v", err)
	}
}
