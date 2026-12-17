package katui

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Element previews share slices of the formatted document.
type xmlElement string

type xmlPart struct {
	end    int
	node   *payloadNode
	kind   byte // '<' opens an element, '>' closes it, ' ' is text, 0 is standalone markup.
	inline bool
}

func xmlName(n xml.Name) string {
	if n.Space != "" {
		return n.Space + ":" + n.Local
	}
	return n.Local
}

// RawToken treats the declaration as a processing instruction, so it also
// accepts a missing version or unrelated text in place of the declaration.
var xmlDeclaration = regexp.MustCompile(`^<\?xml\s+version\s*=\s*("1\.0"|'1\.0')` +
	`(\s+encoding\s*=\s*(?i:"utf-8"|'utf-8'))?` +
	`(\s+standalone\s*=\s*("(yes|no)"|'(yes|no)'))?\s*\?>$`)

func invalidXMLChar(r rune) bool {
	return r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xfffe || r == 0xffff
}

// The decoder checks matching quotes but accepts adjacent attributes.
func spacedXMLAttributes(tag []byte) bool {
	var quote byte
	for i, b := range tag {
		if quote == 0 {
			if b == '"' || b == '\'' {
				quote = b
			}
		} else if b == quote {
			if i+1 == len(tag) || !strings.ContainsRune(" \t\n\r/>", rune(tag[i+1])) {
				return false
			}
			quote = 0
		}
	}
	return true
}

