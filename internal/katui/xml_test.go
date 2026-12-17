package katui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/orn1983/katui/internal/webui"
)

func TestWebXMLViews(t *testing.T) {
	b := &webBroker{}
	data := []byte(`<order id="111"><item>7</item></order>`)
	for _, mode := range []string{"auto", "xml", "xml-tree"} {
		view, err := b.Inspect(t.Context(), data, webui.InspectOptions{Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		if mode == "xml-tree" {
			kinds := webTreeKinds(t, view.Tree)
			if view.Format != mode || kinds["<order>"] != "object" || kinds[`@id = "111"`] != "string" || kinds[`#text = "7"`] != "string" {
				t.Fatalf("XML tree: %v", kinds)
			}
		} else if view.Format != "xml" || !strings.Contains(view.Text, "\n  <item>7</item>") {
			t.Fatalf("%s: %+v", mode, view)
		}
	}
}

func TestInspectXMLOrderedTree(t *testing.T) {
	raw := `<?xml version="1.0"?><p:order xmlns:p="urn:demo" id='42'><p:item code="A&amp;B">Ólafur</p:item><!-- repeat --><p:item/><note><![CDATA[<x>]]></note></p:order>`
	want := `<?xml version="1.0"?>
<p:order xmlns:p="urn:demo" id='42'>
  <p:item code="A&amp;B">Ólafur</p:item>
  <!-- repeat -->
  <p:item/>
  <note><![CDATA[<x>]]></note>
</p:order>`
	text, root, limited, err := inspectXML(t.Context(), []byte("\ufeff"+raw), len(want), true, false)
	if err != nil || limited || text != want {
		t.Fatalf("got %q, limited=%t, err=%v", text, limited, err)
	}
	if root == nil || root.label != "<p:order>" || root.parent != nil || len(root.children) != 6 {
		t.Fatalf("unexpected XML root %#v", root)
	}
	for i, want := range []string{`@xmlns:p = "urn:demo"`, `@id = "42"`, "<p:item>", `#comment = " repeat "`, "<p:item>", "<note>"} {
		child := root.children[i]
		if child.parent != root || child.label != want {
			t.Errorf("child %d = %#v, want %s", i, child, want)
		}
	}
	item := root.children[2]
	if item.value != xmlElement(`<p:item code="A&amp;B">Ólafur</p:item>`) || root.children[4].value != xmlElement("<p:item/>") {
		t.Fatal("element previews lost source content")
	}
	if len(item.children) != 2 || item.children[0].value != "A&B" || !strings.Contains(item.children[1].search, "Ólafur") ||
		root.children[5].children[0].value != "<x>" {
		t.Fatal("attribute, text or CDATA was lost")
	}
	pretty, n, limited, err := inspectXML(t.Context(), []byte(want), len(want), false, false)
	if err != nil || pretty != want || n != nil || limited {
		t.Fatal("text-only rendering changed already formatted XML or allocated a tree")
	}
}

func TestInspectXMLWhitespace(t *testing.T) {
	preserved := `<p xml:space="preserve"><b>  </b> <c xml:space="default"> <i/> </c></p>`
	text, root, _, err := inspectXML(t.Context(), []byte(preserved), len(preserved), true, false)
	if err != nil || text != preserved || len(root.children) != 4 || root.children[2].value != " " ||
		len(root.children[1].children) != 1 || root.children[1].children[0].value != "  " || len(root.children[3].children) != 2 {
		t.Fatalf("lost inherited or reset xml:space in tree: %+v, %v", root, err)
	}
	for _, raw := range []string{
		`<p>left <b>one</b> &amp; <i>two</i>.</p>`,
		`<x><child><a/><b/></child> trailing text</x>`,
		`<p xml:space="preserve">   <b/> <i/>     </p>`,
		`<p><![CDATA[  ]]><br/></p>`, `<p>   </p>`, `<p></p>`,
	} {
		got, _, _, err := inspectXML(t.Context(), []byte(raw), len(raw), false, false)
		if err != nil || got != raw {
			t.Errorf("mixed or preserved content changed: want %q, got %q (%v)", raw, got, err)
		}
	}
}

func TestXMLWhitespaceNodes(t *testing.T) {
	for _, tc := range []struct {
		raw, value   string
		count, index int
	}{
		{"<p>  </p>", "  ", 1, 0},
		{"<p>\n\t</p>", "\n\t", 1, 0},
		{"<p><b>one</b> <i>two</i></p>", " ", 3, 1},
	} {
		got, root, _, err := inspectXML(t.Context(), []byte(tc.raw), len(tc.raw), true, false)
		if err != nil || got != tc.raw || len(root.children) != tc.count || root.children[tc.index].value != tc.value {
			t.Fatalf("whitespace changed in %q: %q, %v", tc.raw, got, err)
		}
	}
	const raw = "<p>\r\n\t<a/>\n     <b/>\n</p>"
	got, root, _, err := inspectXML(t.Context(), []byte(raw), 1024, true, false)
	if err != nil || got != "<p>\n  <a/>\n  <b/>\n</p>" || len(root.children) != 2 {
		t.Fatalf("unexpected indentation or extra text nodes: %q, %v", got, err)
	}
}

func TestXMLDeclarationAndAttributeQuotes(t *testing.T) {
	const raw = `<?xml version = '1.0' encoding="UTF-8" standalone='yes'?>
<?style?>
<x a='"' b="'" c="&quot;"/>`
	if _, _, _, err := inspectXML(t.Context(), []byte(raw), 1024, true, false); err != nil {
		t.Fatal(err)
	}
}

func TestInspectXMLRejectsInvalidDocuments(t *testing.T) {
	for _, raw := range []string{
		"", "just text", "</a>", "<a>", "<a></b>", "<a/><b/>", "prefix<a/>", "<a/>tail", "<!-- only a comment -->",
		`<a id="x" id="y"/>`, `<a>&custom;</a>`, `<a/><?xml version="1.0"?>`,
		`<!DOCTYPE x SYSTEM "https://invalid.example/"><x/>`, `<!DOCTYPE x [<!ENTITY other "text">]><x>&other;</x>`,
		"<a>\xff</a>", `<?xml?><a/>`, `<?xml nonsense?><a/>`, `<?xml version="1.0" standalone="maybe"?><a/>`,
		`<a x="1"y="2"/>`, `<a x='1'y='2'/>`, `<a><?test=ok?></a>`,
		"<a><!--\x00--></a>", "<a><?test \x00?></a>",
	} {
		if _, _, _, err := inspectXML(t.Context(), []byte(raw), 1024, true, false); err == nil {
			t.Errorf("accepted %q", raw)
		}
		if detected, err := inspectAuto(t.Context(), []byte(raw), nil, nil, nil, 1024); err != nil || detected.format != "" {
			t.Errorf("expected raw fallback for %q, got %q, %v", raw, detected.format, err)
		}
	}
}

func TestWideXMLTree(t *testing.T) {
	raw := "<root><list>" + strings.Repeat("<x/>", 10_000) + "<last>needle</last></list></root>"
	_, root, limited, err := inspectXML(t.Context(), []byte(raw), 1<<20, true, true)
	if err != nil || limited {
		t.Fatalf("wide tree: limited=%t, error=%v", limited, err)
	}
	var count int
	var visit func(*payloadNode)
	visit = func(n *payloadNode) {
		if len(n.childNodes()) > 100 {
			t.Fatalf("would materialize %d widgets at once", len(n.childNodes()))
		}
		if n.label == "<x>" {
			count++
		}
		for _, child := range n.childNodes() {
			if child.parent != n {
				t.Fatalf("lost search path for %s", child.label)
			}
			visit(child)
		}
	}
	visit(root)
	if count != 10_000 || !treeContains(root, "needle") {
		t.Fatal("range grouping dropped XML nodes")
	}
	out := renderText{limit: 100}
	out.writeXMLPreview(t.Context(), root.children[0].children[1])
	if out.String() != "<last>needle</last>" {
		t.Fatalf("wrong range preview %q", out.String())
	}
}

func TestInspectXMLLimits(t *testing.T) {
	raw := []byte("<root>" + strings.Repeat("<x/>", 2200) + "</root>")
	for _, full := range []bool{false, true} {
		text, n, limited, err := inspectXML(t.Context(), raw, 1<<20, true, full)
		if err != nil || limited == full || strings.Count(text, "<x/>") != 2200 {
			t.Fatalf("full=%t, limited=%t, err=%v", full, limited, err)
		}
		got, want := len(n.children), 1999
		if full {
			got, want = 0, 2200
			for _, group := range n.children {
				got += len(group.children)
			}
		}
		if got != want {
			t.Fatalf("got %d children, want %d", got, want)
		}
	}
	deep := []byte(strings.Repeat("<x>", 40) + strings.Repeat("</x>", 40))
	if _, _, limited, err := inspectXML(t.Context(), deep, 1<<20, true, false); err != nil || !limited {
		t.Fatal("preview depth limit was not enforced")
	}
	if _, _, limited, err := inspectXML(t.Context(), deep, 1<<20, true, true); err != nil || limited {
		t.Fatal("full tree was truncated")
	}
	if _, _, _, err := inspectXML(t.Context(), deep, 40, true, true); !errors.Is(err, errRenderLimit) {
		t.Fatalf("expected output limit, got %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, _, err := inspectXML(ctx, raw, 1<<20, true, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}
