package main

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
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
      public_key: ${{ steps.verify.outputs.public_key }}
    steps:
      - uses: actions/checkout@v7
        with:
          persist-credentials: false
      - id: verify
        run: |
          bash scripts/release-publish.sh verify "$GITHUB_REF_NAME"
          sha="$(git rev-parse HEAD)"
          pub="${MORNING_UPDATE_PUBLIC_KEY:-}"
          if [[ -z "$pub" ]]; then
            pub="$(go run ./internal/update/release public-key)"
          fi
          printf 'sha=%s\n' "$sha" >> "$GITHUB_OUTPUT"
          printf 'public_key=%s\n' "$pub" >> "$GITHUB_OUTPUT"
  gate:
    needs: verify
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ needs.verify.outputs.sha }}
          persist-credentials: false
      - run: bash scripts/release-check.sh "${{ needs.verify.outputs.sha }}" "$GITHUB_REPOSITORY" --wait 600
  compile:
    needs: verify
    strategy:
      matrix:
        include:
          - target: linux/amd64
            artifact: linux-amd64
            upload_path: dist/linux_amd64/morning
          - target: linux/arm64
            artifact: linux-arm64
            upload_path: dist/linux_arm64/morning
          - target: darwin/arm64
            artifact: darwin-arm64
            upload_path: dist/darwin_arm64/morning
          - target: windows/amd64
            artifact: windows-amd64
            upload_path: |
              dist/morning_windows_amd64.exe
              dist/install.ps1
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ needs.verify.outputs.sha }}
          persist-credentials: false
      - run: bash scripts/build.sh target "${{ matrix.target }}"
      - uses: actions/upload-artifact@v7
        with:
          name: morning-target-${{ matrix.artifact }}
          path: ${{ matrix.upload_path }}
          if-no-files-found: error
          compression-level: "0"
  package-macos:
    needs: [verify, compile]
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ needs.verify.outputs.sha }}
          persist-credentials: false
      - uses: actions/download-artifact@v8
        with:
          name: morning-target-darwin-arm64
          path: dist/darwin_arm64
      - run: bash scripts/build.sh package-macos
      - uses: actions/upload-artifact@v7
        with:
          name: morning-macos-signed
          path: |
            dist/morning_darwin_arm64.dmg
            dist/morning_darwin_arm64.tar.gz
          if-no-files-found: error
          compression-level: "0"
  image:
    needs: [verify, gate, compile]
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ needs.verify.outputs.sha }}
          persist-credentials: false
      - uses: actions/download-artifact@v8
        with:
          name: morning-target-linux-amd64
          path: dist/linux_amd64
      - uses: actions/download-artifact@v8
        with:
          name: morning-target-linux-arm64
          path: dist/linux_arm64
      - run: bash scripts/release-publish.sh image-stage "$MORNING_VERSION"
  publish:
    needs: [verify, gate, compile, package-macos, image]
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ needs.verify.outputs.sha }}
          persist-credentials: false
      - uses: actions/download-artifact@v8
        with:
          name: morning-macos-signed
          path: dist
      - uses: actions/download-artifact@v8
        with:
          name: morning-target-windows-amd64
          path: dist
      - run: bash scripts/build.sh sign-release
      - run: bash scripts/release-publish.sh release "$MORNING_VERSION"
      - run: bash scripts/release-publish.sh image-latest "$MORNING_VERSION"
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
	for _, name := range []string{"verify", "gate", "compile", "package-macos", "image", "publish"} {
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
			name: "missing verify job",
			mutate: func(w *releaseWorkflow) {
				delete(w.Jobs, "verify")
			},
			wantErr: "jobs.verify",
		},
		{
			name: "verify missing public_key output",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["verify"]
				delete(job.Outputs, "public_key")
				w.Jobs["verify"] = job
			},
			wantErr: "jobs.verify.outputs.public_key",
		},
		{
			name: "missing gate job",
			mutate: func(w *releaseWorkflow) {
				delete(w.Jobs, "gate")
			},
			wantErr: "jobs.gate",
		},
		{
			name: "missing compile job",
			mutate: func(w *releaseWorkflow) {
				delete(w.Jobs, "compile")
			},
			wantErr: "jobs.compile",
		},
		{
			name: "missing package-macos job",
			mutate: func(w *releaseWorkflow) {
				delete(w.Jobs, "package-macos")
			},
			wantErr: "jobs.package-macos",
		},
		{
			name: "missing image job",
			mutate: func(w *releaseWorkflow) {
				delete(w.Jobs, "image")
			},
			wantErr: "jobs.image",
		},
		{
			name: "missing publish job",
			mutate: func(w *releaseWorkflow) {
				delete(w.Jobs, "publish")
			},
			wantErr: "jobs.publish",
		},
		{
			name: "gate missing needs verify",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["gate"]
				job.Needs = yaml.Node{}
				w.Jobs["gate"] = job
			},
			wantErr: "jobs.gate.needs",
		},
		{
			name: "gate unpinned checkout ref",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["gate"]
				job.Steps[0].With = map[string]string{"persist-credentials": "false"}
				w.Jobs["gate"] = job
			},
			wantErr: "needs.verify.outputs.sha",
		},
		{
			name: "compile unpinned checkout ref",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["compile"]
				job.Steps[0].With = map[string]string{"ref": "${{ github.sha }}"}
				w.Jobs["compile"] = job
			},
			wantErr: "needs.verify.outputs.sha",
		},
		{
			name: "compile unsafe if always",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["compile"]
				job.If = "always()"
				w.Jobs["compile"] = job
			},
			wantErr: "jobs.compile.if",
		},
		{
			name: "compile missing upload if-no-files-found error",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["compile"]
				job.Steps[2].With["if-no-files-found"] = "warn"
				w.Jobs["compile"] = job
			},
			wantErr: "jobs.compile",
		},
		{
			name: "compile private key leaked in step env",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["compile"]
				job.Steps[1].Env = map[string]string{
					"MORNING_UPDATE_PRIVATE_KEY": "${{ secrets.MORNING_UPDATE_PRIVATE_KEY }}",
				}
				w.Jobs["compile"] = job
			},
			wantErr: "MORNING_UPDATE_PRIVATE_KEY",
		},
		{
			name: "compile private key leaked in step run",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["compile"]
				job.Steps[1].Run = "echo \"$MORNING_UPDATE_PRIVATE_KEY\""
				w.Jobs["compile"] = job
			},
			wantErr: "MORNING_UPDATE_PRIVATE_KEY",
		},
		{
			name: "compile private key leaked in job env",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["compile"]
				job.Env = map[string]string{
					"KEY": "${{ secrets.MORNING_UPDATE_PRIVATE_KEY }}",
				}
				w.Jobs["compile"] = job
			},
			wantErr: "MORNING_UPDATE_PRIVATE_KEY",
		},
		{
			name: "compile private key leaked lowercase in step env",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["compile"]
				job.Steps[1].Env = map[string]string{
					"KEY": "${{ secrets.morning_update_private_key }}",
				}
				w.Jobs["compile"] = job
			},
			wantErr: "MORNING_UPDATE_PRIVATE_KEY",
		},
		{
			name: "compile private key leaked mixed-case in job env",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["compile"]
				job.Env = map[string]string{
					"KEY": "${{ secrets.Morning_Update_Private_Key }}",
				}
				w.Jobs["compile"] = job
			},
			wantErr: "MORNING_UPDATE_PRIVATE_KEY",
		},
		{
			name: "compile private key leaked lowercase in step run",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["compile"]
				job.Steps[1].Run = "echo \"$morning_update_private_key\""
				w.Jobs["compile"] = job
			},
			wantErr: "MORNING_UPDATE_PRIVATE_KEY",
		},
		{
			name: "compile private key leaked mixed-case in step with",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["compile"]
				job.Steps[0].With["token"] = "${{ secrets.Morning_Update_Private_Key }}"
				w.Jobs["compile"] = job
			},
			wantErr: "MORNING_UPDATE_PRIVATE_KEY",
		},
		{
			name: "compile hardcoded single matrix artifact name",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["compile"]
				job.Steps[2].With["name"] = "morning-target-windows-amd64"
				w.Jobs["compile"] = job
			},
			wantErr: "jobs.compile",
		},
		{
			name: "compile matrix missing darwin-arm64 artifact",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["compile"]
				job.Strategy.Matrix.Include = append(job.Strategy.Matrix.Include[:2], job.Strategy.Matrix.Include[3:]...)
				w.Jobs["compile"] = job
			},
			wantErr: "morning-target-darwin-arm64",
		},
		{
			name: "package-macos private key leaked lowercase in step env",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["package-macos"]
				job.Steps[2].Env = map[string]string{
					"KEY": "${{ secrets.morning_update_private_key }}",
				}
				w.Jobs["package-macos"] = job
			},
			wantErr: "MORNING_UPDATE_PRIVATE_KEY",
		},
		{
			name: "package-macos private key leaked mixed-case in job env",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["package-macos"]
				job.Env = map[string]string{
					"KEY": "${{ secrets.Morning_Update_Private_Key }}",
				}
				w.Jobs["package-macos"] = job
			},
			wantErr: "MORNING_UPDATE_PRIVATE_KEY",
		},
		{
			name: "package-macos omits compile from needs",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["package-macos"]
				_ = job.Needs.Encode([]string{"verify"})
				w.Jobs["package-macos"] = job
			},
			wantErr: "jobs.package-macos.needs",
		},
		{
			name: "package-macos cross-run artifact download",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["package-macos"]
				job.Steps[1].With["run-id"] = "12345"
				w.Jobs["package-macos"] = job
			},
			wantErr: "jobs.package-macos",
		},
		{
			name: "package-macos missing signed upload",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["package-macos"]
				job.Steps = job.Steps[:3]
				w.Jobs["package-macos"] = job
			},
			wantErr: "jobs.package-macos",
		},
		{
			name: "image omits gate from needs",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["image"]
				_ = job.Needs.Encode([]string{"verify", "compile"})
				w.Jobs["image"] = job
			},
			wantErr: "jobs.image.needs",
		},
		{
			name: "image unsafe if always bypasses gate",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["image"]
				job.If = "${{ always() && needs.verify.result == 'success' && needs.compile.result == 'success' }}"
				w.Jobs["image"] = job
			},
			wantErr: "jobs.image.if",
		},
		{
			name: "image missing linux arm64 artifact download",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["image"]
				job.Steps = append(job.Steps[:2], job.Steps[3:]...)
				w.Jobs["image"] = job
			},
			wantErr: "jobs.image",
		},
		{
			name: "image cross-repo artifact download",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["image"]
				job.Steps[1].With["repository"] = "other/repo"
				w.Jobs["image"] = job
			},
			wantErr: "jobs.image",
		},
		{
			name: "publish omits gate from needs",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["publish"]
				_ = job.Needs.Encode([]string{"verify", "compile", "package-macos", "image"})
				w.Jobs["publish"] = job
			},
			wantErr: "jobs.publish.needs",
		},
		{
			name: "publish omits package-macos from needs",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["publish"]
				_ = job.Needs.Encode([]string{"verify", "gate", "compile", "image"})
				w.Jobs["publish"] = job
			},
			wantErr: "jobs.publish.needs",
		},
		{
			name: "publish omits image from needs",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["publish"]
				_ = job.Needs.Encode([]string{"verify", "gate", "compile", "package-macos"})
				w.Jobs["publish"] = job
			},
			wantErr: "jobs.publish.needs",
		},
		{
			name: "publish unsafe if always bypasses gate",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["publish"]
				job.If = "always()"
				w.Jobs["publish"] = job
			},
			wantErr: "jobs.publish.if",
		},
		{
			name: "publish missing windows artifact download",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["publish"]
				job.Steps = append(job.Steps[:2], job.Steps[3:]...)
				w.Jobs["publish"] = job
			},
			wantErr: "jobs.publish",
		},
		{
			name: "publish cross-run artifact download",
			mutate: func(w *releaseWorkflow) {
				job := w.Jobs["publish"]
				job.Steps[1].With["run-id"] = "99999"
				w.Jobs["publish"] = job
			},
			wantErr: "jobs.publish",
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
