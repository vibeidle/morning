package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

type releaseWorkflow struct {
	Jobs map[string]releaseJob `yaml:"jobs"`
}
type releaseJob struct {
	Needs    yaml.Node         `yaml:"needs"`
	If       string            `yaml:"if"`
	Outputs  map[string]string `yaml:"outputs"`
	Env      map[string]string `yaml:"env"`
	Strategy releaseStrategy   `yaml:"strategy"`
	Steps    []releaseStep     `yaml:"steps"`
}
type releaseStrategy struct {
	Matrix releaseMatrix `yaml:"matrix"`
}
type releaseMatrix struct {
	Include []map[string]string `yaml:"include"`
}
type releaseStep struct {
	ID   string            `yaml:"id"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	Env  map[string]string `yaml:"env"`
	With map[string]string `yaml:"with"`
}

type releaseArtifactSpec struct {
	name       string
	namePrefix bool
	path       string
}

type releaseJobSpec struct {
	name                  string
	requiredNeeds         []string
	uploads               []releaseArtifactSpec
	requiredMatrixUploads []string
	downloads             []releaseArtifactSpec
	forbidPrivKey         bool
}

var releasePipelineSpecs = []releaseJobSpec{
	{
		name:          "gate",
		requiredNeeds: []string{"verify"},
	},
	{
		name:          "compile",
		requiredNeeds: []string{"verify"},
		uploads: []releaseArtifactSpec{
			{name: "morning-target-", namePrefix: true},
		},
		requiredMatrixUploads: []string{
			"morning-target-linux-amd64",
			"morning-target-linux-arm64",
			"morning-target-darwin-arm64",
			"morning-target-windows-amd64",
		},
		forbidPrivKey: true,
	},
	{
		name:          "package-macos",
		requiredNeeds: []string{"verify", "compile"},
		downloads: []releaseArtifactSpec{
			{name: "morning-target-darwin-arm64", path: "dist/darwin_arm64"},
		},
		uploads: []releaseArtifactSpec{
			{name: "morning-macos-signed"},
		},
		forbidPrivKey: true,
	},
	{
		name:          "image",
		requiredNeeds: []string{"verify", "gate", "compile"},
		downloads: []releaseArtifactSpec{
			{name: "morning-target-linux-amd64", path: "dist/linux_amd64"},
			{name: "morning-target-linux-arm64", path: "dist/linux_arm64"},
		},
	},
	{
		name:          "publish",
		requiredNeeds: []string{"verify", "gate", "compile", "package-macos", "image"},
		downloads: []releaseArtifactSpec{
			{name: "morning-macos-signed", path: "dist"},
			{name: "morning-target-windows-amd64", path: "dist"},
		},
	},
}

func readReleaseWorkflow(path string) (releaseWorkflow, error) {
	var workflow releaseWorkflow
	data, err := os.ReadFile(path)
	if err != nil {
		return workflow, err
	}
	err = yaml.Unmarshal(data, &workflow)
	return workflow, err
}

func releaseVerifyScript(workflow releaseWorkflow) (string, error) {
	job, ok := workflow.Jobs["verify"]
	if !ok {
		return "", fmt.Errorf("jobs.verify: missing job")
	}
	for _, step := range job.Steps {
		if step.ID != "" && workflowReference(job.Outputs["sha"], "steps."+step.ID+".outputs.sha") && step.Run != "" {
			return step.Run, nil
		}
	}
	return "", fmt.Errorf("jobs.verify.outputs.sha: missing verification script")
}

var workflowQuotedString = regexp.MustCompile(`'(?:[^']|'')*'`)

func workflowReference(value, want string) bool {
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "${{") || !strings.HasSuffix(value, "}}") {
		return false
	}
	expression, err := parseWorkflowExpression(value[3 : len(value)-2])
	return err == nil && strings.Join(workflowPath(expression), ".") == want
}

