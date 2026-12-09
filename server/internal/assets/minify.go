package assets

import (
	"bytes"
	"strings"
)

// MinifyCSS strips comments and unnecessary whitespace from CSS while
// preserving quoted strings, url() values, calc() expressions, @media queries,
// descendant selectors, and CSS custom properties.
func MinifyCSS(in []byte) []byte {
	out := make([]byte, 0, len(in))
	var stack []bool // true = declaration block, false = nested rules block
	inAtRuleHeader := false
	atRuleNested := false
	parenDepth := 0
	pendingSpace := false

	isSpace := func(b byte) bool {
		return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
	}
	noSpaceAfter := func(b byte) bool {
		switch b {
		case '{', '}', ';', ',', '>', ':', '(':
			return true
		}
		return false
	}
	emitSpaceIfNeeded := func() {
		if pendingSpace && len(out) > 0 && !noSpaceAfter(out[len(out)-1]) {
			out = append(out, ' ')
		}
		pendingSpace = false
	}

	i := 0
	for i < len(in) {
		ch := in[i]

		// Whitespace run.
		if isSpace(ch) {
			for i < len(in) && isSpace(in[i]) {
				i++
			}
			if len(out) > 0 {
				pendingSpace = true
			}
			continue
		}

		// Block comment /* ... */.
		if ch == '/' && i+1 < len(in) && in[i+1] == '*' {
			i += 2
			for i+1 < len(in) && !(in[i] == '*' && in[i+1] == '/') {
				i++
			}
			if i+1 < len(in) {
				i += 2
			} else {
				i = len(in)
			}
			if len(out) > 0 {
				pendingSpace = true
			}
			continue
		}

		// Quoted string.
		if ch == '"' || ch == '\'' {
			emitSpaceIfNeeded()
			quote := ch
			out = append(out, ch)
			i++
			for i < len(in) {
				c := in[i]
				out = append(out, c)
				i++
				if c == '\\' && i < len(in) {
					out = append(out, in[i])
					i++
					continue
				}
				if c == quote {
					break
				}
			}
			continue
		}

		// Backslash escape outside strings.
		if ch == '\\' && i+1 < len(in) {
			emitSpaceIfNeeded()
			out = append(out, in[i], in[i+1])
			i += 2
			continue
		}

		// url(...) function: keep inner URL verbatim (trimming outer whitespace).
		if (ch == 'u' || ch == 'U') && hasCSSURLPrefix(in, i) && (i == 0 || !isCSSIdentByte(in[i-1])) {
			emitSpaceIfNeeded()
			out = append(out, in[i:i+4]...)
			i += 4
			for i < len(in) && isSpace(in[i]) {
				i++
			}
			if i < len(in) && (in[i] == '"' || in[i] == '\'') {
				quote := in[i]
				out = append(out, quote)
				i++
				for i < len(in) {
					c := in[i]
					out = append(out, c)
					i++
					if c == '\\' && i < len(in) {
						out = append(out, in[i])
						i++
						continue
					}
					if c == quote {
						break
					}
				}
				for i < len(in) && isSpace(in[i]) {
					i++
				}
			} else {
				start := i
				for i < len(in) && in[i] != ')' {
					if in[i] == '\\' && i+1 < len(in) {
						i += 2
						continue
					}
					i++
				}
				out = append(out, bytes.TrimRightFunc(in[start:i], func(r rune) bool {
					return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f'
				})...)
			}
			if i < len(in) && in[i] == ')' {
				out = append(out, ')')
				i++
			}
			continue
		}

		// At-rule header start (outside declaration blocks).
		if ch == '@' && (len(stack) == 0 || !stack[len(stack)-1]) {
			emitSpaceIfNeeded()
			out = append(out, '@')
			i++
			start := i
			for i < len(in) && isCSSIdentByte(in[i]) {
				i++
			}
			name := in[start:i]
			out = append(out, name...)
			inAtRuleHeader = true
			atRuleNested = isNestedCSSAtRule(strings.ToLower(string(name)))
			continue
		}

		switch ch {
		case '{':
			pendingSpace = false
			if inAtRuleHeader {
				stack = append(stack, !atRuleNested)
				inAtRuleHeader = false
				atRuleNested = false
			} else {
				stack = append(stack, true)
			}
			out = append(out, '{')
			i++
		case '}':
			if len(out) > 0 && out[len(out)-1] == ';' {
				out = out[:len(out)-1]
			} else if pendingSpace && len(out) > 0 && out[len(out)-1] == ':' {
				out = append(out, ' ')
			}
			pendingSpace = false
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			out = append(out, '}')
			i++
		case ';':
			if pendingSpace && len(out) > 0 && out[len(out)-1] == ':' {
				out = append(out, ' ')
			}
			pendingSpace = false
			inAtRuleHeader = false
			atRuleNested = false
			out = append(out, ';')
			i++
		case ',', '>':
			pendingSpace = false
			out = append(out, ch)
			i++
		case ':':
			inDecl := (len(stack) > 0 && stack[len(stack)-1]) || (inAtRuleHeader && parenDepth > 0)
			if !inDecl {
				emitSpaceIfNeeded()
			} else {
				pendingSpace = false
			}
			out = append(out, ':')
			i++
		case '(':
			emitSpaceIfNeeded()
			parenDepth++
			out = append(out, '(')
			i++
		case ')':
			pendingSpace = false
			if parenDepth > 0 {
				parenDepth--
			}
			out = append(out, ')')
			i++
		default:
			emitSpaceIfNeeded()
			out = append(out, ch)
			i++
		}
	}
	return out
}

