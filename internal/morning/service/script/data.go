package script

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"html"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/errors"
)

type tableReader interface {
	CompileValueSchema(jsontext.Value) (*jsonschema.Schema, error)
	OutputSchema(context.Context, jsontext.Value, []string, string, bool) (model.TableOutputSchema, error)
}

func (s *Service) outputSchemaOperation(args jsontext.Value) (runtime.Operation, error) {
	op := runtime.Operation{ReadOnly: true}
	if s.tables == nil {
		return op, errors.ErrUnavailable
	}
	var members map[string]jsontext.Value
	if err := json.Unmarshal(args, &members); err != nil || members["table"] == nil || members["table"].Kind() == 'n' {
		return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Expected a table reference"))
	}
	target := members["table"]
	delete(members, "table")
	raw, err := json.Marshal(members)
	if err != nil {
		return op, err
	}
	var schema struct {
		Fields []string `json:"fields"`
		Tag    string   `json:"ifDefinitionETag"`
		Create bool     `json:"createOptions"`
	}
	if json.Unmarshal(raw, &schema, json.RejectUnknownMembers(true)) != nil || schema.Fields == nil || members["ifDefinitionETag"] != nil && schema.Tag == "" || members["createOptions"].Kind() == 'n' {
		return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Supply explicit fields and valid schema options"))
	}
	op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
		ctx, _, err := s.catalog.RuntimeContext(ctx)
		if err != nil {
			return nil, err
		}
		if !auth.FromContext(ctx).IsAdmin() {
			return nil, errors.ErrPermissionDenied
		}
		result, err := s.tables.OutputSchema(ctx, target, schema.Fields, schema.Tag, schema.Create)
		if err != nil {
			if reason, ok := model.WorkspacePublicError(err).(*model.WorkspaceError); ok {
				return nil, agenttool.Correctable(reason.ToolError())
			}
			return nil, err
		}
		return json.Marshal(result, base.LocalTimes)
	}
	return op, nil
}

func markdownLinks(args jsontext.Value) (runtime.Operation, error) {
	op := runtime.Operation{ReadOnly: true}
	var input struct {
		Text             *string `json:"text"`
		InlineReferences bool    `json:"inlineReferences,omitzero"`
	}
	if err := json.Unmarshal(args, &input, json.RejectUnknownMembers(true)); err != nil || input.Text == nil {
		return op, agenttool.Correctable(errors.ErrInvalidArgument.New("Supply Markdown text"))
	}
	op.Invoke = func(context.Context, *runtime.State, string) (jsontext.Value, error) {
		if input.InlineReferences {
			return json.Marshal(inlineReportReferences(*input.Text))
		}
		source := []byte(*input.Text)
		tree := goldmark.DefaultParser().Parse(text.NewReader(source))
		var links []string
		err := ast.Walk(tree, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			if entering {
				switch link := node.(type) {
				case *ast.Link:
					links = append(links, string(util.URLEscape(link.Destination, true)))
				case *ast.AutoLink:
					links = append(links, string(link.URL(source)))
				}
			}
			return ast.WalkContinue, nil
		})
		if err != nil {
			return nil, err
		}
		return json.Marshal(links)
	}
	return op, nil
}

type reportTextEdit struct {
	start, end int
	text       string
}

type reportLinkParser struct {
	parser.InlineParser
	edits []reportTextEdit
}

func (links *reportLinkParser) CloseBlock(parent ast.Node, reader text.Reader, context parser.Context) {
	links.InlineParser.(parser.CloseBlocker).CloseBlock(parent, reader, context)
}

func (links *reportLinkParser) Parse(parent ast.Node, reader text.Reader, context parser.Context) ast.Node {
	_, before := reader.Position()
	node := links.InlineParser.Parse(parent, reader, context)
	var destination, title []byte
	switch link := node.(type) {
	case *ast.Link:
		if link.Reference == nil {
			return node
		}
		destination, title = link.Destination, link.Title
	case *ast.Image:
		if link.Reference == nil {
			return node
		}
		destination, title = link.Destination, link.Title
	default:
		return node
	}
	_, after := reader.Position()
	suffix := "(<" + html.EscapeString(string(util.URLEscape(destination, true))) + ">"
	if title != nil {
		value := util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(title)))
		suffix += ` "` + strings.ReplaceAll(html.EscapeString(string(value)), `\`, `\\`) + `"`
	}
	links.edits = append(links.edits, reportTextEdit{before.Start + 1, after.Start, suffix + ")"})
	return node
}

func inlineReportReferences(markdown string) string {
	source := []byte(markdown)
	links := &reportLinkParser{InlineParser: parser.NewLinkParser()}
	inline := parser.DefaultInlineParsers()
	inline[1] = util.Prioritized(links, 200)
	markdownParser := parser.NewParser(parser.WithBlockParsers(parser.DefaultBlockParsers()...), parser.WithInlineParsers(inline...), parser.WithParagraphTransformers(parser.DefaultParagraphTransformers()...))
	tree := markdownParser.Parse(text.NewReader(source))
	ast.Walk(tree, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if definition, ok := node.(*ast.LinkReferenceDefinition); ok && entering {
			lines := definition.Lines()
			for index := range lines.Len() {
				line := lines.At(index)
				links.edits = append(links.edits, reportTextEdit{start: line.Start, end: line.TrimRightSpace(source).Stop})
			}
		}
		return ast.WalkContinue, nil
	})
	slices.SortFunc(links.edits, func(left, right reportTextEdit) int { return cmp.Compare(left.start, right.start) })
	var result strings.Builder
	start := 0
	for _, edit := range links.edits {
		result.WriteString(markdown[start:edit.start])
		result.WriteString(edit.text)
		start = edit.end
	}
	result.WriteString(markdown[start:])
	return result.String()
}

// dataOperation reuses the host's self-contained schema validator and Unicode data.
func (s *Service) dataOperation(name string, args jsontext.Value) (runtime.Operation, error) {
	op := runtime.Operation{ReadOnly: true}
	if name == "text.fold" {
		var in struct {
			Values []string `json:"values"`
		}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil || len(in.Values) > 1000 {
			return op, agenttool.Correctable(errors.ErrInvalidArgument)
		}
		op.Invoke = func(context.Context, *runtime.State, string) (jsontext.Value, error) {
			fold := cases.Fold()
			out := make([]string, len(in.Values))
			for i, value := range in.Values {
				out[i] = fold.String(norm.NFKC.String(value))
			}
			return json.Marshal(out)
		}
		return op, nil
	}
	if s.tables == nil {
		return op, errors.ErrUnavailable
	}
	var in struct {
		Schema jsontext.Value   `json:"schema"`
		Values []jsontext.Value `json:"values"`
	}
	if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil || in.Values == nil || len(in.Values) > 500 {
		return op, agenttool.Correctable(errors.ErrInvalidArgument)
	}
	schema, err := s.tables.CompileValueSchema(in.Schema)
	if err != nil {
		return op, agenttool.Correctable(err)
	}
	op.Invoke = func(context.Context, *runtime.State, string) (jsontext.Value, error) {
		type result struct {
			Valid bool   `json:"valid"`
			Error string `json:"error,omitempty"`
		}
		out := make([]result, len(in.Values))
		for i, value := range in.Values {
			err := agenttool.ValidateJSON(schema, value)
			out[i].Valid = err == nil
			if err != nil {
				out[i].Error = errors.Describe(err).Message
			}
		}
		return json.Marshal(out)
	}
	return op, nil
}
