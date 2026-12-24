package markdown_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/unicode"

	"go.jacobcolvin.com/dotfiles/tools/mcp-fetch/markdown"
)

func TestDecode(t *testing.T) {
	t.Parallel()

	encode := func(enc encoding.Encoding, text string) string {
		encoded, err := enc.NewEncoder().String(text)
		require.NoError(t, err)

		return encoded
	}

	const (
		german  = "<p>pr\u00fcft</p>"
		nihongo = "<p>\u65e5\u672c\u8a9e</p>"

		// Decode does not guess windows-1251 for this text, so the cases
		// with a declaration fail when Decode ignores the declaration.
		shortRussian = "<p>\u0434\u0430</p>"
		longRussian  = "<p>\u041f\u0440\u0438\u0432\u0435\u0442, \u043c\u0438\u0440</p>"
	)

	metaLatin := `<meta charset="windows-1252">`
	xmlCyrillic := `<?xml version="1.0" encoding="windows-1251"?>`

	tcs := map[string]struct {
		body        string
		contentType string
		want        string
	}{
		"header": {
			body:        encode(charmap.Windows1251, shortRussian),
			contentType: "text/html; charset=Windows-1251",
			want:        shortRussian,
		},
		"header before the meta element": {
			body:        encode(charmap.Windows1251, metaLatin+shortRussian),
			contentType: "text/html; charset=windows-1251",
			want:        metaLatin + shortRussian,
		},
		"UTF-8 byte order mark before the header": {
			body:        "\ufeff" + metaLatin + german,
			contentType: "text/html; charset=windows-1252",
			want:        metaLatin + german,
		},
		"UTF-16 byte order mark": {
			body: encode(unicode.UTF16(unicode.LittleEndian, unicode.UseBOM), german),
			want: german,
		},
		"meta element": {
			body: encode(charmap.Windows1252, metaLatin+german),
			want: metaLatin + german,
		},
		"meta element after an unknown charset in the header": {
			body:        encode(charmap.Windows1252, metaLatin+german),
			contentType: "text/html; charset=none",
			want:        metaLatin + german,
		},
		"meta element with a pragma": {
			body: encode(charmap.Windows1251,
				`<meta http-equiv="Content-Type" content="text/html; Charset = 'windows-1251'">`+shortRussian),
			want: `<meta http-equiv="Content-Type" content="text/html; Charset = 'windows-1251'">` + shortRussian,
		},
		"meta element far from the start": {
			body: encode(charmap.Windows1251,
				"<style>"+strings.Repeat("p {}\n", 1000)+`</style><meta charset="windows-1251">`+shortRussian),
			want: "<style>" + strings.Repeat("p {}\n", 1000) + `</style><meta charset="windows-1251">` + shortRussian,
		},
		"meta element with UTF-16 in single-byte text": {
			body: `<meta charset="utf-16">` + german,
			want: `<meta charset="utf-16">` + german,
		},
		"meta element with x-user-defined": {
			body: "<meta charset=\"x-user-defined\"><p>pr\xfcft</p>",
			want: `<meta charset="x-user-defined">` + german,
		},
		"meta element after an unknown charset in another meta element": {
			body: encode(charmap.Windows1251, `<meta charset="none"><meta charset="windows-1251">`+shortRussian),
			want: `<meta charset="none"><meta charset="windows-1251">` + shortRussian,
		},
		"meta element with a charset that browsers do not decode": {
			body: `<meta charset="iso-2022-kr"><p>text</p>`,
			want: `<meta charset="iso-2022-kr"><p>text</p>`,
		},
		"meta element in a comment": {
			body: `<!-- <meta charset="windows-1251"> -->` + german,
			want: `<!-- <meta charset="windows-1251"> -->` + german,
		},
		"meta element that describes the charset": {
			body: `<meta name="description" content="charset=windows-1251">` + german,
			want: `<meta name="description" content="charset=windows-1251">` + german,
		},
		"XML declaration": {
			body: encode(charmap.Windows1251, xmlCyrillic+shortRussian),
			want: xmlCyrillic + shortRussian,
		},
		"XML declaration after an unknown charset in the header and in a meta element": {
			body:        encode(charmap.Windows1251, xmlCyrillic+`<meta charset="none">`+shortRussian),
			contentType: "text/html; charset=none",
			want:        xmlCyrillic + `<meta charset="none">` + shortRussian,
		},
		"XML declaration in a page nested too deeply for the parser": {
			body: encode(charmap.Windows1251, xmlCyrillic+strings.Repeat("<div>", 600)+shortRussian),
			want: xmlCyrillic + strings.Repeat("<div>", 600) + shortRussian,
		},
		"UTF-8 byte order mark before the XML declaration": {
			body: "\ufeff" + xmlCyrillic + german,
			want: xmlCyrillic + german,
		},
		"header before the XML declaration": {
			body:        encode(charmap.Windows1252, xmlCyrillic+german),
			contentType: "text/html; charset=windows-1252",
			want:        xmlCyrillic + german,
		},
		"meta element before the XML declaration": {
			body: encode(charmap.Windows1252, xmlCyrillic+metaLatin+german),
			want: xmlCyrillic + metaLatin + german,
		},
		"XML declaration in the middle of a page": {
			body: "<p>text</p>" + xmlCyrillic + german,
			want: "<p>text</p>" + xmlCyrillic + german,
		},
		"charset that browsers do not decode": {
			body:        "<p>text</p>",
			contentType: "text/html; charset=hz-gb-2312",
			want:        "<p>text</p>",
		},
		"bytes outside the declared charset": {
			body:        "<p>pr\xfcft</p>",
			contentType: "text/html; charset=utf-8",
			want:        "<p>pr\ufffdft</p>",
		},
		"no declaration, UTF-8 far from the start": {
			body: strings.Repeat("<p>The program checks the key.</p>", 100) + german,
			want: strings.Repeat("<p>The program checks the key.</p>", 100) + german,
		},
		"no declaration, short western text": {
			body: "<p>pr\xfcft</p>",
			want: german,
		},
		"no declaration, western text without a confident guess": {
			// The detector has a confidence of 10 in Shift_JIS, GB18030,
			// and Big5 for this page, and does not name another charset.
			body: "<html><body><p>pr\xfcft</p></body></html>",
			want: "<html><body>" + german + "</body></html>",
		},
		"no declaration, tie between charsets other than windows-1252": {
			// ISO-8859-2 and ISO-8859-8 tie for this text.
			body: "<p>\xe4\xe0 \xf3w</p>",
			want: "<p>\u00e4\u0155 \u00f3w</p>",
		},
		"no declaration, tie with windows-1252": {
			body: "<p>Se\xf1or Mu\xf1oz</p>",
			want: "<p>Se\u00f1or Mu\u00f1oz</p>",
		},
		"no declaration, Cyrillic text": {
			body: encode(charmap.Windows1251, longRussian),
			want: longRussian,
		},
		"no declaration, ISO-2022-JP": {
			body: encode(japanese.ISO2022JP, strings.Repeat(nihongo, 10)),
			want: strings.Repeat(nihongo, 10),
		},
		"no declaration, UTF-8 with escape sequences": {
			// Terminal output can hold ESC ( B, which ISO-2022-JP uses.
			body: strings.Repeat("\u65e5\u672c \x1b(B", 6),
			want: strings.Repeat("\u65e5\u672c \x1b(B", 6),
		},
		"no declaration, charset that browsers do not decode": {
			// The detector has a confidence of 100 in ISO-2022-KR.
			body: "<p>\x1b$)C\x0e12\x0f \x1b$)C \x1b$)C</p>",
			want: "<p>\x1b$)C\x0e12\x0f \x1b$)C \x1b$)C</p>",
		},
		"no declaration, long UTF-8 text with an invalid byte": {
			// The detector has a confidence of 98 in windows-1252 and of 25
			// in UTF-8 for this page.
			body: strings.Repeat("<p>It\u2019s the key of the program.</p>", 20) + "<p>\xff</p>",
			want: strings.Repeat("<p>It\u2019s the key of the program.</p>", 20) + "<p>\ufffd</p>",
		},
		"no declaration, short UTF-8 text with an invalid byte": {
			body: "<p>Fran\u00e7ois and Ren\u00e9e at the caf\u00e9 \xff</p>",
			want: "<p>Fran\u00e7ois and Ren\u00e9e at the caf\u00e9 \ufffd</p>",
		},
		"charset attribute of another element": {
			body: `<script charset="windows-1251"></script>` + german,
			want: `<script charset="windows-1251"></script>` + german,
		},
		"no declaration, nested too deeply for the parser": {
			body: strings.Repeat("<div>", 600) + german,
			want: strings.Repeat("<div>", 600) + german,
		},
		"no declaration, charset without a decoder": {
			// The detector has a confidence of 100 in UTF-32BE.
			body: "\x00\x00\x00p\x00\x00\x00r\x00\x00\x00\xfc\x00\x00\x00f\x00\x00\x00t",
			want: "\x00\x00\x00p\x00\x00\x00r\x00\x00\x00\u00fc\x00\x00\x00f\x00\x00\x00t",
		},
		"empty": {},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The detector returns charsets with the same confidence in
			// random order, so one call can pass by chance.
			for range 20 {
				got, err := markdown.Decode([]byte(tc.body), tc.contentType)
				require.NoError(t, err)
				assert.Equal(t, tc.want, string(got))
			}
		})
	}
}

