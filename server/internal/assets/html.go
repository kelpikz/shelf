package assets

import (
	"bytes"
	"strings"
)

// CompactHTML removes redundant indentation, newlines, and HTML comments while
// preserving whitespace inside <pre>, <code>, <textarea>, <script>, and <style>
// as well as single spaces between inline elements and text.
func CompactHTML(in []byte) []byte {
	out := make([]byte, 0, len(in))
	preserveDepth := 0
	prevWasBlock := true // treat start of document like a block boundary

	i := 0
	for i < len(in) {
		// Inside <pre> or <code>, preserve all bytes verbatim.
		if preserveDepth > 0 {
			if in[i] == '<' {
				end := scanTagEnd(in, i)
				tag := in[i:end]
				name, closing, selfClosing := parseTagMeta(tag)
				if name == "pre" || name == "code" {
					if closing {
						preserveDepth--
						if preserveDepth == 0 {
							prevWasBlock = isHTMLBlockTag(name)
						}
					} else if !selfClosing {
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

		// Strip regular HTML comments (keep conditional comments like <!--[if ...]>).
		if bytes.HasPrefix(in[i:], []byte("<!--")) && !bytes.HasPrefix(in[i:], []byte("<!--[")) {
			end := bytes.Index(in[i+4:], []byte("-->"))
			if end < 0 {
				break
			}
			i += 4 + end + 3
			continue
		}

		// Tag or doctype.
		if in[i] == '<' {
			end := scanTagEnd(in, i)
			tag := in[i:end]
			name, closing, selfClosing := parseTagMeta(tag)
			out = append(out, compactTag(tag)...)
			i = end

			if !closing && !selfClosing {
				switch name {
				case "script", "style", "textarea":
					closeTag := "</" + name
					closePos := findClosingTag(in, i, closeTag)
					if closePos < 0 {
						out = append(out, in[i:]...)
						return out
					}
					out = append(out, in[i:closePos]...)
					closeEnd := scanTagEnd(in, closePos)
					out = append(out, compactTag(in[closePos:closeEnd])...)
					i = closeEnd
					prevWasBlock = isHTMLBlockTag(name)
					continue
				case "pre", "code":
					preserveDepth++
					continue
				}
			}

			prevWasBlock = isHTMLBlockTag(name)
			continue
		}

		// Text node.
		start := i
		for i < len(in) && in[i] != '<' {
			i++
		}
		text := in[start:i]
		nextIsBlock := i >= len(in)
		if !nextIsBlock {
			// Skip comments to inspect the next real tag.
			peek := i
			for peek < len(in) && bytes.HasPrefix(in[peek:], []byte("<!--")) && !bytes.HasPrefix(in[peek:], []byte("<!--[")) {
				end := bytes.Index(in[peek+4:], []byte("-->"))
				if end < 0 {
					peek = len(in)
					break
				}
				peek += 4 + end + 3
			}
			if peek >= len(in) {
				nextIsBlock = true
			} else if in[peek] == '<' {
				end := scanTagEnd(in, peek)
				nextName, _, _ := parseTagMeta(in[peek:end])
				nextIsBlock = isHTMLBlockTag(nextName)
			}
		}

		collapsed := collapseSpaces(text)
		if prevWasBlock {
			collapsed = bytes.TrimLeft(collapsed, " ")
		}
		if nextIsBlock {
			collapsed = bytes.TrimRight(collapsed, " ")
		}
		if len(collapsed) > 0 {
			out = append(out, collapsed...)
			prevWasBlock = false
		}
	}
	return out
}

func scanTagEnd(in []byte, start int) int {
	i := start + 1
	var quote byte
	for i < len(in) {
		c := in[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			i++
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			i++
			continue
		}
		if c == '>' {
			return i + 1
		}
		i++
	}
	return len(in)
}

func parseTagMeta(tag []byte) (name string, closing bool, selfClosing bool) {
	if len(tag) < 2 || tag[0] != '<' {
		return "", false, false
	}
	i := 1
	for i < len(tag) && isASCIIWhitespace(tag[i]) {
		i++
	}
	if i < len(tag) && tag[i] == '/' {
		closing = true
		i++
		for i < len(tag) && isASCIIWhitespace(tag[i]) {
			i++
		}
	}
	start := i
	for i < len(tag) && !isASCIIWhitespace(tag[i]) && tag[i] != '>' && tag[i] != '/' {
		i++
	}
	name = strings.ToLower(string(tag[start:i]))
	if !closing && len(tag) >= 3 && tag[len(tag)-1] == '>' {
		j := len(tag) - 2
		for j > start && isASCIIWhitespace(tag[j]) {
			j--
		}
		if tag[j] == '/' {
			selfClosing = true
		}
	}
	return name, closing, selfClosing
}

func compactTag(tag []byte) []byte {
	if len(tag) < 2 || tag[0] != '<' || tag[len(tag)-1] != '>' {
		return tag
	}
	out := make([]byte, 0, len(tag))
	out = append(out, '<')
	i := 1
	for i < len(tag)-1 && isASCIIWhitespace(tag[i]) {
		i++
	}
	if i < len(tag)-1 && tag[i] == '/' {
		out = append(out, '/')
		i++
		for i < len(tag)-1 && isASCIIWhitespace(tag[i]) {
			i++
		}
	}
	pendingSpace := false
	for i < len(tag)-1 {
		c := tag[i]
		if c == '"' || c == '\'' {
			if pendingSpace && len(out) > 0 && out[len(out)-1] != '=' {
				out = append(out, ' ')
			}
			pendingSpace = false
			q := c
			out = append(out, c)
			i++
			for i < len(tag)-1 {
				out = append(out, tag[i])
				if tag[i] == q {
					i++
					break
				}
				i++
			}
			continue
		}
		if isASCIIWhitespace(c) {
			for i < len(tag)-1 && isASCIIWhitespace(tag[i]) {
				i++
			}
			pendingSpace = true
			continue
		}
		if c == '=' {
			pendingSpace = false
			out = append(out, '=')
			i++
			continue
		}
		if c == '/' && i == len(tag)-2 {
			// Keep a space before "/>" if the preceding token is an unquoted
			// attribute value (e.g. value=foo />), otherwise HTML5 folds "/"
			// into the attribute value.
			if pendingSpace && endsWithUnquotedAttrValue(out) {
				out = append(out, ' ')
			}
			pendingSpace = false
			out = append(out, '/')
			i++
			continue
		}
		if pendingSpace && len(out) > 0 && out[len(out)-1] != '=' {
			out = append(out, ' ')
		}
		pendingSpace = false
		out = append(out, c)
		i++
	}
	out = append(out, '>')
	return out
}

func endsWithUnquotedAttrValue(out []byte) bool {
	if len(out) == 0 {
		return false
	}
	last := out[len(out)-1]
	if last == '"' || last == '\'' {
		return false
	}
	for i := len(out) - 1; i >= 0; i-- {
		if out[i] == '=' {
			return true
		}
		if out[i] == ' ' || out[i] == '<' {
			return false
		}
	}
	return false
}

func findClosingTag(in []byte, start int, closePrefix string) int {
	n := len(closePrefix)
	for i := start; i+n <= len(in); i++ {
		if in[i] != '<' || in[i+1] != '/' {
			continue
		}
		if strings.EqualFold(string(in[i:i+n]), closePrefix) {
			if i+n == len(in) || in[i+n] == '>' || isASCIIWhitespace(in[i+n]) {
				return i
			}
		}
	}
	return -1
}

func collapseSpaces(in []byte) []byte {
	out := make([]byte, 0, len(in))
	inSpace := false
	for _, b := range in {
		if isASCIIWhitespace(b) {
			if !inSpace {
				out = append(out, ' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		out = append(out, b)
	}
	return out
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func isHTMLBlockTag(name string) bool {
	switch name {
	case "!doctype", "html", "head", "body", "meta", "title", "link", "base",
		"style", "script", "main", "header", "footer", "nav", "section",
		"article", "aside", "div", "h1", "h2", "h3", "h4", "h5", "h6",
		"p", "hr", "br", "ul", "ol", "li", "dl", "dt", "dd",
		"form", "fieldset", "legend", "details", "summary",
		"table", "thead", "tbody", "tfoot", "tr", "th", "td",
		"colgroup", "col", "caption", "figure", "figcaption",
		"blockquote", "pre", "address", "noscript", "template", "dialog":
		return true
	}
	return false
}
