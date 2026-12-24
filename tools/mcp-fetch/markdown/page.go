package markdown

import (
	"iter"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// minArticleShare is the smallest share of the text of a page that an
// article must hold for [lacksContent] to accept it. The share leaves
// room for text that readability removes on purpose, such as menus and
// feedback forms.
const minArticleShare = 0.5

// skippedAtoms are the elements whose text does not count as content of
// a page.
var skippedAtoms = []atom.Atom{
	atom.Head, atom.Script, atom.Style, atom.Noscript, atom.Template,
	atom.Iframe, atom.Textarea, atom.Select, atom.Button,
	atom.Nav, atom.Header, atom.Footer, atom.Aside,
}

// lacksContent reports whether article leaves out content of the page
// doc. The content is the text of the first main element, or of the
// whole page when it does not have one. The article leaves out content
// in each of these cases:
//
//   - It lacks a text of a tab panel. Readability removes a panel that
//     the page hides, and can choose a single panel as the article.
//   - It holds less than [minArticleShare] of the text.
func lacksContent(doc, article *html.Node) bool {
	kept := map[string]bool{}
	for text := range texts(article, false) {
		kept[text] = true
	}

	content := doc
	if main := find(doc, isMain); main != nil {
		content = main
	}

	var total, held int

	for text, inPanel := range texts(content, false) {
		total += len(text)

		switch {
		case kept[text]:
			held += len(text)
		case inPanel:
			return true
		}
	}

	return float64(held) < minArticleShare*float64(total)
}

// texts yields the text of each text node in n with collapsed
// whitespace, and whether the node lies in a tab panel. The inPanel
// argument says whether n itself lies in one. It skips blank texts and
// the elements in [skippedAtoms].
func texts(n *html.Node, inPanel bool) iter.Seq2[string, bool] {
	return func(yield func(string, bool) bool) {
		walkTexts(n, inPanel, yield)
	}
}

// walkTexts calls yield for each text that [texts] yields for n. It
// reports false after yield returns false.
func walkTexts(n *html.Node, inPanel bool, yield func(string, bool) bool) bool {
	if n.Type == html.TextNode {
		text := strings.Join(strings.Fields(n.Data), " ")

		return text == "" || yield(text, inPanel)
	}

	if slices.Contains(skippedAtoms, n.DataAtom) {
		return true
	}

	inPanel = inPanel || attr(n, "role") == "tabpanel"

	for child := range n.ChildNodes() {
		if !walkTexts(child, inPanel, yield) {
			return false
		}
	}

	return true
}

// isMain reports whether n is the main element of a page.
func isMain(n *html.Node) bool {
	return n.DataAtom == atom.Main || attr(n, "role") == "main"
}

// markdownLink returns the absolute address of the Markdown version that
// the page doc at pageURL links with a link element, such as
//
//	<link rel="alternate" type="text/markdown" href="index.md">
//
// A relative href resolves against the base element of the page, and a
// relative base element resolves against pageURL. The result is nil when
// the page does not link a Markdown version.
func markdownLink(doc *html.Node, pageURL *url.URL) *url.URL {
	link := find(doc, func(n *html.Node) bool {
		mediaType, _, _ := strings.Cut(attr(n, "type"), ";")

		return n.DataAtom == atom.Link &&
			strings.EqualFold(strings.TrimSpace(mediaType), "text/markdown") &&
			slices.Contains(strings.Fields(strings.ToLower(attr(n, "rel"))), "alternate") &&
			attr(n, "href") != ""
	})
	if link == nil {
		return nil
	}

	href, err := url.Parse(strings.TrimSpace(attr(link, "href")))
	if err != nil {
		return nil
	}

	baseURL := pageURL

	base := find(doc, func(n *html.Node) bool {
		return n.DataAtom == atom.Base && attr(n, "href") != ""
	})
	if base != nil {
		baseHref, err := url.Parse(strings.TrimSpace(attr(base, "href")))
		if err == nil {
			baseURL = pageURL.ResolveReference(baseHref)
		}
	}

	return baseURL.ResolveReference(href)
}

// find returns the first descendant of n that match accepts, or nil.
func find(n *html.Node, match func(*html.Node) bool) *html.Node {
	for d := range n.Descendants() {
		if match(d) {
			return d
		}
	}

	return nil
}

// attr returns the value of the attribute key of n, or "" when n does
// not have it.
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}

	return ""
}