func hasCSSURLPrefix(in []byte, i int) bool {
	if i+4 > len(in) {
		return false
	}
	return (in[i] == 'u' || in[i] == 'U') &&
		(in[i+1] == 'r' || in[i+1] == 'R') &&
		(in[i+2] == 'l' || in[i+2] == 'L') &&
		in[i+3] == '('
}

func isCSSIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func isNestedCSSAtRule(name string) bool {
	switch name {
	case "media", "supports", "keyframes", "-webkit-keyframes", "-moz-keyframes",
		"layer", "container", "scope", "starting-style", "document":
		return true
	}
	return false
}

type jsTokKind int

const (
	jsTokStart jsTokKind = iota
	jsTokWord
	jsTokClose
	jsTokLiteral
	jsTokIncDec
	jsTokOp
)

// MinifyJS strips comments and redundant whitespace from JavaScript while
// preserving string literals, template literals, regex literals, and ASI
// newline boundaries.
func MinifyJS(in []byte) []byte {
	out := make([]byte, 0, len(in))
	prevKind := jsTokStart
	prevWord := ""
	pendingSpace := false
	pendingNewline := false

	emitSeparator := func(next byte) {
		if len(out) == 0 {
			pendingSpace = false
			pendingNewline = false
			return
		}
		prev := out[len(out)-1]
		if pendingNewline {
			if prev != '{' && prev != ';' && prev != ',' && prev != '(' && prev != '[' && next != '}' {
				out = append(out, '\n')
			}
		} else if pendingSpace {
			if needsJSSpace(prev, next) {
				out = append(out, ' ')
			}
		}
		pendingSpace = false
		pendingNewline = false
	}

	i := 0
	for i < len(in) {
		ch := in[i]

		// Newlines.
		if ch == '\n' || ch == '\r' {
			for i < len(in) && (in[i] == '\n' || in[i] == '\r') {
				i++
			}
			if len(out) > 0 {
				pendingNewline = true
			}
			continue
		}

		// Horizontal whitespace.
		if ch == ' ' || ch == '\t' || ch == '\f' || ch == '\v' {
			for i < len(in) && (in[i] == ' ' || in[i] == '\t' || in[i] == '\f' || in[i] == '\v') {
				i++
			}
			if len(out) > 0 {
				pendingSpace = true
			}
			continue
		}

		// Line comment // ...
		if ch == '/' && i+1 < len(in) && in[i+1] == '/' {
			i += 2
			for i < len(in) && in[i] != '\n' && in[i] != '\r' {
				i++
			}
			if len(out) > 0 {
				pendingNewline = true
			}
			continue
		}

		// Block comment /* ... */.
		if ch == '/' && i+1 < len(in) && in[i+1] == '*' {
			i += 2
			hasNL := false
			for i+1 < len(in) && !(in[i] == '*' && in[i+1] == '/') {
				if in[i] == '\n' || in[i] == '\r' {
					hasNL = true
				}
				i++
			}
			if i+1 < len(in) {
				i += 2
			} else {
				i = len(in)
			}
			if len(out) > 0 {
				if hasNL {
					pendingNewline = true
				} else {
					pendingSpace = true
				}
			}
			continue
		}

		// String literal.
		if ch == '"' || ch == '\'' {
			emitSeparator(ch)
			quote := ch
			out = append(out, ch)
			i++
			for i < len(in) {
				c := in[i]
				out = append(out, c)
				i++
				if c == '\\' && i < len(in) {
					out = append(out, in[i])
					i++
					continue
				}
				if c == quote {
					break
				}
			}
			prevKind = jsTokLiteral
			prevWord = ""
			continue
		}

		// Template literal `...` (preserved verbatim including ${...}).
		if ch == '`' {
			emitSeparator(ch)
			end := scanJSTemplate(in, i)
			out = append(out, in[i:end]...)
			i = end
			prevKind = jsTokLiteral
			prevWord = ""
			continue
		}

		// Regex literal /.../flags.
		if ch == '/' && canStartJSRegex(prevKind, prevWord) {
			emitSeparator('/')
			out = append(out, '/')
			i++
			inClass := false
			for i < len(in) {
				c := in[i]
				out = append(out, c)
				i++
				if c == '\\' && i < len(in) {
					out = append(out, in[i])
					i++
					continue
				}
				if c == '[' {
					inClass = true
				} else if c == ']' {
					inClass = false
				} else if c == '/' && !inClass {
					break
				} else if c == '\n' || c == '\r' {
					break
				}
			}
			for i < len(in) && ((in[i] >= 'a' && in[i] <= 'z') || (in[i] >= 'A' && in[i] <= 'Z')) {
				out = append(out, in[i])
				i++
			}
			prevKind = jsTokLiteral
			prevWord = ""
			continue
		}

		// Identifier / keyword / number word.
		if isJSWordByte(ch) {
			emitSeparator(ch)
			start := i
			for i < len(in) && isJSWordByte(in[i]) {
				i++
			}
			word := in[start:i]
			out = append(out, word...)
			prevKind = jsTokWord
			prevWord = string(word)
			continue
		}

		// ++ and -- tokens.
		if (ch == '+' || ch == '-') && i+1 < len(in) && in[i+1] == ch {
			emitSeparator(ch)
			out = append(out, ch, ch)
			i += 2
			prevKind = jsTokIncDec
			prevWord = ""
			continue
		}

		emitSeparator(ch)
		out = append(out, ch)
		i++
		prevWord = ""
		switch ch {
		case ')', ']', '}':
			prevKind = jsTokClose
		default:
			prevKind = jsTokOp
		}
	}
	return out
}

