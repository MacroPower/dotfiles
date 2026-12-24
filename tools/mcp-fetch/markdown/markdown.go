package markdown

import (
	"bytes"
	"fmt"
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/text/unicode/norm"

	readability "codeberg.org/readeck/go-readability/v2"
	htmltomarkdown "github.com/JohannesKaufmann/html-to-markdown/v2"
)

// Document is the Markdown of an HTML page.
type Document struct {
	// MarkdownURL is the absolute address of the Markdown version that
	// the page links with a link element, or nil.
	MarkdownURL *url.URL

	// Text is the converted page.
	Text string

	// Incomplete reports whether Text lacks content of the page. It is
	// an estimate from the amount of text and the tab panels that the
	// extraction left out.
	Incomplete bool
}

// Convert renders the HTML document at pageURL to Markdown. The address
// must be absolute, because a relative link to a Markdown version
// resolves against it. Convert first tries readability extraction to
// isolate the main article. It converts the whole document when
// extraction yields nothing usable.
//
// The contentType argument is the Content-Type header of the page, or
// "". Convert passes it to [Decode] to find the charset of body.
//
// The fence of a code block names the language of the block when the pre
// or code element has a class such as language-js or lang-js.
//
// Extraction can leave out content, such as a hidden tab panel. Convert
// does not restore it, and sets the Incomplete field of the result.
func Convert(body []byte, contentType string, pageURL *url.URL) (Document, error) {
	doc, err := parse(body, contentType)
	if err != nil {
		return Document{}, fmt.Errorf("parsing HTML: %w", err)
	}

	result := Document{MarkdownURL: markdownLink(doc, pageURL)}

	parser := readability.NewParser()
	// The converter reads the language of a code block from its class,
	// which readability removes by default.
	parser.KeepClasses = true

	// ParseDocument extracts from a clone, so doc keeps its content for
	// lacksContent and for the conversion of the whole document.
	article, err := parser.ParseDocument(doc, nil)
	if err == nil && article.Node != nil {
		// The converter splits a class only at spaces, so another
		// separator, such as a line break, reaches the fence.
		for n := range article.Node.Descendants() {
			for i, attr := range n.Attr {
				if attr.Key == "class" {
					n.Attr[i].Val = strings.Join(strings.Fields(attr.Val), " ")
				}
			}
		}

		var buf bytes.Buffer

		renderErr := article.RenderHTML(&buf)
		if renderErr == nil {
			md, mdErr := htmltomarkdown.ConvertString(buf.String())
			if mdErr == nil && strings.TrimSpace(md) != "" {
				result.Text = md
				result.Incomplete = lacksContent(doc, article.Node)

				return result, nil
			}
		}
	}

	md, err := htmltomarkdown.ConvertNode(doc)
	if err != nil {
		return Document{}, fmt.Errorf("converting HTML to Markdown: %w", err)
	}

	result.Text = string(md)

	return result, nil
}

// parse returns the tree of an HTML document. It decodes body with
// [Decode]. In the text nodes and in the alt and title attributes, it
// removes the soft hyphens and composes each accent with its letter. The
// other attributes keep their values, because a URL with a composed
// accent names another path.
func parse(body []byte, contentType string) (*html.Node, error) {
	decoded, err := Decode(body, contentType)
	if err != nil {
		return nil, err
	}

	doc, err := html.Parse(bytes.NewReader(decoded))
	if err != nil {
		return nil, fmt.Errorf("building tree: %w", err)
	}

	for n := range doc.Descendants() {
		if n.Type == html.TextNode {
			n.Data = normalize(n.Data)
		}

		for i, a := range n.Attr {
			if a.Key == "alt" || a.Key == "title" {
				n.Attr[i].Val = normalize(a.Val)
			}
		}
	}

	return doc, nil
}

// normalize returns text without soft hyphens and with each accent
// composed with its letter.
func normalize(text string) string {
	return norm.NFC.String(strings.ReplaceAll(text, "\u00ad", ""))
}
