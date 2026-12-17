package katui

import (
	"maps"

	"github.com/orn1983/katui/internal/fieldformat"
	"github.com/rivo/tview"
)

// Keep the ProtoJSON value intact. For a map or list, row names a particular
// entry while key and name identify the field shared by all entries.
type protoBytes struct {
	topic, key, name, suggested string
	row, raw                    string
}

func (b protoBytes) label(id, text string) string {
	switch id {
	case "base64":
		text = "base64 " + prettyValue(text)
	case "hex":
		text = "0x" + text
	case "utf8":
		text = "UTF-8 " + safe(prettyValue(text), false)
	}
	return b.row + " = " + text
}

func (n *payloadNode) fieldTopic() string {
	b, _ := n.value.(protoBytes)
	return b.topic
}

// Normal browsing only needs the selected representation. A picker can
// request all the compatible previews and full clipboard values separately.
func (b protoBytes) formatted(rules map[string]string) (id, value string) {
	return fieldformat.Value(b.raw, fieldRule(rules, b.key, b.suggested))
}

func (p *payloadPane) treeText(n *payloadNode, limit int) string {
	if b, ok := n.value.(protoBytes); ok {
		if id, value := b.formatted(p.u.profile(b.topic).FieldFormats); id != "base64" {
			return b.label(id, shortened(value, limit))
		}
	}
	return shortened(n.label, limit)
}

func (p *payloadPane) treeLabel(n *payloadNode) string {
	return tview.Escape(safe(p.treeText(n, 240), false))
}

func (p *payloadPane) applyFieldFormat(node *payloadNode, f *fieldformat.Choices, id string, matching, remember bool) {
	topic := node.fieldTopic()
	current := p.u.profile(topic)
	current.temporaryFormats = !remember
	change := func(target *profile) {
		target.FieldFormats = setFieldFormat(target.FieldFormats, f, id, matching)
	}
	change(&current)
	track := func(key string) {
		if remember {
			delete(current.formatOverrides, key)
		} else {
			if current.formatOverrides == nil {
				current.formatOverrides = make(map[string]string)
			}
			current.formatOverrides[key] = current.FieldFormats[key]
		}
	}
	if matching {
		track("@" + f.Suggested)
	}
	if !matching || id != "base64" {
		track(f.Key)
	}
	p.u.updateProfile(topic, current, "")
	if remember {
		// A session can also contain temporary choices. Persist just this edit.
		if err := p.u.prefs.edit(topic, change); err != nil {
			p.notice("Applied for this session only. " + err.Error())
		}
	}
	// Relabel only materialized rows, keeping the cursor and open branches.
	// Unopened branches will use the updated rule when they become visible.
	if root := p.tree.GetRoot(); root != nil {
		p.tree.reveal = true
		root.Walk(func(w, _ *tview.TreeNode) bool {
			n := w.GetReference().(*payloadNode)
			if b, ok := n.value.(protoBytes); ok && b.topic == topic && (b.key == f.Key || matching && b.suggested == f.Suggested) {
				n.wrapped = nil
				w.SetText(p.treeLabel(n))
			}
			return true
		})
	}
	p.scheduleSearch()
}

func (n *payloadNode) fieldFormat() *fieldformat.Choices {
	b, ok := n.value.(protoBytes)
	if !ok {
		return nil
	}
	f := &fieldformat.Choices{Key: b.key, Name: b.name, Suggested: b.suggested}
	f.Options = fieldformat.Bytes(b.raw)
	for i, option := range f.Options {
		f.Options[i].Text = b.label(option.ID, option.Value)
	}
	return f
}

func fieldRule(rules map[string]string, key, suggested string) string {
	if id := rules[key]; id != "" {
		return id
	}
	if suggested != "" && rules["@"+suggested] == suggested {
		return suggested
	}
	return "base64"
}

func selectedFieldFormat(rules map[string]string, f *fieldformat.Choices) string {
	id := fieldRule(rules, f.Key, f.Suggested)
	for _, option := range f.Options {
		if option.ID == id {
			return id
		}
	}
	return "base64"
}

// Rules are also read by background searches. Publish a new map on edits.
// A per-field choice, including a Base64 opt-out, wins over a matching rule.
func setFieldFormat(rules map[string]string, f *fieldformat.Choices, id string, matching bool) map[string]string {
	next := maps.Clone(rules)
	if next == nil {
		next = make(map[string]string)
	}
	if matching && f.Suggested != "" {
		key := "@" + f.Suggested
		if id == "base64" {
			delete(next, key)
		} else {
			delete(next, f.Key)
			next[key] = f.Suggested
		}
	} else if id == "base64" && next["@"+f.Suggested] == "" {
		delete(next, f.Key)
	} else {
		next[f.Key] = id
	}
	return next
}
