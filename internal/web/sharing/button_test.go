package sharing

import (
	"context"
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"

	"github.com/kaecyra/gobbler/internal/web/layout"
)

// Share is a square icon button like its neighbours in the controls row: named
// by aria-label and title, drawn with the share glyph, and with no visible text
// (#673). The e2e test finds it by its name, which the old text button had too.
func TestShareButtonIsAnIconButtonNamedShare(t *testing.T) {
	var out strings.Builder
	if err := ShareButton(7).Render(context.Background(), &out); err != nil {
		t.Fatalf("render: %v", err)
	}
	var glyph strings.Builder
	if err := layout.Icon(layout.IconShare).Render(context.Background(), &glyph); err != nil {
		t.Fatalf("render icon: %v", err)
	}
	if !strings.Contains(out.String(), glyph.String()) {
		t.Errorf("button does not draw layout.IconShare:\n%s", out.String())
	}

	doc, err := xhtml.Parse(strings.NewReader(out.String()))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var button *xhtml.Node
	var find func(*xhtml.Node)
	find = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && n.Data == "button" && button == nil {
			button = n
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(doc)
	if button == nil {
		t.Fatalf("no button:\n%s", out.String())
	}
	attrs := map[string]string{}
	for _, a := range button.Attr {
		attrs[a.Key] = a.Val
	}
	for k, want := range map[string]string{"class": "btn iconbtn", "aria-label": "Share", "title": "Share"} {
		if attrs[k] != want {
			t.Errorf("%s = %q, want %q", k, attrs[k], want)
		}
	}
	var text strings.Builder
	var collect func(*xhtml.Node)
	collect = func(n *xhtml.Node) {
		if n.Type == xhtml.TextNode {
			text.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collect(c)
		}
	}
	collect(button)
	if s := strings.TrimSpace(text.String()); s != "" {
		t.Errorf("button shows text %q, want none", s)
	}
}
