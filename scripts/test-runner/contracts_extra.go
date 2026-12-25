package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func checkOptionalReasonSchemas(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string
				Properties map[string]struct{ Enum []any }
			}
		}
	}
	if err := json.Unmarshal(raw, &doc, json.MatchCaseInsensitiveNames(true)); err != nil {
		return err
	}
	for name, fields := range map[string][]string{
		"http.OutboxTaskResp":               {"holdReason", "cancelReason"},
		"http.SessionContextAutomationResp": {"lastSkipReason"},
		"http.AutomationSessionStateResp":   {"lastSkipReason"},
	} {
		for _, field := range fields {
			schema := doc.Components.Schemas[name]
			property, exists := schema.Properties[field]
			if !exists || len(property.Enum) == 0 || slices.Contains(schema.Required, field) {
				return fmt.Errorf("%s.%s must have an optional enum schema", name, field)
			}
			for _, enum := range property.Enum {
				if text, ok := enum.(string); !ok || text == "" {
					return fmt.Errorf("%s.%s contains non-string or empty enum: %v", name, field, property.Enum)
				}
			}
		}
	}
	return nil
}

func checkOperationDocumentation(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Summary, Description string
			Tags                 []string
		}
		Components struct {
			Schemas map[string]struct{ Properties map[string]any }
		}
	}
	if err := json.Unmarshal(raw, &doc, json.MatchCaseInsensitiveNames(true)); err != nil {
		return err
	}
	for path, methods := range doc.Paths {
		for method, op := range methods {
			if op.Summary == "" || op.Description == "" || len(op.Tags) == 0 {
				return fmt.Errorf("%s %s: missing API usage documentation", method, path)
			}
		}
	}
	for name, schema := range doc.Components.Schemas {
		if strings.HasSuffix(name, ".PrincipalResp") || strings.HasSuffix(name, ".APIKeyResp") {
			for _, secret := range []string{"password", "digest", "authVersion"} {
				if schema.Properties[secret] != nil {
					return fmt.Errorf("%s.%s: secret schema field", name, secret)
				}
			}
		}
	}
	return nil
}

func checkScalarDistribution(root string) error {
	dir := filepath.Join(root, "internal/base/scalar")
	data, err := os.ReadFile(filepath.Join(dir, "distribution.json"))
	if err != nil {
		return err
	}
	var lock struct{ Package, Version, BundleSHA256, LicenseSHA256, SourceBundleSHA256, Patch string }
	if err := json.Unmarshal(data, &lock, json.MatchCaseInsensitiveNames(true)); err != nil {
		return err
	}
	if lock.Package != "@scalar/api-reference" || lock.Version == "" {
		return fmt.Errorf("distribution.json: invalid distribution lock")
	}
	bundle, err := os.ReadFile(filepath.Join(dir, "scalar.js"))
	if err != nil {
		return err
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(bundle)); got != lock.BundleSHA256 {
		return fmt.Errorf("scalar.js: bundleSHA256 mismatch: %s", got)
	}
	license, err := os.ReadFile(filepath.Join(dir, "scalar.LICENSE"))
	if err != nil {
		return err
	}
	if !bytes.Contains(license, []byte("MIT License")) || !bytes.Contains(license, []byte("Scalar")) {
		return fmt.Errorf("scalar.LICENSE: missing Scalar MIT license")
	}
	if fmt.Sprintf("%x", sha256.Sum256(license)) != lock.LicenseSHA256 {
		return fmt.Errorf("scalar.LICENSE: licenseSHA256 mismatch")
	}
	const patched = "[`shell/curl`,`go/native`,`node/undici`,`python/python3`]"
	const upstream = "[`shell/curl`,`ruby/native`,`node/undici`,`php/guzzle`,`python/python3`]"
	if lock.Patch != "morning-featured-clients-v1" || bytes.Count(bundle, []byte(patched)) != 1 {
		return fmt.Errorf("scalar.js: missing distribution patch")
	}
	source := bytes.Replace(bundle, []byte(patched), []byte(upstream), 1)
	if fmt.Sprintf("%x", sha256.Sum256(source)) != lock.SourceBundleSHA256 {
		return fmt.Errorf("scalar.js: changes outside the featured clients patch (sourceBundleSHA256)")
	}
	return nil
}