func scanJSTemplate(in []byte, start int) int {
	i := start + 1
	for i < len(in) {
		c := in[i]
		if c == '\\' && i+1 < len(in) {
			i += 2
			continue
		}
		if c == '`' {
			return i + 1
		}
		if c == '$' && i+1 < len(in) && in[i+1] == '{' {
			i += 2
			depth := 1
			for i < len(in) && depth > 0 {
				tc := in[i]
				switch tc {
				case '"', '\'':
					q := tc
					i++
					for i < len(in) {
						if in[i] == '\\' && i+1 < len(in) {
							i += 2
							continue
						}
						if in[i] == q {
							i++
							break
						}
						i++
					}
				case '`':
					i = scanJSTemplate(in, i)
				case '{':
					depth++
					i++
				case '}':
					depth--
					i++
				default:
					i++
				}
			}
			continue
		}
		i++
	}
	return i
}

func isJSWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$' || b >= 0x80
}

func needsJSSpace(prev, next byte) bool {
	if isJSWordByte(prev) && isJSWordByte(next) {
		return true
	}
	if prev == '+' && next == '+' {
		return true
	}
	if prev == '-' && next == '-' {
		return true
	}
	if prev == '/' && (next == '/' || next == '*') {
		return true
	}
	if prev >= '0' && prev <= '9' && next == '.' {
		return true
	}
	if prev == '<' && next == '!' {
		return true
	}
	if prev == '-' && next == '>' {
		return true
	}
	return false
}

func canStartJSRegex(prevKind jsTokKind, prevWord string) bool {
	switch prevKind {
	case jsTokStart, jsTokOp:
		return true
	case jsTokWord:
		switch prevWord {
		case "return", "case", "throw", "in", "instanceof", "typeof", "void",
			"delete", "new", "else", "do", "of", "yield", "await":
			return true
		}
	}
	return false
}

// MinifySVG strips XML comments and inter-tag whitespace from SVG markup
// while keeping quoted attribute values and <text>/<tspan>/<style> contents intact.
func MinifySVG(in []byte) []byte {
	out := make([]byte, 0, len(in))
	preserveDepth := 0
	i := 0
	for i < len(in) {
		if preserveDepth > 0 {
			if in[i] == '<' {
				end := scanTagEnd(in, i)
				tag := in[i:end]
				name, closing, selfClosing := parseTagMeta(tag)
				if name == "text" || name == "tspan" || name == "style" || name == "pre" {
					if closing && preserveDepth > 0 {
						preserveDepth--
					} else if !closing && !selfClosing {
						preserveDepth++
					}
				}
				out = append(out, tag...)
				i = end
				continue
			}
			out = append(out, in[i])
			i++
			continue
		}

		// Strip XML comments <!-- ... -->.
		if bytes.HasPrefix(in[i:], []byte("<!--")) {
			end := bytes.Index(in[i+4:], []byte("-->"))
			if end < 0 {
				break
			}
			i += 4 + end + 3
			continue
		}

		// Tag.
		if in[i] == '<' {
			end := scanTagEnd(in, i)
			tag := in[i:end]
			name, closing, selfClosing := parseTagMeta(tag)
			out = append(out, compactTag(tag)...)
			if !closing && !selfClosing && (name == "text" || name == "tspan" || name == "style" || name == "pre") {
				preserveDepth++
			}
			i = end
			continue
		}

		// Inter-tag text/whitespace.
		start := i
		for i < len(in) && in[i] != '<' {
			i++
		}
		trimmed := bytes.TrimSpace(in[start:i])
		if len(trimmed) > 0 {
			out = append(out, collapseSpaces(trimmed)...)
		}
	}
	return out
}
