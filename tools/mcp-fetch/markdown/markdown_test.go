package markdown_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/mcp-fetch/markdown"
)

func TestConvert(t *testing.T) {
	t.Parallel()

	html := `<!DOCTYPE html>
<html><head><title>Test</title></head>
<body><article><h1>Hello World</h1><p>This is a test paragraph.</p></article></body>
</html>`

	got, err := markdown.Convert([]byte(html))
	require.NoError(t, err)
	assert.Contains(t, got, "Hello World")
	assert.Contains(t, got, "test paragraph")
}

func TestConvertFragment(t *testing.T) {
	t.Parallel()

	// A bare fragment that readability cannot turn into an article still
	// converts via the whole-document fallback.
	got, err := markdown.Convert([]byte("<p>just <strong>some</strong> text</p>"))
	require.NoError(t, err)
	assert.Contains(t, got, "some")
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

			got, err := markdown.Convert([]byte("<html><body><main><article>" +
				strings.Repeat(paragraph, 3) + tc.code + paragraph +
				"</article></main><footer>Site footer</footer></body></html>"))
			require.NoError(t, err)
			assert.NotContains(t, got, "Site footer")
			assert.Contains(t, got, tc.want)
		})
	}
}
