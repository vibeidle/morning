package tool

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestRegistrationRejectsWholeConflictingBatch(t *testing.T) {
	t.Parallel()
	r, err := NewRegistry(Builtins(&HTTP{}))
	if err != nil {
		t.Fatal(err)
	}
	e := Entry{Definition: ToolDefinition{ID: "application_read", TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: func(context.Context, ResolvedTool, jsontext.Value) (string, error) { return "done", nil }}
	if err := r.Register(e, Builtins(&HTTP{})[0]); !errors.Is(err, errors.ErrInvalidArgument) || r.Contains(e.Definition.ID) || len(r.Definitions()) != 1 {
		t.Fatal("failed application registration partially changed the directory", err)
	}
	if err := r.Register(e); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"fsZread", "fs-read", "fs..read", ".fs", "final_result"} {
		entry := e
		entry.Definition.ID = invalid
		if err := r.Register(entry); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("registered %q: %v", invalid, err)
		}
		if _, err := r.Resolve(invalid, "httptool", "", "", nil); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("configured %q: %v", invalid, err)
		}
	}
	resolved, err := r.Resolve(e.Definition.ID, e.Definition.ID, "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := r.Execute(t.Context(), resolved, jsontext.Value(`{}`), false, false)
	if err != nil || result != "done" {
		t.Fatal("application entry cannot execute", result, err)
	}
}

func TestWriteValidationBeforeEffectsIsCorrectableWithSchema(t *testing.T) {
	t.Parallel()
	effects := 0
	schema := jsontext.Value(`{"type":"object","required":["path","content"],"additionalProperties":false,"properties":{"path":{"type":"string"},"content":{"type":"string"},"mode":{"enum":["a","b"]}}}`)
	write := func(id string, beforeEffect func(context.Context) error) Entry {
		return Entry{Definition: ToolDefinition{ID: id, TimeoutSeconds: 1, InputSchema: schema}, Execute: func(ctx context.Context, _ ResolvedTool, _ jsontext.Value) (string, error) {
			PreWrite(ctx)
			if err := beforeEffect(ctx); err != nil {
				return "", err
			}
			MarkWriteStarted(ctx)
			effects++
			return "", errors.ErrNotFound.New("target vanished after the write started")
		}}
	}
	r, err := NewRegistry([]Entry{
		write("doc.save", func(context.Context) error { return nil }),
		write("doc.missing", func(context.Context) error { return errors.ErrNotFound.New("no such document") }),
	})
	if err != nil {
		t.Fatal(err)
	}
	run := func(id, args string) error {
		resolved, err := r.Resolve(id, id, "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.Execute(t.Context(), resolved, jsontext.Value(args), false, false)
		return err
	}
	missing := run("doc.save", `{"path":"/a.md"}`)
	hinted, _ := errors.AsType[interface {
		error
		Data() map[string]any
	}](missing)
	if !IsCorrectable(missing) || hinted == nil || fmt.Sprint(hinted.Data()["expectedInput"]) != `{content*:string,path*:string,mode:"a"|"b"}` {
		t.Fatalf("schema failure before a write must be correctable with the compact schema: %v", missing)
	}
	if notFound := run("doc.missing", `{"path":"/a.md","content":"x"}`); !IsCorrectable(notFound) {
		t.Fatalf("validation failure before MarkWriteStarted must be correctable: %v", notFound)
	}
	if after := run("doc.save", `{"path":"/a.md","content":"x"}`); IsCorrectable(after) || effects != 1 {
		t.Fatalf("failure after MarkWriteStarted must stay fatal: %v effects=%d", after, effects)
	}
}

// TestArgumentFailureCarriesItsTargetSchema covers argument combinations a compact schema cannot express: the
// target's schema reaches the caller, and a nested call's failure keeps its own target schema.
func TestArgumentFailureCarriesItsTargetSchema(t *testing.T) {
	t.Parallel()
	inner := jsontext.Value(`{"type":"object","required":["op"],"properties":{"op":{"enum":["create","update"]},"name":{"type":"string"}}}`)
	outer := jsontext.Value(`{"type":"object","properties":{"code":{"type":"string"}}}`)
	var r *Registry
	call := func(ctx context.Context, id, args string) (string, error) {
		resolved, err := r.Resolve(id, id, "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		return r.Execute(ctx, resolved, jsontext.Value(args), false, false)
	}
	r, err := NewRegistry([]Entry{
		{Definition: ToolDefinition{ID: "skill.save", TimeoutSeconds: 1, InputSchema: inner}, Execute: func(ctx context.Context, _ ResolvedTool, _ jsontext.Value) (string, error) {
			MarkWriteStarted(ctx)
			return "", ArgumentFailure("update needs name")
		}},
		{Definition: ToolDefinition{ID: "script.run", TimeoutSeconds: 1, InputSchema: outer}, Execute: func(ctx context.Context, _ ResolvedTool, _ jsontext.Value) (string, error) {
			_, err := call(ctx, "skill.save", `{"op":"update"}`)
			return "", errors.Join(err)
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	expected := func(err error) string {
		hinted, _ := errors.AsType[interface {
			error
			Data() map[string]any
		}](err)
		if hinted == nil {
			return ""
		}
		return fmt.Sprint(hinted.Data()["expectedInput"])
	}
	_, direct := call(t.Context(), "skill.save", `{"op":"update"}`)
	if !IsCorrectable(direct) || !errors.Is(direct, errors.ErrInvalidArgument) || expected(direct) != `{op*:"create"|"update",name:string}` {
		t.Fatalf("argument failure = %v with schema %q", direct, expected(direct))
	}
	_, nested := call(t.Context(), "script.run", `{}`)
	if got := expected(nested); got != `{op*:"create"|"update",name:string}` {
		t.Fatalf("nested argument failure lost its target schema: %q (%v)", got, nested)
	}
}