func workflowPath(expr *workflowExpr) []string {
	switch expr.op {
	case "name":
		return []string{expr.value}
	case "property":
		if parent := workflowPath(expr.args[0]); parent != nil {
			return append(parent, expr.value)
		}
	}
	return nil
}

func checkReleaseWorkflow(root string) error {
	workflow, err := readReleaseWorkflow(filepath.Join(root, ".github/workflows/release.yml"))
	if err != nil {
		return err
	}
	return validateReleaseWorkflow(workflow)
}

func decodeWorkflowNeeds(name string, node yaml.Node) ([]string, error) {
	if node.Kind == 0 {
		return nil, nil
	}
	if node.Kind == yaml.ScalarNode {
		return []string{node.Value}, nil
	}
	var needs []string
	if err := node.Decode(&needs); err != nil {
		return nil, fmt.Errorf("jobs.%s.needs: %w", name, err)
	}
	return needs, nil
}

var workflowMatrixExpr = regexp.MustCompile(`\$\{\{\s*matrix\.([A-Za-z0-9_-]+)\s*\}\}`)

func containsFold(haystack, needle string) bool {
	return strings.Contains(strings.ToLower(haystack), needle)
}

func jobReferencesText(job releaseJob, needle string) bool {
	needle = strings.ToLower(needle)
	for k, v := range job.Env {
		if containsFold(k, needle) || containsFold(v, needle) {
			return true
		}
	}
	for _, step := range job.Steps {
		if containsFold(step.Run, needle) {
			return true
		}
		for k, v := range step.Env {
			if containsFold(k, needle) || containsFold(v, needle) {
				return true
			}
		}
		for k, v := range step.With {
			if containsFold(k, needle) || containsFold(v, needle) {
				return true
			}
		}
	}
	return false
}

func expandMatrixTemplate(template string, entry map[string]string) string {
	return workflowMatrixExpr.ReplaceAllStringFunc(template, func(match string) string {
		parts := workflowMatrixExpr.FindStringSubmatch(match)
		if len(parts) != 2 {
			return match
		}
		return entry[parts[1]]
	})
}

func validateMatrixUploads(spec releaseJobSpec, job releaseJob) error {
	if len(spec.requiredMatrixUploads) == 0 {
		return nil
	}
	if len(job.Strategy.Matrix.Include) == 0 {
		return fmt.Errorf("jobs.%s.strategy.matrix.include: must define matrix targets", spec.name)
	}
	seen := map[string]bool{}
	for _, step := range job.Steps {
		if !strings.HasPrefix(step.Uses, "actions/upload-artifact@") {
			continue
		}
		for _, entry := range job.Strategy.Matrix.Include {
			name := strings.TrimSpace(expandMatrixTemplate(step.With["name"], entry))
			path := strings.TrimSpace(expandMatrixTemplate(step.With["path"], entry))
			if name == "" || path == "" {
				return fmt.Errorf("jobs.%s: matrix upload-artifact expanded to empty name or path", spec.name)
			}
			if seen[name] {
				return fmt.Errorf("jobs.%s: duplicate matrix artifact upload %q", spec.name, name)
			}
			seen[name] = true
		}
	}
	for _, want := range spec.requiredMatrixUploads {
		if !seen[want] {
			return fmt.Errorf("jobs.%s: matrix expansion missing required artifact upload %q", spec.name, want)
		}
	}
	return nil
}

