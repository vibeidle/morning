package main

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func mustParseReleaseWorkflow(t *testing.T, raw string) releaseWorkflow {
	t.Helper()
	var workflow releaseWorkflow
	if err := yaml.Unmarshal([]byte(raw), &workflow); err != nil {
		t.Fatalf("unmarshal workflow: %v", err)
	}
	return workflow
}

func validReleaseWorkflowYAML() string {
	return `
jobs:
  verify:
    outputs:
      sha: ${{ steps.verify.outputs.sha }}
    steps:
      - uses: actions/checkout@v7
        with:
          persist-credentials: false
      - id: verify
        run: |
          bash scripts/release-publish.sh verify "$GITHUB_REF_NAME"
          sha="$(git rev-parse HEAD)"
          printf 'sha=%s\n' "$sha" >> "$GITHUB_OUTPUT"
  verify-go:
    needs: verify
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ needs.verify.outputs.sha }}
          persist-credentials: false
  verify-web-static:
    needs: verify
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ needs.verify.outputs.sha }}
          persist-credentials: false
  verify-web-test:
    needs: verify
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ needs.verify.outputs.sha }}
          persist-credentials: false
  build:
    needs: [verify, verify-go, verify-web-static, verify-web-test]
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ needs.verify.outputs.sha }}
          persist-credentials: false
      - uses: actions/upload-artifact@v4
        with:
          name: morning-binaries
          path: dist/morning-binaries.tar.gz
          if-no-files-found: error
  release:
    needs: [verify, verify-go, verify-web-static, verify-web-test, build]
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ needs.verify.outputs.sha }}
          persist-credentials: false
      - uses: actions/download-artifact@v4
        with:
          name: morning-binaries
          path: dist
  image:
    needs: [verify, verify-go, verify-web-static, verify-web-test, build]
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ needs.verify.outputs.sha }}
          persist-credentials: false
      - uses: actions/download-artifact@v4
        with:
          name: morning-binaries
          path: dist
`
}

func TestCheckReleaseWorkflowRepository(t *testing.T) {
	t.Parallel()
	if err := checkReleaseWorkflow("../.."); err != nil {
		t.Fatalf("checkReleaseWorkflow failed on repository release.yml: %v", err)
	}
	workflow, err := readReleaseWorkflow("../../.github/workflows/release.yml")
	if err != nil {
		t.Fatalf("readReleaseWorkflow failed: %v", err)
	}
	for _, name := range []string{"verify", "verify-go", "verify-web-static", "verify-web-test", "build", "release", "image"} {
		if _, ok := workflow.Jobs[name]; !ok {
			t.Fatalf("repository release.yml missing job %q", name)
		}
	}
}

func TestValidateReleaseWorkflowBaseline(t *testing.T) {
	t.Parallel()
	workflow := mustParseReleaseWorkflow(t, validReleaseWorkflowYAML())
	if err := validateReleaseWorkflow(workflow); err != nil {
		t.Fatalf("expected valid release workflow to pass, got: %v", err)
	}
}

func TestValidateReleaseWorkflowRejections(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		mutate  func(workflow *releaseWorkflow)
		wantErr string
	}{
		{
			name: "missing verify-go job",
			mutate: func(w *releaseWorkflow) {
				delete(w.Jobs, "verify-go")
			},
			wantErr: "jobs.verify-go",
		},
		{
			name: "missing verify-web-static job",
			mutate: func(w *releaseWorkflow) {
				delete(w.Jobs, "verify-web-static")
			},
			wantErr: "jobs.verify-web-static",
		},
		{
			name: "missing verify-web-test job",
			mutate: func(w *releaseWorkflow) {
				delete(w.Jobs, "verify-web-test")
			},
			wantErr: "jobs.verify-web-test",
		},
		{
			name: "verify-go missing needs verify",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["verify-go"]
				job.Needs = yaml.Node{}
				w.Jobs["verify-go"] = job
			},
			wantErr: "jobs.verify-go.needs",
		},
		{
			name: "verify-go missing checkout",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["verify-go"]
				job.Steps = nil
				w.Jobs["verify-go"] = job
			},
			wantErr: "jobs.verify-go",
		},
		{
			name: "verify-go unpinned checkout ref",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["verify-go"]
				job.Steps[0].With = map[string]string{"persist-credentials": "false"}
				w.Jobs["verify-go"] = job
			},
			wantErr: "needs.verify.outputs.sha",
		},
		{
			name: "verify-web-static unpinned checkout ref",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["verify-web-static"]
				job.Steps[0].With = map[string]string{"ref": "${{ github.sha }}"}
				w.Jobs["verify-web-static"] = job
			},
			wantErr: "needs.verify.outputs.sha",
		},
		{
			name: "verify-web-test unsafe if always",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["verify-web-test"]
				job.If = "always()"
				w.Jobs["verify-web-test"] = job
			},
			wantErr: "jobs.verify-web-test.if",
		},
		{
			name: "build omits verify-go from needs",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["build"]
				_ = job.Needs.Encode([]string{"verify", "verify-web-static", "verify-web-test"})
				w.Jobs["build"] = job
			},
			wantErr: "jobs.build.needs",
		},
		{
			name: "build omits verify-web-static from needs",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["build"]
				_ = job.Needs.Encode([]string{"verify", "verify-go", "verify-web-test"})
				w.Jobs["build"] = job
			},
			wantErr: "jobs.build.needs",
		},
		{
			name: "build omits verify-web-test from needs",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["build"]
				_ = job.Needs.Encode([]string{"verify", "verify-go", "verify-web-static"})
				w.Jobs["build"] = job
			},
			wantErr: "jobs.build.needs",
		},
		{
			name: "release omits verify-go from needs",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["release"]
				_ = job.Needs.Encode([]string{"verify", "verify-web-static", "verify-web-test", "build"})
				w.Jobs["release"] = job
			},
			wantErr: "jobs.release.needs",
		},
		{
			name: "image omits verify-web-test from needs",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["image"]
				_ = job.Needs.Encode([]string{"verify", "verify-go", "verify-web-static", "build"})
				w.Jobs["image"] = job
			},
			wantErr: "jobs.image.needs",
		},
		{
			name: "build unsafe if always bypasses verification",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["build"]
				job.If = "always()"
				w.Jobs["build"] = job
			},
			wantErr: "jobs.build.if",
		},
		{
			name: "build unsafe if checks only verify and bypasses verify-go",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["build"]
				job.If = "${{ always() && needs.verify.result == 'success' }}"
				w.Jobs["build"] = job
			},
			wantErr: "jobs.build.if",
		},
		{
			name: "release unsafe if always bypasses verification",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["release"]
				job.If = "always()"
				w.Jobs["release"] = job
			},
			wantErr: "jobs.release.if",
		},
		{
			name: "image unsafe if always bypasses verification",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["image"]
				job.If = "${{ always() }}"
				w.Jobs["image"] = job
			},
			wantErr: "jobs.image.if",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			workflow := mustParseReleaseWorkflow(t, validReleaseWorkflowYAML())
			tc.mutate(&workflow)
			err := validateReleaseWorkflow(workflow)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %q", tc.wantErr, err.Error())
			}
		})
	}
}
