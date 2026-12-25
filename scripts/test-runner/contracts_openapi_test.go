package main

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenAPINamingAndCategories(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("../..", applicationSpec))
	if err != nil {
		t.Fatal(err)
	}
	// The contract checker only reads tags and paths; schemas are unrelated fixture cost.
	var fixture map[string]any
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	for key := range fixture {
		if key != "tags" && key != "paths" {
			delete(fixture, key)
		}
	}
	for _, methods := range fixture["paths"].(map[string]any) {
		for _, operation := range methods.(map[string]any) {
			for key := range operation.(map[string]any) {
				if key != "summary" && key != "tags" {
					delete(operation.(map[string]any), key)
				}
			}
		}
	}
	raw, err = json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		path    string
		method  string
		field   string
		value   any
		wantErr string
	}{
		{name: "English specification"},
		{name: "undeclared tag", path: "/api/v1/channels", method: "get", field: "tags", value: []string{"Channels"}, wantErr: "undeclared category"},
		{name: "admin suffix on user route", path: "/api/v1/channels", method: "get", field: "tags", value: []string{"APIKey Admin"}, wantErr: "admin/user category mismatch"},
		{name: "upstream category", path: "/api/channel", method: "post", field: "tags", value: []string{"Channel"}, wantErr: "outside Channel access"},
		{name: "wrong read verb", path: "/api/v1/channels", method: "get", field: "summary", value: "Read Channels", wantErr: "inconsistent operation name"},
		{name: "verb boundary", path: "/api/v1/channels", method: "get", field: "summary", value: "Listing Channels", wantErr: "inconsistent operation name"},
		{name: "detail uses Get", path: "/api/v1/channels/{channelID}", method: "get", field: "summary", value: "List a Channel", wantErr: "inconsistent operation name"},
		{name: "update uses Update", path: "/api/v1/channels/{channelID}", method: "put", field: "summary", value: "Change a Channel", wantErr: "inconsistent operation name"},
		{name: "delete uses Delete", path: "/api/v1/channels/{channelID}/messagebackup", method: "delete", field: "summary", value: "Remove message backup", wantErr: "inconsistent operation name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var spec map[string]any
			if err := json.Unmarshal(raw, &spec); err != nil {
				t.Fatal(err)
			}
			if tc.path != "" {
				paths := spec["paths"].(map[string]any)
				op := paths[tc.path].(map[string]any)[tc.method].(map[string]any)
				op[tc.field] = tc.value
			}
			body, err := json.Marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			path := filepath.Join(root, applicationSpec)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			err = checkOpenAPINamingAndCategories(root)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestCheckOpenAPIHygiene(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		applicationSpec: `{
			"paths": {
				"/api/v1/a": {
					"get": {
						"operationId": "BadOpID",
						"security": [{"BearerAuth": [], "CookieAuth": []}]
					},
					"post": {
						"operationId": "createItem",
						"x-sse-schema": "http.Event"
					}
				},
				"/api/v1/b": {
					"get": {
						"operationId": "createItem"
					}
				}
			},
			"components": {
				"schemas": {
					"model.Media": {"type": "object"},
					"model.Leak": {"type": "object", "x-nullable": true},
					"internal_morning_model.Channel": {"type": "object"}
				}
			}
		}`,
		channelSpec: `{
			"components": {
				"schemas": {
					"Bad": {"x-one-of": true}
				}
			}
		}`,
		"internal/morning/http/bad.go": `package http

//	@Success	200	{object}	Response{data=ChannelResp}
//	@Success	200	{file}		binary
func h() {}
`,
	})
	err := checkOpenAPIHygiene(root)
	if err == nil {
		t.Fatal("expected OpenAPI hygiene violations")
	}
	for _, want := range []string{
		"security object has 2 schemes",
		`operationId "BadOpID" must be lowerCamelCase`,
		`duplicate operationId "createItem"`,
		"components.schemas.model.Leak",
		"components.schemas.internal_morning_model.Channel",
		`leaked generator marker "x-sse-schema"`,
		`leaked generator marker "x-nullable"`,
		`leaked generator marker "x-one-of"`,
		"internal/morning/http/bad.go:3:",
		"internal/morning/http/bad.go:4:",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "model.Media") {
		t.Fatalf("allowed base model schema model.Media was rejected:\n%v", err)
	}
}

func TestCheckPaginationEnvelopeQueryParams(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		applicationSpec: `{
			"paths": {
				"/api/v1/items": {
					"get": {
						"parameters": [
							{"name": "sort", "in": "query", "schema": {"type": "string"}},
							{"name": "after", "in": "query", "schema": {"type": "string"}},
							{"name": "before", "in": "query", "schema": {"type": "string", "maxLength": 4096}},
							{"name": "limit", "in": "query", "schema": {"type": "integer", "minimum": 1, "maximum": 1000}}
						],
						"responses": {
							"200": {
								"content": {
									"application/json": {
										"schema": {"$ref": "#/components/schemas/http.ItemsEnvelope"}
									}
								}
							}
						}
					}
				}
			},
			"components": {
				"schemas": {
					"http.PaginationResp": {
						"required": ["has_more_after", "has_more_before"],
						"properties": {
							"after_cursor": {"type": "string", "minLength": 1},
							"before_cursor": {"type": "string", "minLength": 1}
						}
					},
					"http.ItemsEnvelope": {
						"properties": {
							"data": {"$ref": "#/components/schemas/http.ItemsResp"}
						}
					},
					"http.ItemsResp": {
						"required": ["items", "pagination"],
						"properties": {
							"items": {"type": "array"},
							"pagination": {"$ref": "#/components/schemas/http.PaginationResp"}
						}
					}
				}
			}
		}`,
	})
	err := checkPaginationEnvelopeSpecification(root)
	if err == nil {
		t.Fatal("expected pagination query parameter violations")
	}
	for _, want := range []string{
		"must not expose sort",
		"query param after must be string with maxLength 8192",
		"query param before must be string with maxLength 8192",
		"query param limit must be integer with minimum 1 and maximum 500",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in error:\n%v", want, err)
		}
	}
}

func TestCheckChannelStandardToolsParity(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeArchFiles(t, root, map[string]string{
		"pkg/channel/model/tool.go": `package model

const (
	ToolChannelInfo = "channel.info"
	ToolMessageList = "message.list"
)
`,
		channelSpec: `{
			"components": {
				"schemas": {
					"StandardToolCall": {
						"oneOf": [
							{"properties": {"name": {"const": "channel.info"}, "stream": {"const": false}}}
						]
					}
				}
			}
		}`,
	})
	err := checkChannelStandardToolsParity(root)
	if err == nil || !strings.Contains(err.Error(), "StandardToolCall mismatch") {
		t.Fatalf("expected StandardToolCall mismatch, got %v", err)
	}
}