func TestDecodeText(t *testing.T) {
	t.Parallel()

	metaExample := `<meta charset="windows-1251">`

	tcs := map[string]struct {
		body        string
		contentType string
		want        string
	}{
		"header": {
			body:        "\xe4\xe0",
			contentType: "text/plain; charset=windows-1251",
			want:        "\u0434\u0430",
		},
		"header with an unknown charset": {
			body:        "pr\u00fcft",
			contentType: "text/plain; charset=none",
			want:        "pr\u00fcft",
		},
		"header with a charset that browsers do not decode": {
			body:        "text",
			contentType: "text/plain; charset=hz-gb-2312",
			want:        "text",
		},
		"UTF-8 byte order mark before the header": {
			body:        "\ufeffpr\u00fcft",
			contentType: "text/plain; charset=windows-1252",
			want:        "pr\u00fcft",
		},
		"UTF-16 byte order mark": {
			body:        "\xff\xfep\x00r\x00\xfc\x00f\x00t\x00",
			contentType: "text/plain",
			want:        "pr\u00fcft",
		},
		"UTF-16 in the header without a byte order mark": {
			body:        "p\x00r\x00\xfc\x00f\x00t\x00",
			contentType: "text/plain; charset=utf-16le",
			want:        "pr\u00fcft",
		},
		"meta element in a UTF-8 text": {
			body:        "pr\u00fcft " + metaExample,
			contentType: "text/markdown",
			want:        "pr\u00fcft " + metaExample,
		},
		"meta element in a western text": {
			body:        "pr\xfcft " + metaExample,
			contentType: "text/plain",
			want:        "pr\u00fcft " + metaExample,
		},
		"no declaration, western text": {
			body:        "pr\xfcft",
			contentType: "text/plain",
			want:        "pr\u00fcft",
		},
		"no declaration, western text that starts like a bitmap": {
			body:        "BMW f\xfcr Stra\xdfe und \xdcber",
			contentType: "text/plain",
			want:        "BMW f\u00fcr Stra\u00dfe und \u00dcber",
		},
		"no content type, western text": {
			body: "pr\xfcft",
			want: "pr\u00fcft",
		},
		"no declaration, two UTF-8 characters for an invalid byte": {
			body:        "Ren\u00e9e at the caf\u00e9 \xff",
			contentType: "text/plain",
			want:        "Ren\u00e9e at the caf\u00e9 \ufffd",
		},
		"no declaration, western text with an accidental UTF-8 character": {
			// The last two bytes of the quoted word are a valid UTF-8
			// character, and the first byte is not.
			body:        "Le \xabCAF\xc9\xbb ouvre",
			contentType: "text/plain",
			want:        "Le \u00abCAF\u00c9\u00bb ouvre",
		},
		"XML declaration": {
			body:        "<?xml version=\"1.0\" encoding=\"windows-1251\"?><t>\xe4\xe0</t>",
			contentType: "application/rss+xml",
			want:        `<?xml version="1.0" encoding="windows-1251"?><t>` + "\u0434\u0430</t>",
		},
		"header before the XML declaration": {
			body:        "<?xml version=\"1.0\" encoding=\"windows-1252\"?><t>\xe4\xe0</t>",
			contentType: "application/xml; charset=windows-1251",
			want:        `<?xml version="1.0" encoding="windows-1252"?><t>` + "\u0434\u0430</t>",
		},
		"XML declaration with single quotes and no version": {
			body:        "<?xml encoding = 'windows-1251'?><t>\xe4\xe0</t>",
			contentType: "application/xml",
			want:        `<?xml encoding = 'windows-1251'?><t>` + "\u0434\u0430</t>",
		},
		"XML declaration with an unknown charset": {
			body:        "<?xml version=\"1.0\" encoding=\"none\"?><t>pr\xfcft</t>",
			contentType: "application/xml",
			want:        `<?xml version="1.0" encoding="none"?><t>` + "pr\u00fcft</t>",
		},
		"XML declaration with UTF-16 in single-byte text": {
			body:        "<?xml version=\"1.0\" encoding=\"utf-16\"?><t>pr\u00fcft</t>",
			contentType: "application/xml",
			want:        `<?xml version="1.0" encoding="utf-16"?><t>` + "pr\u00fcft</t>",
		},
		"XML declaration without an encoding": {
			body:        "<?xml version=\"1.0\"?><t encoding=\"windows-1251\">pr\u00fcft</t>",
			contentType: "application/xml",
			want:        `<?xml version="1.0"?><t encoding="windows-1251">` + "pr\u00fcft</t>",
		},
		"XML declaration in the middle of a text": {
			body:        "pr\u00fcft <?xml version=\"1.0\" encoding=\"windows-1251\"?>",
			contentType: "text/plain",
			want:        "pr\u00fcft <?xml version=\"1.0\" encoding=\"windows-1251\"?>",
		},
		"binary signature": {
			body:        "%PDF-1.7\n%\xe4\xfc",
			contentType: "application/pdf",
			want:        "%PDF-1.7\n%\ufffd\ufffd",
		},
		"binary control character": {
			body:        "\x00\x01pr\xfcft",
			contentType: "application/octet-stream",
			want:        "\x00\x01pr\ufffdft",
		},
		"empty": {contentType: "text/plain"},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := markdown.DecodeText([]byte(tc.body), tc.contentType)
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(got))
		})
	}
}
