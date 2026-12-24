// Package markdown converts an HTML document to Markdown. It first runs
// readability extraction to isolate the main article and falls back to
// converting the whole document when extraction yields nothing usable.
//
// The conversion decodes a page with the charset that the page declares,
// and guesses the charset of a page that declares none. The package also
// decodes the text of a response that is not HTML.
//
// Extraction can leave out content of a page. The result says when that
// happens, and it names the Markdown version that the page links.
package markdown
