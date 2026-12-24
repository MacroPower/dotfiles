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

	// minUTF8Ratio is how many multi-byte UTF-8 characters
	// [guessEncoding] requires for each byte that is not valid UTF-8
	// before it reads a text as damaged UTF-8. A larger ratio rejects a
	// mostly ASCII text, which has few such characters.
	minUTF8Ratio = 2

	// escapeByte starts each escape sequence of the ISO-2022 charsets.
	// These charsets write all text in ASCII bytes, so a page in one of
	// them is valid UTF-8 without a byte outside ASCII.
	escapeByte = 0x1b

	// pdfSignature starts each PDF file. [isBinary] checks for it because
	// the start of a PDF file might not hold a control character.
	pdfSignature = "%PDF-"

	// binaryCheckSize is how many bytes of a body [isBinary] searches for
	// control characters.
	binaryCheckSize = 512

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

var (
	// metaCharsetPattern matches the charset in the content attribute of a
	// meta element, such as "text/html; charset=windows-1252".
	metaCharsetPattern = regexp.MustCompile(`(?i)charset\s*=\s*["']?([^\s"';]+)`)

	// xmlEncodingPattern matches the encoding in the XML declaration at the
	// start of a document, such as <?xml version="1.0" encoding="koi8-r"?>.
	xmlEncodingPattern = regexp.MustCompile(`^<\?xml(?:\s[^>]*?)?\sencoding\s*=\s*["']([^"'>]+)["']`)
)

// Decode returns the HTML document body as UTF-8 without a byte order
// mark. The contentType argument is the Content-Type header of the
// page, or "". Decode takes the charset from the first of these sources
// that names one it knows:
//
//   - A byte order mark.
//   - The charset parameter of contentType.
//   - A meta element of the page.
//   - An XML declaration at the start of the page.
//
// It guesses the charset of a page that declares none. The same body
// and contentType always give the same result. Bytes that the charset
// does not define become U+FFFD.
func Decode(body []byte, contentType string) ([]byte, error) {
	enc := declaredEncoding(body, contentType)
	if enc == nil {
		enc = guessEncoding(body)
	}

	return decodeAs(enc, body)
}

// DecodeText returns body, the content of a response that is not HTML,
// as UTF-8 without a byte order mark. The contentType argument is the
// Content-Type header of the response, or "". DecodeText takes the
// charset from the first of these sources that names one it knows:
//
//   - A byte order mark.
//   - The charset parameter of contentType.
//   - An XML declaration at the start of body.
//
// It does not read meta elements, because an HTML example in a text file
// can hold one.
//
// Like [Decode], it guesses the charset of a text that declares none.
// It reads binary content without a declared charset as UTF-8, so most
// bytes outside ASCII become U+FFFD.
func DecodeText(body []byte, contentType string) ([]byte, error) {
	enc := externalEncoding(body, contentType)
	if enc == nil {
		enc = xmlEncoding(body)
	}

	switch {
	case enc != nil:
		return decodeAs(enc, body)
	case isBinary(body):
		return decodeAs(unicode.UTF8, body)
	default:
		return decodeAs(guessEncoding(body), body)
	}
}

// isBinary reports whether body starts with the signature of a PDF file,
// or holds a control character that text does not hold in its first
// [binaryCheckSize] bytes. It does not check the signatures of other
// formats, because a text can start with one, such as the BM of a bitmap.
func isBinary(body []byte) bool {
	if bytes.HasPrefix(body, []byte(pdfSignature)) {
		return true
	}

	return bytes.ContainsFunc(body[:min(len(body), binaryCheckSize)], func(r rune) bool {
		return r < ' ' && r != '\t' && r != '\n' && r != '\f' && r != '\r' && r != escapeByte
	})
}

// decodeAs decodes body with enc and removes the byte order mark.
func decodeAs(enc encoding.Encoding, body []byte) ([]byte, error) {
	decoded, err := enc.NewDecoder().Bytes(body)
	if err != nil {
		return nil, fmt.Errorf("decoding body: %w", err)
	}

	return bytes.TrimPrefix(decoded, []byte("\ufeff")), nil
}

// externalEncoding returns the encoding that a byte order mark or the
// charset parameter of contentType names, or nil when neither names one
// that browsers decode.
func externalEncoding(body []byte, contentType string) encoding.Encoding {
	// An uncertain result can come from a meta element, or it can be the
	// default of DetermineEncoding, and the result does not say so.
	enc, name, certain := charset.DetermineEncoding(body, contentType)
	if certain && name != replacementName {
		return enc
	}

	return nil
}

// declaredEncoding returns the encoding that the page declares in one of
// the sources of [Decode], or nil when the page declares none.
func declaredEncoding(body []byte, contentType string) encoding.Encoding {
	if enc := externalEncoding(body, contentType); enc != nil {
		return enc
	}

	if enc := metaEncoding(body); enc != nil {
		return enc
	}

	return xmlEncoding(body)
}

// metaEncoding returns the encoding that the first meta element of the
// page with a known charset names, or nil when no meta element names
// one. It returns nil for a page that the parser rejects.
func metaEncoding(body []byte) encoding.Encoding {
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

		if enc := labelEncoding(metaCharset(n)); enc != nil {
			return enc
		}
	}

	return nil
}

// xmlEncoding returns the encoding that an XML declaration at the start
// of body names, or nil when body does not start with a declaration that
// names a known one.
func xmlEncoding(body []byte) encoding.Encoding {
	match := xmlEncodingPattern.FindSubmatch(body)
	if match == nil {
		return nil
	}

	return labelEncoding(string(match[1]))
}

// labelEncoding returns the encoding for the charset label that a
// document declares in its own text. It returns nil for a label that
// browsers do not decode.
func labelEncoding(label string) encoding.Encoding {
	enc, name := charset.Lookup(label)

	switch {
	case enc == nil || name == replacementName:
		return nil
	case strings.HasPrefix(name, "utf-16"):
		// The label was readable as single-byte text, so the document is
		// not in UTF-16. Browsers read it as UTF-8.
		return unicode.UTF8
	case name == userDefinedName:
		// Browsers read a page with this label as windows-1252.
		return charmap.Windows1252
	default:
		return enc
	}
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

// isDamagedUTF8 reports whether body holds at least [minUTF8Ratio]
// multi-byte UTF-8 characters for each byte that is not valid UTF-8. Text
// in another charset forms such characters only by accident.
func isDamagedUTF8(body []byte) bool {
	var multiByte, invalid int

	for len(body) > 0 {
		r, size := utf8.DecodeRune(body)

		switch {
		case r == utf8.RuneError && size == 1:
			invalid++
		case size > 1:
			multiByte++
		}

		body = body[size:]
	}

	return invalid > 0 && multiByte >= minUTF8Ratio*invalid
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

	// The detector can prefer a legacy charset for a UTF-8 text with one
	// invalid byte, and that charset garbles the rest of the text.
	if isDamagedUTF8(body) {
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
