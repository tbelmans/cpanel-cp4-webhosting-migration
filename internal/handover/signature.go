package handover

import (
	"bytes"
	"regexp"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// A signature is the customer's own HTML, shown back to them in the
// handover message so they can copy it. It is still cleaned to what a
// signature needs: text formatting, tables, links and images from the
// web. Scripts, styles, forms, frames, event handlers and javascript: or
// other odd links go; unknown elements leave their text behind.

var (
	sigTags = map[string]bool{
		"a": true, "b": true, "strong": true, "i": true, "em": true, "u": true, "s": true, "strike": true, "small": true, "big": true,
		"sub": true, "sup": true, "br": true, "p": true, "div": true, "span": true, "font": true, "center": true, "hr": true,
		"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "blockquote": true, "pre": true, "code": true,
		"ul": true, "ol": true, "li": true, "table": true, "thead": true, "tbody": true, "tfoot": true, "tr": true, "td": true, "th": true,
		"col": true, "colgroup": true, "caption": true, "img": true,
	}
	// sigDrop are removed with everything inside them.
	sigDrop = map[string]bool{
		"script": true, "style": true, "iframe": true, "frame": true, "frameset": true, "object": true, "embed": true, "applet": true,
		"noscript": true, "template": true, "svg": true, "math": true, "head": true, "title": true, "meta": true, "link": true,
		"base": true, "form": true, "input": true, "button": true, "select": true, "textarea": true, "option": true, "audio": true,
		"video": true, "source": true, "canvas": true, "dialog": true,
	}
	sigAttrs = map[string]bool{
		"style": true, "align": true, "valign": true, "width": true, "height": true, "color": true, "bgcolor": true, "border": true,
		"cellpadding": true, "cellspacing": true, "colspan": true, "rowspan": true, "face": true, "size": true, "dir": true,
		"title": true, "alt": true, "href": true, "src": true,
	}
	badStyle = regexp.MustCompile(`(?i)expression|javascript|vbscript|url\s*\(|@import|behavior|-moz-binding|&#|\\`)
	dataImg  = regexp.MustCompile(`^data:image/(png|jpe?g|gif|webp);base64,[A-Za-z0-9+/=\s]+$`)
)

func safeURL(attr, v string) bool {
	v = strings.TrimSpace(v)
	low := strings.ToLower(v)
	switch attr {
	case "href":
		return strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "mailto:") || strings.HasPrefix(low, "tel:")
	case "src":
		return strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "http://") || dataImg.MatchString(v)
	}
	return true
}

// SanitizeHTML cleans a signature's HTML.
func SanitizeHTML(in string) string {
	ctx := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(in), ctx)
	if err != nil {
		return html.EscapeString(in)
	}
	var b bytes.Buffer
	for _, n := range nodes {
		clean(&b, n)
	}
	return b.String()
}

func clean(b *bytes.Buffer, n *html.Node) {
	switch n.Type {
	case html.TextNode:
		b.WriteString(html.EscapeString(n.Data))
		return
	case html.ElementNode:
	case html.DocumentNode:
	default:
		return // comments, doctypes
	}
	tag := strings.ToLower(n.Data)
	if n.Type == html.ElementNode && sigDrop[tag] {
		return
	}
	keep := n.Type == html.ElementNode && sigTags[tag]
	if keep {
		b.WriteString("<" + tag)
		for _, a := range n.Attr {
			k := strings.ToLower(a.Key)
			if a.Namespace != "" || !sigAttrs[k] || (k == "href" && tag != "a") || (k == "src" && tag != "img") {
				continue
			}
			if (k == "href" || k == "src") && !safeURL(k, a.Val) {
				continue
			}
			if k == "style" && badStyle.MatchString(a.Val) {
				continue
			}
			b.WriteString(" " + k + `="` + html.EscapeString(a.Val) + `"`)
		}
		if tag == "a" {
			b.WriteString(` target="_blank" rel="noopener noreferrer"`)
		}
		b.WriteString(">")
		if tag == "br" || tag == "hr" || tag == "img" || tag == "col" {
			return
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		clean(b, c)
	}
	if keep {
		b.WriteString("</" + tag + ">")
	}
}

// PlainText is the text of a signature's HTML, for the plain-text part of
// the message: line breaks where blocks and <br> are.
func PlainText(in string) string {
	nodes, err := html.ParseFragment(strings.NewReader(in), &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div})
	if err != nil {
		return in
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			b.WriteString(strings.Join(strings.Fields(n.Data), " ") + map[bool]string{true: " ", false: ""}[strings.HasSuffix(n.Data, " ")])
			return
		case html.ElementNode:
			if sigDrop[strings.ToLower(n.Data)] {
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		switch strings.ToLower(n.Data) {
		case "br", "p", "div", "tr", "li", "h1", "h2", "h3", "h4", "h5", "h6", "table", "blockquote", "pre":
			b.WriteString("\n")
		case "td", "th":
			b.WriteString(" ")
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	var lines []string
	for _, l := range strings.Split(b.String(), "\n") {
		lines = append(lines, strings.TrimRight(l, " "))
	}
	out := strings.Join(lines, "\n")
	for strings.Contains(out, "\n\n\n") {
		out = strings.ReplaceAll(out, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(out)
}
