package katui

import (
	"context"
	"fmt"
)

// Keep a view of the original siblings for previews without copying their
// subtrees. Only the rows of an expanded range need terminal widgets.
type xmlRange []*payloadNode

func groupXMLChildren(ctx context.Context, parent *payloadNode, start int) {
	items := parent.children
	step := rangeSize(len(items))
	if step == 1 {
		for _, child := range items {
			child.parent = parent
		}
		return
	}
	parent.children = nil
	for i := 0; i < len(items) && ctx.Err() == nil; i += step {
		block := items[i:min(i+step, len(items))]
		first := start + i
		group := &payloadNode{
			label: fmt.Sprintf("[%d … %d]", first, first+len(block)-1),
			value: xmlRange(block), parent: parent, children: block,
		}
		groupXMLChildren(ctx, group, first)
		parent.children = append(parent.children, group)
	}
}

func (out *renderText) writeXMLPreview(ctx context.Context, n *payloadNode) {
	items, grouped := n.value.(xmlRange)
	if !grouped {
		out.writeSafe(ctx, fmt.Sprint(n.value))
		return
	}
	for i, child := range items {
		if out.limited || ctx.Err() != nil {
			return
		}
		if i > 0 {
			out.WriteString("\n")
		}
		if element, ok := child.value.(xmlElement); ok {
			out.writeSafe(ctx, string(element))
		} else {
			out.writeSafe(ctx, child.label)
		}
	}
}