func validateReleaseWorkflow(workflow releaseWorkflow) error {
	if _, err := releaseVerifyScript(workflow); err != nil {
		return err
	}
	verifyJob := workflow.Jobs["verify"]
	hasPublicKeyOutput := false
	for _, step := range verifyJob.Steps {
		if step.ID != "" && workflowReference(verifyJob.Outputs["public_key"], "steps."+step.ID+".outputs.public_key") && step.Run != "" {
			hasPublicKeyOutput = true
			break
		}
	}
	if !hasPublicKeyOutput {
		return fmt.Errorf("jobs.verify.outputs.public_key: missing public key output")
	}

	for _, spec := range releasePipelineSpecs {
		job, ok := workflow.Jobs[spec.name]
		if !ok {
			return fmt.Errorf("jobs.%s: missing job", spec.name)
		}
		needs, err := decodeWorkflowNeeds(spec.name, job.Needs)
		if err != nil {
			return err
		}
		for _, dependency := range spec.requiredNeeds {
			if !slices.Contains(needs, dependency) {
				return fmt.Errorf("jobs.%s.needs: must directly need %s", spec.name, dependency)
			}
		}
		if err := requireSuccessfulNeeds(job.If, needs, spec.requiredNeeds); err != nil {
			return fmt.Errorf("jobs.%s.if: %w", spec.name, err)
		}
		if spec.forbidPrivKey && jobReferencesText(job, "MORNING_UPDATE_PRIVATE_KEY") {
			return fmt.Errorf("jobs.%s: must not reference MORNING_UPDATE_PRIVATE_KEY", spec.name)
		}
		checkout := false
		matchedUploads := make([]bool, len(spec.uploads))
		matchedDownloads := make([]bool, len(spec.downloads))
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, "actions/checkout@") {
				checkout = true
				if !workflowReference(step.With["ref"], "needs.verify.outputs.sha") {
					return fmt.Errorf("jobs.%s: checkout ref must use needs.verify.outputs.sha", spec.name)
				}
			}
			if strings.HasPrefix(step.Uses, "actions/upload-artifact@") {
				if step.With["if-no-files-found"] != "error" || strings.TrimSpace(step.With["path"]) == "" {
					return fmt.Errorf("jobs.%s: upload-artifact must specify path and if-no-files-found: error", spec.name)
				}
				for i, want := range spec.uploads {
					if want.namePrefix && strings.HasPrefix(step.With["name"], want.name) {
						matchedUploads[i] = true
					} else if !want.namePrefix && step.With["name"] == want.name {
						matchedUploads[i] = true
					}
				}
			}
			if strings.HasPrefix(step.Uses, "actions/download-artifact@") {
				if step.With["run-id"] != "" || step.With["repository"] != "" {
					return fmt.Errorf("jobs.%s: download-artifact must consume this run's artifact without run-id or repository", spec.name)
				}
				for i, want := range spec.downloads {
					if step.With["name"] == want.name && (want.path == "" || step.With["path"] == want.path) {
						matchedDownloads[i] = true
					}
				}
			}
		}
		if !checkout {
			return fmt.Errorf("jobs.%s: missing verified checkout", spec.name)
		}
		for i, want := range spec.uploads {
			if !matchedUploads[i] {
				return fmt.Errorf("jobs.%s: missing required artifact upload %q", spec.name, want.name)
			}
		}
		if err := validateMatrixUploads(spec, job); err != nil {
			return err
		}
		for i, want := range spec.downloads {
			if !matchedDownloads[i] {
				return fmt.Errorf("jobs.%s: missing required artifact download %q into %q", spec.name, want.name, want.path)
			}
		}
	}
	return nil
}

// GitHub applies success() implicitly unless the expression contains a status function.
// For explicit status conditions, reject any result that could run after a required job failed/skipped.
func requireSuccessfulNeeds(condition string, needs, required []string) error {
	condition = strings.TrimSpace(condition)
	condition = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(condition, "${{"), "}}"))
	if !regexp.MustCompile(`(?i)\b(success|always|failure|cancelled)\s*\(`).MatchString(workflowQuotedString.ReplaceAllString(condition, "")) {
		return nil
	}
	expression, err := parseWorkflowExpression(condition)
	if err != nil {
		return fmt.Errorf("cannot establish success dependency (supported: status functions, !, &&, ||, ==, !=, needs results and contains object filters): %w", err)
	}
	results := map[string]string{}
	var visit func(int) error
	visit = func(i int) error {
		if i < len(needs) {
			for _, result := range []string{"success", "failure", "cancelled", "skipped"} {
				results[needs[i]] = result
				if err := visit(i + 1); err != nil {
					return err
				}
			}
			return nil
		}
		unsafe := slices.ContainsFunc(required, func(name string) bool { return results[name] != "success" })
		if unsafe && workflowTruth(expression, results)&truthTrue != 0 {
			return fmt.Errorf("condition permits publication without successful %s; unsupported or unknown predicates cannot prove success", strings.Join(required, " and "))
		}
		return nil
	}
	return visit(0)
}

