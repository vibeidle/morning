package channelclient

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelrpc"
	"github.com/vibeidle/morning/pkg/errors"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func newHTTPClient(handler http.Handler) *Client {
	return New(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Result(), nil
	}), 5*time.Second)
}

func TestResourcesHTTPAndRPC(t *testing.T) {
	t.Parallel()

	t.Run("http_list_paginate_read_and_ui", func(t *testing.T) {
		t.Parallel()
		manifestJSON := `{"builtinView":"conversation","ui":{"document":"media://file_01","sha256":"` + strings.Repeat("a", 64) + `","bridge":1}}`
		mux := http.NewServeMux()
		mux.HandleFunc("GET /resources", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("cursor") {
			case "":
				fmt.Fprint(w, `{"code":"ok","data":{"resources":[{"uri":"skill://triage/SKILL.md","name":"triage","mimeType":"text/markdown"}],"nextCursor":"c1"}}`)
			case "c1":
				fmt.Fprintf(w, `{"code":"ok","data":{"resources":[{"uri":"custom://board-ui","name":"board-ui","mimeType":%q}]}}`, UIManifestMIMEType)
			default:
				fmt.Fprint(w, `{"code":"ok","data":{"resources":[]}}`)
			}
		})
		mux.HandleFunc("POST /resources/read", func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				URI string `json:"uri"`
			}
			_ = json.UnmarshalRead(r.Body, &req)
			w.Header().Set("Content-Type", "application/json")
			switch req.URI {
			case "custom://board-ui":
				encoded, _ := json.Marshal(ResourceReadResult{
					Contents: []ResourceContent{{URI: "custom://board-ui", MIMEType: UIManifestMIMEType, Text: manifestJSON}},
				})
				fmt.Fprintf(w, `{"code":"ok","data":%s}`, encoded)
			case "skill://triage/SKILL.md":
				fmt.Fprint(w, `{"code":"ok","data":{"contents":[{"uri":"skill://triage/SKILL.md","mimeType":"text/markdown","text":"# Triage"}]}}`)
			default:
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"code":"common.not_found","message":"not found"}`)
			}
		})
		c := newHTTPClient(mux)

		all, err := c.ListAllResources(t.Context())
		if err != nil || len(all) != 2 || all[0].URI != "skill://triage/SKILL.md" || all[1].URI != "custom://board-ui" {
			t.Fatalf("ListAllResources = %+v, %v", all, err)
		}
		if _, err := c.ReadResource(t.Context(), "res://missing"); !errors.Is(err, ErrResourceNotFound) {
			t.Fatalf("missing resource err = %v, want ErrResourceNotFound", err)
		}
		raw, ok, err := c.ReadUIManifest(t.Context())
		if err != nil || !ok || string(raw) != manifestJSON {
			t.Fatalf("ReadUIManifest = (%s, %v, %v)", raw, ok, err)
		}
	})

	t.Run("http_unsupported_404_json_and_plain", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			handler http.HandlerFunc
		}{
			{"json_404", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"code":"common.not_found"}`)
			}},
			{"plain_404", http.NotFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := newHTTPClient(tc.handler)
				if _, err := c.ListResources(t.Context(), ""); !errors.Is(err, ErrResourcesUnsupported) {
					t.Fatalf("ListResources err = %v, want ErrResourcesUnsupported", err)
				}
				raw, ok, err := c.ReadUIManifest(t.Context())
				if err != nil || ok || len(raw) != 0 {
					t.Fatalf("ReadUIManifest on unsupported = (%s, %v, %v), want (nil, false, nil)", raw, ok, err)
				}
			})
		}
	})

	t.Run("http_oversize_and_invalid_payload", func(t *testing.T) {
		t.Parallel()
		oversize := newHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"ok","data":{"resources":[{"uri":"res://big","name":"` + strings.Repeat("a", (4<<20)+16) + `"}]}}`))
		}))
		if _, err := oversize.ListResources(t.Context(), ""); !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("oversize ListResources err = %v, want ErrUpstream", err)
		}

		nullList := newHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"code":"ok","data":{"resources":null}}`)
		}))
		if _, err := nullList.ListResources(t.Context(), ""); !errors.Is(err, ErrResourcesInvalid) {
			t.Fatalf("null resources err = %v, want ErrResourcesInvalid", err)
		}

		emptyURI := newHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"code":"ok","data":{"resources":[{"uri":"","name":"bad"}]}}`)
		}))
		if _, err := emptyURI.ListResources(t.Context(), ""); !errors.Is(err, ErrResourcesInvalid) {
			t.Fatalf("empty URI err = %v, want ErrResourcesInvalid", err)
		}
	})

	t.Run("rpc_list_read_unsupported_not_found_and_blob", func(t *testing.T) {
		t.Parallel()
		manifestJSON := `{"builtinView":"agent-turn"}`
		c, _ := rpcPair(t, func(_ context.Context, method string, params jsontext.Value) (any, error) {
			switch method {
			case channelrpc.MethodResourcesList:
				var req struct {
					Cursor string `json:"cursor"`
				}
				_ = json.Unmarshal(params, &req)
				if req.Cursor == "" {
					return map[string]any{
						"resources":  []map[string]any{{"uri": "skill://a/SKILL.md", "name": "a", "mimeType": SkillMIMEType}},
						"nextCursor": "p2",
					}, nil
				}
				return map[string]any{
					"resources": []map[string]any{{"uri": UIManifestResourceURI, "name": "ui-manifest", "mimeType": UIManifestMIMEType}},
				}, nil
			case channelrpc.MethodResourcesRead:
				var req struct {
					URI string `json:"uri"`
				}
				_ = json.Unmarshal(params, &req)
				if req.URI == UIManifestResourceURI {
					return map[string]any{
						"contents": []map[string]any{{
							"uri":      UIManifestResourceURI,
							"mimeType": UIManifestMIMEType,
							"blob":     base64.StdEncoding.EncodeToString([]byte(manifestJSON)),
						}},
					}, nil
				}
				return nil, &channelrpc.RPCError{Code: channelrpc.CodeResourceNotFound, Message: "Resource not found."}
			}
			return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "Method not found."}
		}, RPCOptions{})

		all, err := c.ListAllResources(t.Context())
		if err != nil || len(all) != 2 {
			t.Fatalf("RPC ListAllResources = %+v, %v", all, err)
		}
		if _, err := c.ReadResource(t.Context(), "res://nope"); !errors.Is(err, ErrResourceNotFound) {
			t.Fatalf("RPC missing resource err = %v, want ErrResourceNotFound", err)
		}
		raw, ok, err := c.ReadUIManifest(t.Context())
		if err != nil || !ok || string(raw) != manifestJSON {
			t.Fatalf("RPC ReadUIManifest(blob) = (%s, %v, %v)", raw, ok, err)
		}

		unsupported, _ := rpcPair(t, func(_ context.Context, _ string, _ jsontext.Value) (any, error) {
			return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "Method not found."}
		}, RPCOptions{})
		if _, err := unsupported.ListResources(t.Context(), ""); !errors.Is(err, ErrResourcesUnsupported) {
			t.Fatalf("RPC unsupported err = %v, want ErrResourcesUnsupported", err)
		}
		if raw, ok, err := unsupported.ReadUIManifest(t.Context()); err != nil || ok || len(raw) != 0 {
			t.Fatalf("RPC unsupported ReadUIManifest = (%s, %v, %v)", raw, ok, err)
		}
	})

	t.Run("pagination_cycle_and_page_cap", func(t *testing.T) {
		t.Parallel()
		cycling := newHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"code":"ok","data":{"resources":[{"uri":"res://a","name":"a"}],"nextCursor":"same"}}`)
		}))
		if _, err := cycling.ListAllResources(t.Context()); !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("repeated cursor err = %v, want ErrUpstream", err)
		}

		page := 0
		endless := newHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			page++
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"code":"ok","data":{"resources":[{"uri":"res://%d","name":"n%d"}],"nextCursor":"c%d"}}`, page, page, page)
		}))
		if _, err := endless.ListAllResources(t.Context()); !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("endless pagination err = %v, want ErrUpstream", err)
		}
	})

	t.Run("multiple_ui_manifests_rejected", func(t *testing.T) {
		t.Parallel()
		multi := newHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"code":"ok","data":{"resources":[{"uri":"ui://a","name":"a","mimeType":%q},{"uri":"ui://b","name":"b","mimeType":%q}]}}`, UIManifestMIMEType, UIManifestMIMEType)
		}))
		if _, _, err := multi.ReadUIManifest(t.Context()); !errors.Is(err, ErrResourcesInvalid) {
			t.Fatalf("multiple UI manifests err = %v, want ErrResourcesInvalid", err)
		}
	})
}
