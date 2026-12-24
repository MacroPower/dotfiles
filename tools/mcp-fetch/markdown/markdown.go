package markdown

import (
	"bytes"
	"fmt"
	"net/url"
	"strings"

	"github.com/go-shiori/dom"
	"golang.org/x/net/html"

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
// The fence of a code block names the language of the block when the pre
// or code element has a class such as language-js or lang-js.
//
// Extraction can leave out content, such as a hidden tab panel. Convert
// does not restore it, and sets the Incomplete field of the result.
func Convert(body []byte, pageURL *url.URL) (Document, error) {
	doc, err := parse(body)
	if err != nil {
		return Document{}, fmt.Errorf("parsing HTML: %w", err)
	}

	result := Document{MarkdownURL: markdownLink(doc, pageURL)}

	parser := readability.NewParser()
	// The converter reads the language of a code block from its class,
	// which readability removes by default.
	parser.KeepClasses = true

	// The extraction and lacksContent must read the same decoded tree,
	// because lacksContent compares the exact texts of the page and the
	// article. A second parse can decode the page differently.
	// ParseDocument extracts from a clone, so doc keeps its content.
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

	md, err := htmltomarkdown.ConvertString(string(body))
	if err != nil {
		return Document{}, fmt.Errorf("converting HTML to Markdown: %w", err)
	}

	result.Text = md

	return result, nil
}

// parse returns the tree of an HTML document. It detects the charset of
// body and decodes the text to UTF-8 without soft hyphens. When the
// detection does not find a charset, the tree keeps the bytes of body.
func parse(body []byte) (*html.Node, error) {
	doc, err := dom.Parse(bytes.NewReader(body))
	if err == nil {
		return doc, nil
	}

	doc, err = html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("without a detected charset: %w", err)
	}

	return doc, nil
}
