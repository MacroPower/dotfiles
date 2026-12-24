package markdown

import (
	"bytes"
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gogs/chardet"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

const (
	// minGuessConfidence is the smallest confidence that [guessEncoding]
	// accepts. The detector gives a confidence of 10 to every multi-byte
	// charset that can hold a text with few multi-byte characters.
	minGuessConfidence = 11

	// escapeByte starts each escape sequence of the ISO-2022 charsets.
	// These charsets write all text in ASCII bytes, so a page in one of
	// them is valid UTF-8 without a byte outside ASCII.
	escapeByte = 0x1b

	// replacementName is the canonical name of the labels that browsers
	// do not decode, such as hz-gb-2312. Its decoder returns one U+FFFD
	// for a whole page.
	replacementName = "replacement"

	// windows1252Name is the canonical name of windows-1252. It is also
	// the canonical name of ISO-8859-1.
	windows1252Name = "windows-1252"

	// userDefinedName is the canonical name of x-user-defined. Its
	// decoder maps each byte outside ASCII to a private-use character.
	userDefinedName = "x-user-defined"
)

// metaCharsetPattern matches the charset in the content attribute of a
// meta element, such as "text/html; charset=windows-1252".
var metaCharsetPattern = regexp.MustCompile(`(?i)charset\s*=\s*["']?([^\s"';]+)`)

// Decode returns the HTML document body as UTF-8 without a byte order
// mark. The contentType argument is the Content-Type header of the
// page, or "". Decode takes the charset from the first of these sources
// that names one it knows:
//
//   - A byte order mark.
//   - The charset parameter of contentType.
//   - A meta element of the page.
//
// It guesses the charset of a page that declares none. The same body
// and contentType always give the same result. Bytes that the charset
// does not define become U+FFFD.
func Decode(body []byte, contentType string) ([]byte, error) {
	enc := declaredEncoding(body, contentType)
	if enc == nil {
		enc = guessEncoding(body)
	}

	decoded, err := enc.NewDecoder().Bytes(body)
	if err != nil {
		return nil, fmt.Errorf("decoding body: %w", err)
	}

	return bytes.TrimPrefix(decoded, []byte("\ufeff")), nil
}

// declaredEncoding returns the encoding that the page declares in one of
// the sources of [Decode], or nil when the page declares none.
func declaredEncoding(body []byte, contentType string) encoding.Encoding {
	// An uncertain result can be the default of DetermineEncoding, and
	// the result does not say so.
	enc, name, certain := charset.DetermineEncoding(body, contentType)
	if certain && name != replacementName {
		return enc
	}

	// The names and the values of a declaration are ASCII, so the tree
	// of the undecoded bytes holds them.
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil
	}

	for n := range doc.Descendants() {
		if n.DataAtom != atom.Meta {
			continue
		}

		enc, name := charset.Lookup(metaCharset(n))

		switch {
		case enc == nil || name == replacementName:
			continue
		case strings.HasPrefix(name, "utf-16"):
			// The parser found the element in single-byte text, so the
			// page is not in UTF-16. Browsers read it as UTF-8.
			return unicode.UTF8
		case name == userDefinedName:
			// Browsers read a page with this meta element as
			// windows-1252.
			return charmap.Windows1252
		default:
			return enc
		}
	}

	return nil
}

// metaCharset returns the charset that the meta element n declares, or
// "".
func metaCharset(n *html.Node) string {
	if label := attr(n, "charset"); label != "" {
		return label
	}

	if !strings.EqualFold(attr(n, "http-equiv"), "content-type") {
		return ""
	}

	match := metaCharsetPattern.FindStringSubmatch(attr(n, "content"))
	if match == nil {
		return ""
	}

	return match[1]
}

// guess is one charset that fits the bytes of a page.
type guess struct {
	enc        encoding.Encoding
	name       string
	confidence int
}

// compareGuesses orders the better of two guesses first. When the
// detector has the same confidence in both, windows-1252 comes first,
// because it is the default of browsers. The name decides between the
// other charsets, because the detector returns them in random order.
func compareGuesses(a, b guess) int {
	rank := func(g guess) int {
		if g.name == windows1252Name {
			return 0
		}

		return 1
	}

	return cmp.Or(
		cmp.Compare(b.confidence, a.confidence),
		cmp.Compare(rank(a), rank(b)),
		cmp.Compare(a.name, b.name),
	)
}

// guessEncoding returns the encoding that fits the bytes of body best.
// It returns windows-1252 when no encoding reaches
// [minGuessConfidence].
func guessEncoding(body []byte) encoding.Encoding {
	// Terminal output in a UTF-8 page can hold escape sequences too, so
	// only a page that is all ASCII can be in an ISO-2022 charset.
	allASCII := !bytes.ContainsFunc(body, func(r rune) bool { return r >= utf8.RuneSelf })
	maybeISO2022 := allASCII && bytes.IndexByte(body, escapeByte) >= 0

	if utf8.Valid(body) && !maybeISO2022 {
		return unicode.UTF8
	}

	// DetectAll returns an error when it does not find a charset.
	results, err := chardet.NewHtmlDetector().DetectAll(body)
	if err != nil {
		return charmap.Windows1252
	}

	var guesses []guess

	for _, result := range results {
		enc, name := charset.Lookup(result.Charset)
		if enc != nil && name != replacementName && result.Confidence >= minGuessConfidence {
			guesses = append(guesses, guess{enc: enc, name: name, confidence: result.Confidence})
		}
	}

	if len(guesses) == 0 {
		return charmap.Windows1252
	}

	return slices.MinFunc(guesses, compareGuesses).enc
}