// Keep the original spelling of tags, prefixes, entities and CDATA. Collect
// token boundaries before indenting: text after a child can turn the entire
// element into mixed content, where inserting whitespace changes its value.
func inspectXML(ctx context.Context, data []byte, limit int, tree, full bool) (text string, root *payloadNode, limited bool, err error) {
	if err := ctx.Err(); err != nil {
		return "", nil, false, err
	}
	data = withoutUTF8BOM(data)
	if !utf8.Valid(data) {
		return "", nil, false, errors.New("expected UTF-8 XML")
	}
	dec := xml.NewDecoder(contextReader{ctx, bytes.NewReader(data)})
	type opening struct {
		name          xml.Name
		part          int
		preserveSpace bool
	}
	var stack []opening
	var parts []xmlPart
	count := 0
	canAdd := func(depth int) bool {
		if !tree {
			return false
		}
		if !full && (depth > 30 || count >= 2000) {
			limited = true
			return false
		}
		count++
		return true
	}

	seenRoot := false
	for {
		if err := ctx.Err(); err != nil {
			return "", nil, false, err
		}
		start := int(dec.InputOffset())
		tok, err := dec.RawToken() // Keep namespace prefixes. Check matching end tags below.
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", nil, false, err
		}
		part := xmlPart{end: int(dec.InputOffset())}
		depth := len(stack)
		var parent *xmlPart
		preserveSpace := false
		if depth > 0 {
			parent = &parts[stack[depth-1].part]
			preserveSpace = stack[depth-1].preserveSpace
		}
		leaf := func(key string, value []byte) {
			if parent != nil && canAdd(depth) {
				n := newTreeNode(key, string(value), parent.node)
				n.label = safe(n.label, false)
				parent.node.children = append(parent.node.children, n)
			}
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 && seenRoot {
				return "", nil, false, errors.New("XML must have a single root element")
			}
			if len(t.Attr) > 1 && !spacedXMLAttributes(data[start:part.end]) {
				return "", nil, false, errors.New("XML attributes must be separated by whitespace")
			}
			seenRoot = true
			part.kind = '<'
			if canAdd(depth) {
				label := "<" + xmlName(t.Name) + ">"
				part.node = &payloadNode{label: shortened(label, 240), search: label}
				if parent == nil {
					root = part.node
				} else {
					part.node.parent = parent.node
					parent.node.children = append(parent.node.children, part.node)
				}
			}
			attrs := make(map[xml.Name]bool, len(t.Attr))
			for _, attr := range t.Attr {
				if err := ctx.Err(); err != nil {
					return "", nil, false, err
				}
				if attrs[attr.Name] {
					return "", nil, false, fmt.Errorf("duplicate XML attribute %q", xmlName(attr.Name))
				}
				attrs[attr.Name] = true
				if attr.Name.Space == "xml" && attr.Name.Local == "space" {
					preserveSpace = attr.Value == "preserve"
					part.inline = preserveSpace
				}
				if canAdd(depth + 1) {
					n := newTreeNode("@"+xmlName(attr.Name), attr.Value, part.node)
					n.label = safe(n.label, false)
					part.node.children = append(part.node.children, n)
				}
			}
			stack = append(stack, opening{t.Name, len(parts), preserveSpace})
		case xml.EndElement:
			if depth == 0 || stack[depth-1].name != t.Name {
				return "", nil, false, fmt.Errorf("unexpected XML closing tag </%s>", xmlName(t.Name))
			}
			if full && parent.node != nil && len(parent.node.children) > 100 {
				groupXMLChildren(ctx, parent.node, 0)
			}
			first := stack[depth-1].part
			stack = stack[:depth-1]
			if start == part.end { // Synthetic end token for <tag/>.
				parent.kind = 0
				continue
			}
			if len(parts) == first+1 { // Empty element with explicit closing tag.
				parent.inline = true
			}
			part.kind = '>'
		case xml.CharData:
			part.kind = ' '
			raw := data[start:part.end]
			if len(bytes.Trim(raw, " \t\n\r")) == 0 {
				if parent == nil {
					break
				}
				// Distinguish indentation from a scalar containing only spaces
				// or a separator between two inline elements.
				if !preserveSpace && !parent.inline {
					first := len(parts) == stack[depth-1].part+1
					last := bytes.HasPrefix(data[part.end:], []byte("</"))
					scalar := first && last
					separator := !first && !last && !bytes.ContainsAny(raw, "\n\r")
					if !scalar && !separator {
						break
					}
				}
			}
			if parent == nil {
				return "", nil, false, errors.New("text outside the XML root element")
			}
			parent.inline = true
			if bytes.HasPrefix(raw, []byte("<![CDATA[")) {
				leaf("#cdata", t)
			} else {
				leaf("#text", t)
			}
		case xml.Comment:
			if bytes.IndexFunc(t, invalidXMLChar) >= 0 {
				return "", nil, false, errors.New("invalid character in XML comment")
			}
			leaf("#comment", t)
		case xml.ProcInst:
			raw := data[start:part.end]
			if bytes.IndexFunc(raw, invalidXMLChar) >= 0 {
				return "", nil, false, errors.New("invalid character in XML processing instruction")
			}
			if strings.EqualFold(t.Target, "xml") {
				if start != 0 || !xmlDeclaration.Match(raw) {
					return "", nil, false, errors.New("invalid or misplaced XML declaration")
				}
			} else if len(raw) > len(t.Target)+4 && !strings.ContainsRune(" \t\n\r", rune(raw[2+len(t.Target)])) {
				return "", nil, false, errors.New("expected whitespace after XML processing instruction target")
			}
			leaf("?"+t.Target, t.Inst)
		case xml.Directive:
			return "", nil, false, errors.New("XML directives and DTDs are unsupported")
		}
		parts = append(parts, part)
	}
	if !seenRoot || len(stack) != 0 {
		return "", nil, false, errors.New("expected a complete XML document")
	}
	text, err = formatXML(ctx, data, parts, limit)
	if err != nil {
		return "", nil, false, err
	}
	return text, root, limited, nil
}

func formatXML(ctx context.Context, data []byte, parts []xmlPart, limit int) (string, error) {
	var out strings.Builder
	out.Grow(min(max(0, limit), len(data)))
	type element struct {
		start  int
		inline bool
		node   *payloadNode
	}
	var stack []element
	var padding []byte
	start := 0
	for _, part := range parts {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		raw := data[start:part.end]
		start = part.end
		depth := len(stack)
		inline := depth > 0 && stack[depth-1].inline
		if !inline {
			if part.kind == ' ' {
				continue
			}
			if part.kind == '>' {
				depth--
			}
			if out.Len() > 0 {
				if limit-out.Len() < 1+2*depth {
					return "", errRenderLimit
				}
				for len(padding) < 2*depth {
					padding = append(padding, ' ', ' ')
				}
				out.WriteByte('\n')
				out.Write(padding[:2*depth])
			}
		}
		if len(raw) > limit-out.Len() {
			return "", errRenderLimit
		}
		offset := out.Len()
		out.Write(raw)
		switch part.kind {
		case '<':
			stack = append(stack, element{offset, inline || part.inline, part.node})
			continue
		case '>':
			open := stack[len(stack)-1]
			offset, part.node = open.start, open.node
			stack = stack[:len(stack)-1]
		}
		if part.node != nil {
			part.node.value = xmlElement(out.String()[offset:])
		}
	}
	return out.String(), nil
}
