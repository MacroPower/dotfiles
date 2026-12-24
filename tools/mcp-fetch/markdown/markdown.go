package markdown

import (
	"bytes"
	"fmt"
	"strings"

	readability "codeberg.org/readeck/go-readability/v2"
	htmltomarkdown "github.com/JohannesKaufmann/html-to-markdown/v2"
)

// Convert renders an HTML document to Markdown. It first tries
// readability extraction to isolate the main article, falling back to
// converting the whole document when extraction yields nothing usable.
//
// The fence of a code block names the language of the block when the pre
// or code element has a class such as language-js or lang-js.
func Convert(body []byte) (string, error) {
	parser := readability.NewParser()
	// The converter reads the language of a code block from its class,
	// which readability removes by default.
	parser.KeepClasses = true

	article, err := parser.Parse(bytes.NewReader(body), nil)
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
				return md, nil
			}
		}
	}

	md, err := htmltomarkdown.ConvertString(string(body))
	if err != nil {
		return "", fmt.Errorf("converting HTML to Markdown: %w", err)
	}

	return md, nil
}
