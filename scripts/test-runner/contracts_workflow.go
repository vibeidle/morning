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
	Needs   yaml.Node         `yaml:"needs"`
	If      string            `yaml:"if"`
	Outputs map[string]string `yaml:"outputs"`
	Steps   []releaseStep     `yaml:"steps"`
}
type releaseStep struct {
	ID   string            `yaml:"id"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	With map[string]string `yaml:"with"`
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
	job := workflow.Jobs["verify"]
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

var releaseVerificationJobs = []string{"verify-go", "verify-web-static", "verify-web-test"}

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

func validateReleaseWorkflow(workflow releaseWorkflow) error {
	if _, err := releaseVerifyScript(workflow); err != nil {
		return err
	}
	for _, name := range releaseVerificationJobs {
		job, ok := workflow.Jobs[name]
		if !ok {
			return fmt.Errorf("jobs.%s: missing job", name)
		}
		needs, err := decodeWorkflowNeeds(name, job.Needs)
		if err != nil {
			return err
		}
		required := []string{"verify"}
		for _, dependency := range required {
			if !slices.Contains(needs, dependency) {
				return fmt.Errorf("jobs.%s.needs: must directly need %s", name, dependency)
			}
		}
		if err := requireSuccessfulNeeds(job.If, needs, required); err != nil {
			return fmt.Errorf("jobs.%s.if: %w", name, err)
		}
		checkout := false
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, "actions/checkout@") {
				checkout = true
				if !workflowReference(step.With["ref"], "needs.verify.outputs.sha") {
					return fmt.Errorf("jobs.%s: checkout ref must use needs.verify.outputs.sha", name)
				}
			}
		}
		if !checkout {
			return fmt.Errorf("jobs.%s: missing verified checkout", name)
		}
	}
	for _, name := range []string{"build", "release", "image"} {
		job, ok := workflow.Jobs[name]
		if !ok {
			return fmt.Errorf("jobs.%s: missing job", name)
		}
		needs, err := decodeWorkflowNeeds(name, job.Needs)
		if err != nil {
			return err
		}
		required := append([]string{"verify"}, releaseVerificationJobs...)
		if name != "build" {
			required = append(required, "build")
		}
		for _, dependency := range required {
			if !slices.Contains(needs, dependency) {
				return fmt.Errorf("jobs.%s.needs: must directly need %s", name, dependency)
			}
		}
		if err := requireSuccessfulNeeds(job.If, needs, required); err != nil {
			return fmt.Errorf("jobs.%s.if: %w", name, err)
		}
		checkout, artifact := false, false
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, "actions/checkout@") {
				checkout = true
				if !workflowReference(step.With["ref"], "needs.verify.outputs.sha") {
					return fmt.Errorf("jobs.%s: checkout ref must use needs.verify.outputs.sha", name)
				}
			}
			action := "actions/download-artifact@"
			if name == "build" {
				action = "actions/upload-artifact@"
			}
			if strings.HasPrefix(step.Uses, action) {
				artifact = true
				if step.With["name"] != "morning-binaries" {
					return fmt.Errorf("jobs.%s: must use morning-binaries artifact", name)
				}
				if name == "build" {
					if step.With["path"] != "dist/morning-binaries.tar.gz" || step.With["if-no-files-found"] != "error" {
						return fmt.Errorf("jobs.build: must upload the built archive and reject missing artifacts")
					}
				} else if step.With["run-id"] != "" || step.With["repository"] != "" || step.With["path"] != "dist" {
					return fmt.Errorf("jobs.%s: must consume this run's artifact in dist", name)
				}
			}
		}
		if !checkout || !artifact {
			return fmt.Errorf("jobs.%s: missing verified checkout or build artifact", name)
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
			// These can also describe ancestors or workflow cancellation, beyond direct needs.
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
			// Actions coerces mixed types; truthiness alone cannot prove their equality.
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
