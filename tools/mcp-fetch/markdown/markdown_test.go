package markdown_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/charmap"

	"go.jacobcolvin.com/dotfiles/tools/mcp-fetch/markdown"
)

// pageURL returns the address of the page that a test converts.
func pageURL(t *testing.T) *url.URL {
	t.Helper()

	u, err := url.Parse("https://example.com/docs/guide/")
	require.NoError(t, err)

	return u
}

func TestConvert(t *testing.T) {
	t.Parallel()

	html := `<!DOCTYPE html>
<html><head><title>Test</title></head>
<body><article><h1>Hello World</h1><p>This is a test paragraph.</p></article></body>
</html>`

	got, err := markdown.Convert([]byte(html), "", pageURL(t))
	require.NoError(t, err)
	assert.Contains(t, got.Text, "Hello World")
	assert.Contains(t, got.Text, "test paragraph")
	assert.False(t, got.Incomplete)
	assert.Nil(t, got.MarkdownURL)
}

func TestConvertFragment(t *testing.T) {
	t.Parallel()

	// A bare fragment that readability cannot turn into an article still
	// converts via the whole-document fallback.
	got, err := markdown.Convert([]byte("<p>just <strong>some</strong> text</p>"), "", pageURL(t))
	require.NoError(t, err)
	assert.Contains(t, got.Text, "some")
}

func TestConvertCodeLanguage(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		code string
		want string
	}{
		"class of the code element": {
			code: `<pre><code class="language-js">const a = 1</code></pre>`,
			want: "```js\nconst a = 1\n```",
		},
		"class of the pre element": {
			code: `<pre class="lang-js"><code>const a = 1</code></pre>`,
			want: "```js\nconst a = 1\n```",
		},
		"language among other classes": {
			code: `<pre><code class="hljs language-js line-numbers">const a = 1</code></pre>`,
			want: "```js\nconst a = 1\n```",
		},
		"line break after the language": {
			code: "<pre><code class=\"language-js\n\thljs\">const a = 1</code></pre>",
			want: "```js\nconst a = 1\n```",
		},
		"class without a language": {
			code: `<pre class="highlight"><code class="hljs">const a = 1</code></pre>`,
			want: "```\nconst a = 1\n```",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// Readability selects the article because of its long
			// paragraphs, and leaves out the footer.
			paragraph := "<p>" + strings.Repeat("The program assigns a value, and prints it. ", 10) + "</p>"

			got, err := markdown.Convert([]byte("<html><body><main><article>"+
				strings.Repeat(paragraph, 3)+tc.code+paragraph+
				"</article></main><footer>Site footer</footer></body></html>"), "", pageURL(t))
			require.NoError(t, err)
			assert.NotContains(t, got.Text, "Site footer")
			assert.Contains(t, got.Text, tc.want)
		})
	}
}

func TestConvertIncomplete(t *testing.T) {
	t.Parallel()

	article := strings.Repeat("<p>"+strings.Repeat("The program assigns a value, and prints it. ", 10)+"</p>", 4)

	// Readability drops a list that holds mostly links.
	links := "<ul>" + strings.Repeat(`<li><a href="/m">A method of the client</a></li>`, 200) + "</ul>"

	tcs := map[string]struct {
		html string
		want bool
	}{
		"whole article": {
			html: "<main><article>" + article + "</article></main>",
		},
		"tab panel that the page shows": {
			html: `<main><article>` + article +
				`<div role="tabpanel"><p>Run the installer, then restart the server.</p></div></article></main>`,
		},
		"tab panel that the page hides": {
			html: `<main><article>` + article +
				`<div role="tabpanel" hidden><p>Run the installer, then restart the server.</p></div></article></main>`,
			want: true,
		},
		"tab panel chosen as the article": {
			html: `<main><section><div role="tabpanel"><table><tr><td>Zone WAF Read</td></tr></table></div></section>` +
				`<section><div role="tabpanel"><table><tbody>` +
				strings.Repeat("<tr><td>Token</td><td>The program assigns a value, and then prints it.</td></tr>", 40) +
				"</tbody></table></div></section></main>",
			want: true,
		},
		"short text dropped outside a tab panel": {
			html: "<main><article>" + article + "<p hidden>Copied to the clipboard.</p></article></main>",
		},
		"most of the main element": {
			html: "<main><article>" + article + "</article><section>" + strings.Repeat(links, 2) + "</section></main>",
			want: true,
		},
		"most of a page without a main element": {
			html: "<article>" + article + "</article><section>" + links + "</section>",
			want: true,
		},
		"links outside the main element": {
			html: "<main><article>" + article + "</article></main><section>" + links + "</section>",
		},
		"links outside the main role": {
			html: `<div role="main"><article>` + article + "</article></div><section>" + links + "</section>",
		},
		"site navigation": {
			html: "<nav>" + links + "</nav><article>" + article + "</article>",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := markdown.Convert([]byte("<html><body>"+tc.html+"</body></html>"), "", pageURL(t))
			require.NoError(t, err)
			assert.Contains(t, got.Text, "The program assigns a value")
			assert.Equal(t, tc.want, got.Incomplete)
		})
	}
}

