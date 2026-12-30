package katui

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/orn1983/katui/internal/webui"
)

const (
	webDisplayLimit   = 1 << 20
	webFormattedLimit = 16 << 20
)

func (b *webBroker) Inspect(ctx context.Context, value []byte, opts webui.InspectOptions) (webui.Inspection, error) {
	if opts.Mode == "auto" || opts.Mode == "auto-compare" {
		detected, err := inspectAuto(ctx, value, nil, nil, nil, webFormattedLimit)
		return webui.Inspection{Format: detected.format, Text: detected.text}, err
	}
	if !utf8.Valid(value) {
		return webui.Inspection{}, errors.New("this payload is not UTF-8 text")
	}
	switch opts.Mode {
	case "tree":
		return inspectWebTree(ctx, "Root", value, nil)
	case "json":
		text, err := prettyJSON(ctx, value, webFormattedLimit)
		return webui.Inspection{Format: "json", Text: text}, err
	case "xml", "xml-tree":
		text, root, limited, err := inspectXML(ctx, value, webFormattedLimit, opts.Mode == "xml-tree", false)
		if err != nil {
			return webui.Inspection{}, err
		}
		if root != nil {
			return webTreeResult(root, limited, "xml-tree"), ctx.Err()
		}
		return webui.Inspection{Format: "xml", Text: text}, ctx.Err()
	}
	if err := validateColumns(opts.Columns); err != nil {
		return webui.Inspection{}, err
	}
	data, notices, err := parseCSV(ctx, string(value), profile{Header: opts.Header, Delimiter: opts.Delimiter, Columns: opts.Columns}, false, 200, 256<<10)
	if err != nil {
		return webui.Inspection{}, err
	}
	columns, rows := data.names, data.rows
	if opts.Mode == "pivot" {
		columns = append([]string{"Column"}, make([]string, len(data.rows))...)
		rows = make([][]string, len(data.names))
		for i, name := range data.names {
			rows[i] = make([]string, len(columns))
			rows[i][0] = name
		}
		for i, row := range data.rows {
			columns[i+1] = "Row " + integer(int64(i+1))
			for j, value := range row {
				rows[j][i+1] = value
			}
		}
	}
	return webui.Inspection{Columns: columns, Rows: rows, Notice: strings.Join(notices, " ")}, ctx.Err()
}

func inspectWebTree(ctx context.Context, label string, value []byte, schema *loadedSchema) (webui.Inspection, error) {
	decoded, err := decodeTreeValue(ctx, value, schema, label, "")
	if err != nil {
		return webui.Inspection{}, err
	}
	tree, limited := buildTree(ctx, label, decoded, false)
	return webTreeResult(tree, limited, "tree"), ctx.Err()
}

func webTreeResult(tree *payloadNode, limited bool, format string) webui.Inspection {
	out := webui.Inspection{Format: format, Tree: ptr(webTree(tree))}
	if limited {
		out.Notice = "The tree was limited to 2,000 nodes and 30 levels."
	}
	return out
}

func webTree(node *payloadNode) webui.TreeNode {
	out := webui.TreeNode{Label: node.label, Kind: node.treeKind(), Format: node.fieldFormat()}
	for _, child := range node.children {
		out.Children = append(out.Children, webTree(child))
	}
	return out
}
