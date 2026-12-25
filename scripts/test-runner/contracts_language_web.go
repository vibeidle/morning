package main

import "strings"

// Scan code expressions inside templates and JSX, leaving their literal text alone.
func scanTypeScriptComments(source string, allowJSX bool, report func(string, int)) {
	i := 0
	line, previous := 1, 0
	consumeComment := func() bool {
		start := i
		switch {
		case strings.HasPrefix(source[i:], "//"):
			for i < len(source) && source[i] != '\n' {
				i++
			}
		case strings.HasPrefix(source[i:], "/*"):
			if end := strings.Index(source[i+2:], "*/"); end < 0 {
				i = len(source)
			} else {
				i += end + 4
			}
		default:
			return false
		}
		line += strings.Count(source[previous:start], "\n")
		previous = start
		report(source[start:i], line)
		return true
	}
	var code func(bool)
	var template, jsx func()
	quoted := func(quote byte) {
		i++
		for i < len(source) {
			c := source[i]
			i++
			if c == '\\' && i < len(source) {
				i++
			} else if c == quote {
				return
			}
		}
	}
	template = func() {
		i++
		for i < len(source) {
			switch source[i] {
			case '\\':
				i = min(i+2, len(source))
			case '`':
				i++
				return
			case '$':
				i++
				if i < len(source) && source[i] == '{' {
					i++
					code(true)
				}
			default:
				i++
			}
		}
	}
	jsx = func() {
		depth := 0
		for i < len(source) {
			switch source[i] {
			case '<':
				i++
				closing := i < len(source) && source[i] == '/'
				selfClosing := false
				for i < len(source) && source[i] != '>' {
					if source[i] == '/' && consumeComment() {
						continue
					}
					switch source[i] {
					case '"', '\'':
						quoted(source[i])
					case '{':
						i++
						code(true)
					default:
						selfClosing = source[i] == '/'
						i++
					}
				}
				if i < len(source) {
					i++
				}
				if closing {
					depth--
				} else if !selfClosing {
					depth++
				}
				if depth == 0 {
					return
				}
			case '{':
				i++
				code(true)
			default:
				i++
			}
		}
	}
	code = func(stopAtBrace bool) {
		var blocks []bool
		expression := true
		statement := !stopAtBrace
		control := false
		property := false
		var parens []bool
		for i < len(source) {
			c := source[i]
			switch {
			case c == ' ' || c == '\n' || c == '\r' || c == '\t':
				i++
				continue
			case c == '/' && consumeComment():
				continue
			case c == '\'' || c == '"':
				quoted(c)
				expression = false
				statement = false
			case c == '`':
				template()
				expression = false
				statement = false
			case c == '<' && allowJSX && expression && startsJSX(source[i:]):
				jsx()
				expression = false
				statement = false
			case c == '/' && expression:
				// Regex literals can contain comment delimiters, including inside character classes.
				i++
				class := false
				for i < len(source) {
					c = source[i]
					i++
					if c == '\\' && i < len(source) {
						i++
						continue
					}
					if c == '[' {
						class = true
					}
					if c == ']' {
						class = false
					}
					if c == '/' && !class || c == '\n' {
						break
					}
				}
				expression = false
				statement = false
			case c == '!' && !strings.HasPrefix(source[i:], "!="):
				// A postfix non-null assertion preserves a value; prefix ! expects an expression.
				i++
			case strings.HasPrefix(source[i:], "=>"):
				i += 2
				expression, statement = true, true
			case strings.HasPrefix(source[i:], "++") || strings.HasPrefix(source[i:], "--"):
				i += 2
			case c == '(':
				parens = append(parens, control)
				control = false
				expression = true
				statement = false
				i++
			case c == ')':
				expression = false
				if len(parens) > 0 {
					expression = parens[len(parens)-1]
					parens = parens[:len(parens)-1]
				}
				statement = expression
				i++
			case c == '{':
				block := statement || !expression
				blocks = append(blocks, block)
				i++
				expression = true
				statement = block
			case c == '}':
				i++
				if stopAtBrace && len(blocks) == 0 {
					return
				}
				expression = len(blocks) > 0 && blocks[len(blocks)-1]
				if len(blocks) > 0 {
					blocks = blocks[:len(blocks)-1]
				}
				statement = expression
			case isTSWord(c):
				start := i
				for i < len(source) && isTSWord(source[i]) {
					i++
				}
				statement = false
				if property {
					expression, control = false, false
					break
				}
				switch source[start:i] {
				case "if", "while", "for", "with", "switch", "catch":
					control = true
					expression = true
				case "else", "do", "try", "finally":
					expression, statement = true, true
				case "return", "throw", "case", "delete", "void", "typeof", "yield", "await", "in", "of", "new", "instanceof":
					expression = true
				default:
					expression = false
				}
			default:
				expression = strings.ContainsRune("=(:,[!&|?;+*-~%^<>", rune(c))
				statement = c == ';'
				i++
			}
			property = c == '.'
		}
	}
	code(false)
}

func isTSWord(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '$' || c >= 0x80
}

// A comma or constraint after a type parameter starts a generic arrow, not JSX.
func startsJSX(text string) bool {
	if strings.HasPrefix(text, "<>") {
		return true
	}
	i := 1
	for i < len(text) && (isTSWord(text[i]) || text[i] == '.' || text[i] == '-' || text[i] == ':') {
		i++
	}
	if i == 1 || i == len(text) {
		return false
	}
	tail := strings.TrimLeft(text[i:], " \t\n\r")
	for {
		if strings.HasPrefix(tail, "/*") {
			_, rest, ok := strings.Cut(tail[2:], "*/")
			if !ok {
				return false
			}
			tail = strings.TrimLeft(rest, " \t\n\r")
		} else if strings.HasPrefix(tail, "//") {
			_, rest, _ := strings.Cut(tail, "\n")
			tail = strings.TrimLeft(rest, " \t\n\r")
		} else {
			break
		}
	}
	words := strings.Fields(tail)
	return !strings.HasPrefix(tail, ",") && !strings.HasPrefix(tail, "=") && (len(words) == 0 || words[0] != "extends")
}