const (
	truthFalse   = 1
	truthTrue    = 2
	truthUnknown = truthFalse | truthTrue
)

// Unknown context values remain both possible outcomes; a branch filter cannot prove verification.
func workflowTruth(e *workflowExpr, results map[string]string) int {
	switch e.op {
	case "name":
		if e.value == "true" {
			return truthTrue
		}
		if e.value == "false" {
			return truthFalse
		}
	case "!":
		value := workflowTruth(e.args[0], results)
		return (value&truthFalse)<<1 | (value&truthTrue)>>1
	case "call":
		if strings.EqualFold(e.value, "contains") && len(e.args) == 2 {
			filter := e.args[0]
			want, known := workflowString(e.args[1], results)
			if known && filter.op == "property" && filter.value == "result" && filter.args[0].op == "filter" &&
				slices.Equal(workflowPath(filter.args[0].args[0]), []string{"needs"}) {
				for _, result := range results {
					if strings.EqualFold(result, want) {
						return truthTrue
					}
				}
				return truthFalse
			}
			return truthUnknown
		}
		if len(e.args) != 0 {
			return truthUnknown
		}
		value := false
		switch strings.ToLower(e.value) {
		case "always":
			value = true
		case "success":
			value = true
			for _, result := range results {
				value = value && result == "success"
			}
		case "failure", "cancelled":
			return truthUnknown
		default:
			return truthUnknown
		}
		if value {
			return truthTrue
		}
		return truthFalse
	case "==", "!=", "&&", "||":
		if e.op == "==" || e.op == "!=" {
			left, lok := workflowString(e.args[0], results)
			right, rok := workflowString(e.args[1], results)
			if lok && rok {
				if strings.EqualFold(left, right) == (e.op == "==") {
					return truthTrue
				}
				return truthFalse
			}
			if !workflowBoolean(e.args[0]) || !workflowBoolean(e.args[1]) {
				return truthUnknown
			}
		}
		left, right := workflowTruth(e.args[0], results), workflowTruth(e.args[1], results)
		value := 0
		for _, a := range []int{truthFalse, truthTrue} {
			for _, b := range []int{truthFalse, truthTrue} {
				if left&a == 0 || right&b == 0 {
					continue
				}
				var yes bool
				switch e.op {
				case "==":
					yes = a == b
				case "!=":
					yes = a != b
				case "&&":
					yes = a == truthTrue && b == truthTrue
				case "||":
					yes = a == truthTrue || b == truthTrue
				}
				if yes {
					value |= truthTrue
				} else {
					value |= truthFalse
				}
			}
		}
		return value
	}
	return truthUnknown
}

func workflowBoolean(e *workflowExpr) bool {
	switch e.op {
	case "name":
		return e.value == "true" || e.value == "false"
	case "!", "==", "!=", "<", "<=", ">", ">=":
		return true
	case "&&", "||":
		return workflowBoolean(e.args[0]) && workflowBoolean(e.args[1])
	case "call":
		switch strings.ToLower(e.value) {
		case "success", "failure", "cancelled", "always", "contains":
			return true
		}
	}
	return false
}

func workflowString(expr *workflowExpr, results map[string]string) (string, bool) {
	if expr.op == "string" {
		return expr.value, true
	}
	path := workflowPath(expr)
	if len(path) != 3 || path[0] != "needs" || path[2] != "result" {
		return "", false
	}
	result, ok := results[path[1]]
	return result, ok
}