func TestConvertEncoding(t *testing.T) {
	t.Parallel()

	// Each article holds a visible tab panel, so a single text that the
	// comparison decodes differently from the article marks the page as
	// incomplete.
	page := func(head, sentence string) string {
		return "<html><head>" + head + "</head><body><main><article>" +
			strings.Repeat("<p>"+strings.Repeat(sentence+" ", 10)+"</p>", 4) +
			`<div role="tabpanel"><p>` + sentence + "</p></div></article></main></body></html>"
	}

	const german = "Das Programm pr\u00fcft die Schl\u00fcssel, und l\u00f6scht die \u00e4lteren Eintr\u00e4ge."

	latin1, err := charmap.ISO8859_1.NewEncoder().String(page(`<meta charset="iso-8859-1">`, german))
	require.NoError(t, err)

	tcs := map[string]struct {
		html string
		want string
	}{
		"UTF-8": {
			html: page(`<meta charset="utf-8">`, german),
			want: german,
		},
		"ISO-8859-1": {
			html: latin1,
			want: german,
		},
		"soft hyphens": {
			html: page("", "The pro\u00adgram assigns a value, and prints it."),
			want: "The program assigns a value, and prints it.",
		},
		"decomposed accents": {
			html: page("", "The cafe\u0301 opens at nine, and closes at five."),
			want: "The caf\u00e9 opens at nine, and closes at five.",
		},
		"no detected charset": {
			html: page("", "1234, \xf94"),
			want: "1234, \u00f94",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := markdown.Convert([]byte(tc.html), "", pageURL(t))
			require.NoError(t, err)
			assert.Contains(t, got.Text, tc.want)
			assert.False(t, got.Incomplete)
		})
	}
}

func TestConvertCharset(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		body        string
		contentType string
		want        string
	}{
		"meta element": {
			body: "<head><meta charset=\"windows-1252\"></head><p>pr\xfcft</p>",
			want: "pr\u00fcft",
		},
		"header": {
			body:        "<p>\xe4\xe0</p>",
			contentType: "text/html; charset=windows-1251",
			want:        "\u0434\u0430",
		},
		"whole document": {
			body: "<head><meta charset=\"iso-8859-1\"></head><img src=\"/a.png\" alt=\"Eintr\xe4ge\">",
			want: "![Eintr\u00e4ge](/a.png)",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := markdown.Convert([]byte("<html>"+tc.body+"</html>"), tc.contentType, pageURL(t))
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.Text)
		})
	}
}

func TestConvertDecomposedAccents(t *testing.T) {
	t.Parallel()

	// The text comes out composed and without soft hyphens. A URL names
	// another path when it changes, so the links keep the original.
	const sentence = "<p>The guide names every place, and links <a href=\"/cafe\u0301.html\">cafe\u0301</a> too.</p>"

	tcs := map[string]struct {
		body string
		want string
	}{
		"article": {
			body: "<article>" + strings.Repeat(sentence, 10) + "</article>",
			want: "links [caf\u00e9](/cafe%CC%81.html) too.",
		},
		"whole document": {
			// The extraction does not find an article in a page without
			// text.
			body: "<a href=\"/cafe\u0301.html\">" +
				"<img src=\"/e\u0301\u00ad.png\" alt=\"e\u0301 pro\u00adgram\" title=\"e\u0301\"></a>",
			want: "[![\u00e9 program](/e%CC%81%C2%AD.png \"\u00e9\")](/cafe%CC%81.html)",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := markdown.Convert([]byte("<html><body>"+tc.body+"</body></html>"), "", pageURL(t))
			require.NoError(t, err)
			assert.Contains(t, got.Text, tc.want)
		})
	}
}

func TestConvertMarkdownURL(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		head string
		want string
	}{
		"absolute": {
			head: `<link rel="alternate" type="text/markdown" href="https://example.com/a/index.md">`,
			want: "https://example.com/a/index.md",
		},
		"relative": {
			head: `<link rel="alternate" type="text/markdown" href="index.md">`,
			want: "https://example.com/docs/guide/index.md",
		},
		"relative to the base element": {
			head: `<base href="/v2/"><link rel="alternate" type="text/markdown" href="index.md">`,
			want: "https://example.com/v2/index.md",
		},
		"relative to a base element with the directory of the page": {
			head: `<base href="./"><link rel="alternate" type="text/markdown" href="index.md">`,
			want: "https://example.com/docs/guide/index.md",
		},
		"relative to a base element with the parent directory": {
			head: `<base href="../"><link rel="alternate" type="text/markdown" href="index.md">`,
			want: "https://example.com/docs/index.md",
		},
		"invalid base element": {
			head: `<base href="http://[::1"><link rel="alternate" type="text/markdown" href="index.md">`,
			want: "https://example.com/docs/guide/index.md",
		},
		"other case and a media type parameter": {
			head: `<link rel="nofollow Alternate" type="Text/Markdown; charset=utf-8" href="index.md">`,
			want: "https://example.com/docs/guide/index.md",
		},
		"feed": {
			head: `<link rel="alternate" type="application/rss+xml" href="feed.xml">`,
		},
		"other relation": {
			head: `<link rel="prefetch" type="text/markdown" href="next.md">`,
		},
		"invalid address": {
			head: `<link rel="alternate" type="text/markdown" href="http://[::1">`,
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := markdown.Convert(
				[]byte("<html><head>"+tc.head+"</head><body><p>Text</p></body></html>"),
				"",
				pageURL(t),
			)
			require.NoError(t, err)

			if tc.want == "" {
				assert.Nil(t, got.MarkdownURL)

				return
			}

			require.NotNil(t, got.MarkdownURL)
			assert.Equal(t, tc.want, got.MarkdownURL.String())
		})
	}
}
