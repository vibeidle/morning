package main

import (
	"fmt"
	"regexp"
	"strings"
)

// Actions strings escape quotes by doubling them; .* filters object values.
// shortcut: other syntax is rejected; extend this subset when release conditions require it.
type workflowExpr struct {
	op    string
	value string
	args  []*workflowExpr
}

type workflowParser struct {
	tokens []string
	pos    int
}

var workflowToken = regexp.MustCompile(`^(?:'(?:[^']|'')*'|[a-zA-Z_][a-zA-Z0-9_-]*|[0-9]+(?:\.[0-9]+)?|&&|\|\||==|!=|<=|>=|[!<>().,\[\]*])`)

func parseWorkflowExpression(value string) (*workflowExpr, error) {
	p := workflowParser{}
	for value = strings.TrimSpace(value); value != ""; value = strings.TrimSpace(value) {
		token := workflowToken.FindString(value)
		if token == "" {
			return nil, fmt.Errorf("unsupported Actions syntax at %q", value)
		}
		p.tokens = append(p.tokens, token)
		value = value[len(token):]
	}
	expr, err := p.expression(1)
	if err == nil && p.pos != len(p.tokens) {
		err = fmt.Errorf("unexpected Actions token %q", p.peek())
	}
	return expr, err
}

func (p *workflowParser) peek() string {
	if p.pos == len(p.tokens) {
		return ""
	}
	return p.tokens[p.pos]
}

func (p *workflowParser) take(token string) bool {
	if p.peek() != token {
		return false
	}
	p.pos++
	return true
}

func workflowPrecedence(op string) int {
	switch op {
	case "||":
		return 1
	case "&&":
		return 2
	case "==", "!=":
		return 3
	case "<", "<=", ">", ">=":
		return 4
	}
	return 0
}

func (p *workflowParser) expression(minPrecedence int) (*workflowExpr, error) {
	left, err := p.primary()
	if err != nil {
		return nil, err
	}
	for precedence := workflowPrecedence(p.peek()); precedence >= minPrecedence; precedence = workflowPrecedence(p.peek()) {
		op := p.peek()
		p.pos++
		right, err := p.expression(precedence + 1)
		if err != nil {
			return nil, err
		}
		left = &workflowExpr{op: op, args: []*workflowExpr{left, right}}
	}
	return left, nil
}

func (p *workflowParser) primary() (*workflowExpr, error) {
	if p.take("!") {
		arg, err := p.primary()
		return &workflowExpr{op: "!", args: []*workflowExpr{arg}}, err
	}
	if p.take("(") {
		expr, err := p.expression(1)
		if err != nil {
			return nil, err
		}
		if !p.take(")") {
			return nil, fmt.Errorf("expected ) in Actions condition")
		}
		return expr, nil
	}
	token := p.peek()
	if token == "" {
		return nil, fmt.Errorf("incomplete Actions condition")
	}
	p.pos++
	if strings.HasPrefix(token, "'") {
		return &workflowExpr{op: "string", value: strings.ReplaceAll(token[1:len(token)-1], "''", "'")}, nil
	}
	if token[0] >= '0' && token[0] <= '9' {
		return &workflowExpr{op: "number", value: token}, nil
	}
	if !workflowIdentifier(token) {
		return nil, fmt.Errorf("unexpected Actions token %q", token)
	}
	expr := &workflowExpr{op: "name", value: token}
	if p.take("(") {
		expr.op = "call"
		if p.take(")") {
			return expr, nil
		}
		for {
			arg, err := p.expression(1)
			if err != nil {
				return nil, err
			}
			expr.args = append(expr.args, arg)
			if p.take(")") {
				return expr, nil
			}
			if !p.take(",") {
				return nil, fmt.Errorf("expected , or ) in Actions function")
			}
		}
	}
	for {
		switch {
		case p.take("."):
			key := p.peek()
			if !workflowIdentifier(key) && key != "*" {
				return nil, fmt.Errorf("expected Actions property or object filter")
			}
			p.pos++
			op := "property"
			if key == "*" {
				op = "filter"
			}
			expr = &workflowExpr{op: op, value: key, args: []*workflowExpr{expr}}
		case p.take("["):
			key, err := p.expression(1)
			if err != nil {
				return nil, err
			}
			if !p.take("]") {
				return nil, fmt.Errorf("expected ] in Actions index")
			}
			if key.op == "string" {
				expr = &workflowExpr{op: "property", value: key.value, args: []*workflowExpr{expr}}
			} else {
				expr = &workflowExpr{op: "index", args: []*workflowExpr{expr, key}}
			}
		default:
			return expr, nil
		}
	}
}

func workflowIdentifier(token string) bool {
	return token != "" && (token[0] == '_' || token[0] >= 'a' && token[0] <= 'z' || token[0] >= 'A' && token[0] <= 'Z')
}
