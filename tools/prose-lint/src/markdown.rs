//! The markdown model that the native checks read.
//!
//! [`Markdown::new`] parses a region with pulldown-cmark, the markdown
//! parser of harper-core. It passes the options that harper-core
//! passes, and it reads front matter as [`HarperMarkdown`] does. The
//! model holds the blocks of the region and the prose of each of its
//! lines. A check reads each line as the source wrote it, with its list
//! markers, `>` marks, and emphasis marks. Each line also keeps its
//! source text, for a check that reads the markup, such as a link or a
//! code span. The model blanks the text that is not prose to spaces:
//!
//! - Each line that does not hold inline text of a paragraph, a heading,
//!   a table, or a list item. Such lines hold code blocks, HTML blocks,
//!   front matter, link reference definitions, thematic breaks, and
//!   blank lines. Only a metadata block that opens a markdown file or a
//!   commit message counts as front matter, as [`front_matter_only`]
//!   describes.
//! - The opening line of a MyST directive (`:::{note}`) and the
//!   `:name: value` option lines under it. pulldown-cmark reads them as
//!   text, but they hold the name and the options of the directive.
//! - Code spans, inline math, and inline HTML. The text of a `code`,
//!   `kbd`, `samp`, or `pre` element counts as inline HTML too.
//! - Link destinations, from the `]` that closes the text of a link to
//!   the end of the link, and each autolink.
//!
//! Blanking writes one space for each character, so each character
//! keeps its index in the region, and through the region its source
//! position. Each region starts as a new document, so a block that one
//! region leaves open does not reach the next region.

use std::borrow::Cow;
use std::ops::Range;
use std::sync::LazyLock;

use harper_core::{Span, Token, TokenKind};
use pulldown_cmark::{Event, LinkType, MetadataBlockKind, Options, Parser, Tag, TagEnd};
use regex::Regex;

use crate::region::Region;

/// The opening line of a MyST directive (`:::{note}`).
static DIRECTIVE: LazyLock<Regex> =
    LazyLock::new(|| Regex::new(r"^[ \t>]*:::+[ \t]*\{[^}]*\}").expect("the pattern is valid"));

/// The `>` marks that open a line of a blockquote, with the spaces
/// before each mark.
pub static QUOTE_MARKS: LazyLock<Regex> =
    LazyLock::new(|| Regex::new(r"^(?:[ \t]*>)+").expect("the pattern is valid"));

/// An option line under the opening line of a MyST directive
/// (`:class: tip`).
static OPTION: LazyLock<Regex> = LazyLock::new(|| {
    Regex::new(r"^[ \t>]*:[A-Za-z][A-Za-z0-9_-]*:(?:[ \t]|$)").expect("the pattern is valid")
});

/// The opening tag of a `code`, `kbd`, or `samp` element at the start of
/// a line of an HTML block.
static HTML_CODE: LazyLock<Regex> =
    LazyLock::new(|| Regex::new(r"^<(?i:code|kbd|samp)[>\s]").expect("the pattern is valid"));

/// The options that harper-core passes to pulldown-cmark.
fn options() -> Options {
    Options::all().difference(Options::ENABLE_SMART_PUNCTUATION)
}

/// Rewrites the opening line of each metadata block that is not front
/// matter, so that pulldown-cmark reads the lines as GFM does. When
/// `front_matter` is true, a metadata block that opens `text` is front
/// matter. Otherwise, as in a comment of a source file, no block is.
/// pulldown-cmark opens a metadata block at a `---` or `+++` line at the
/// start of any block, and the block runs to the next such line. In GFM,
/// such a `---` line is a thematic break, and so is `___`. Such a `+++`
/// line opens a paragraph, and so does `\++`. Each rewrite keeps the
/// length of the text, so each character keeps its index.
pub fn front_matter_only(text: &str, front_matter: bool) -> Cow<'_, str> {
    let mut text = Cow::Borrowed(text);
    loop {
        let Some((kind, start)) = Parser::new_ext(&text, options())
            .into_offset_iter()
            .find_map(|(event, range)| match event {
                Event::Start(Tag::MetadataBlock(kind)) if range.start > 0 || !front_matter => {
                    Some((kind, range.start))
                }
                _ => None,
            })
        else {
            return text;
        };
        let line = match kind {
            MetadataBlockKind::YamlStyle => "___",
            MetadataBlockKind::PlusesStyle => "\\++",
        };
        text.to_mut().replace_range(start..start + line.len(), line);
    }
}

/// Renames each `code`, `kbd`, or `samp` tag that opens a line of an
/// HTML block, such as `<code>` to `<xode>`. The parser of harper-core
/// skips the text after such a tag until a block of markdown ends, even
/// when the line also closes the element. So without the rename, it skips
/// the block under the HTML block. The rename does not change the
/// findings of the HTML block, because harper-core does not lint HTML. It
/// keeps the length of the text, so each character keeps its index.
fn rename_html_code(text: Cow<'_, str>) -> Cow<'_, str> {
    let starts: Vec<usize> = Parser::new_ext(&text, options())
        .into_offset_iter()
        .filter_map(|(event, range)| match event {
            Event::Html(html) if HTML_CODE.is_match(&html) => Some(range.start),
            _ => None,
        })
        .collect();
    if starts.is_empty() {
        return text;
    }
    let mut text = text.into_owned();
    for start in starts {
        text.replace_range(start + 1..start + 2, "x");
    }
    Cow::Owned(text)
}

/// The markdown parser of harper-core, which reads front matter as
/// [`front_matter_only`] describes and HTML blocks as
/// [`rename_html_code`] describes. It also reads the text of the term
/// of a definition list and of a definition in a tight definition
/// list, which the parser of harper-core skips, as
/// [`definition_tokens`] describes.
pub struct HarperMarkdown {
    /// Whether a metadata block that opens the text is front matter, as
    /// [`Region::front_matter`] holds.
    pub front_matter: bool,
}

impl harper_core::parsers::Parser for HarperMarkdown {
    fn parse(&self, source: &[char]) -> Vec<Token> {
        let source: String = source.iter().collect();
        let text = rename_html_code(front_matter_only(&source, self.front_matter));
        let chars: Vec<char> = text.chars().collect();
        let tokens = harper_core::parsers::Markdown::default().parse(&chars);
        let mut extra = definition_tokens(&text, &chars).into_iter().peekable();
        if extra.peek().is_none() {
            return tokens;
        }
        // The function puts each token of a term or a definition before
        // the first token of harper-core that does not start before it.
        // The tokens of harper-core keep their order.
        let mut merged = Vec::with_capacity(tokens.len() + extra.len());
        for token in tokens {
            while let Some(next) = extra.next_if(|e| e.span.start <= token.span.start) {
                merged.push(next);
            }
            merged.push(token);
        }
        let tail = extra.len();
        merged.extend(extra);
        // harper-core drops the break after the last token when the text
        // does not end with a line ending. The parser drops the break of
        // a definition that ends such a text in the same way.
        if tail > 0
            && !text.ends_with('\n')
            && merged
                .last()
                .is_some_and(|t| t.kind == TokenKind::ParagraphBreak)
        {
            merged.pop();
        }
        merged
    }
}

/// Returns the tokens of the text in `text` that the markdown parser of
/// harper-core skips. `chars` holds the characters of `text`.
///
/// The parser of harper-core reads only the text of a paragraph, a
/// heading, a list item, a table cell, a link, or emphasis.
/// pulldown-cmark does not wrap the term of a definition list or a
/// definition of a tight definition list in a paragraph. So harper-core
/// reads the text of such a term or definition only inside a link or
/// emphasis. This function reads the rest of that text as harper-core
/// reads a paragraph. It ends each such term or definition with a
/// paragraph break, as harper-core ends a paragraph.
fn definition_tokens(text: &str, chars: &[char]) -> Vec<Token> {
    // The index of the character at each byte of the text.
    let mut char_at = vec![0; text.len() + 1];
    for (i, (byte, c)) in text.char_indices().enumerate() {
        char_at[byte..byte + c.len_utf8()].fill(i);
    }
    char_at[text.len()] = chars.len();

    let mut tokens = Vec::new();
    // Whether each open tag is a term or a definition, innermost last.
    let mut open: Vec<bool> = Vec::new();
    // Whether the innermost open term or definition holds text that
    // this function read.
    let mut read = false;
    for (event, range) in Parser::new_ext(text, options()).into_offset_iter() {
        match event {
            Event::Start(tag) => {
                open.push(matches!(
                    tag,
                    Tag::DefinitionListTitle | Tag::DefinitionListDefinition
                ));
            }
            Event::End(end) => {
                open.pop();
                if matches!(
                    end,
                    TagEnd::DefinitionListTitle | TagEnd::DefinitionListDefinition
                ) && std::mem::take(&mut read)
                {
                    let end = char_at[range.start + text[range].trim_end().len()];
                    tokens.push(Token::new(Span::new(end, end), TokenKind::ParagraphBreak));
                }
            }
            Event::Text(_) if open.last() == Some(&true) => {
                let start = char_at[range.start];
                let parsed = harper_core::parsers::Parser::parse(
                    &harper_core::parsers::PlainEnglish,
                    &chars[start..char_at[range.end]],
                );
                tokens.extend(parsed.into_iter().map(|mut token| {
                    token.span.push_by(start);
                    token
                }));
                read = true;
            }
            _ => {}
        }
    }
    tokens
}

/// The kind of a block of the model.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum BlockKind {
    /// A paragraph.
    Paragraph,
    /// An ATX or setext heading, with its level from 1 to 6.
    Heading(u8),
    /// A list item.
    ListItem,
    /// A block quote.
    BlockQuote,
    /// A table.
    Table,
    /// A fenced or indented code block.
    CodeBlock,
}

/// A block of the model. Container blocks, such as a list item, come
/// before the blocks that they hold. pulldown-cmark does not wrap the
/// text of an item in a tight list, the term of a definition list, or a
/// definition in a tight definition list in a paragraph. The model adds
/// a paragraph for each run of that text. A line that opens with `:`
/// under a paragraph makes the paragraph a term and the line a
/// definition (`:::{note}` under a paragraph of prose).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Block {
    /// The kind of the block.
    pub kind: BlockKind,
    /// The indexes of the characters of the block in the region.
    pub chars: Range<usize>,
    /// The indexes of the lines of the block in [`Markdown::lines`].
    pub lines: Range<usize>,
}

/// One line of a region.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Line {
    /// The prose of the line, without its line ending. Each character
    /// that is not prose is a space.
    pub text: String,
    /// The line as the source wrote it, without its line ending.
    pub source: String,
    /// Whether the line holds inline text of a paragraph, a heading, a
    /// table, or a list item. A line that holds only a code span holds
    /// such text, though its prose is blank, and so can the opening line
    /// of a MyST directive and its option lines.
    pub prose: bool,
    /// Whether the line is the opening line of a MyST directive or one of
    /// the option lines under it. The model blanks the text of such a
    /// line, so a check that reads the prose of [`Line::source`] skips
    /// the line.
    pub directive: bool,
    /// The index in the region of the first character of the line.
    pub start: usize,
}

impl Line {
    /// Returns the index in the region of the character at the byte
    /// offset `offset` of `text`. `text` is the text of the line, or a
    /// copy of it that [`blank`] changed.
    pub fn at(&self, text: &str, offset: usize) -> usize {
        self.start + text[..offset].chars().count()
    }
}

/// The blocks and the lines of one region.
pub struct Markdown {
    /// The blocks of the region, in the order of their first character.
    pub blocks: Vec<Block>,
    /// The lines of the region, in order.
    pub lines: Vec<Line>,
}

impl Markdown {
    /// Parses the markdown text of `region`.
    pub fn new(region: &Region) -> Self {
        let text = region.text.as_str();
        let mut prose = vec![false; text.len()];
        let mut hidden: Vec<Range<usize>> = Vec::new();
        let mut blocks: Vec<(BlockKind, Range<usize>)> = Vec::new();
        // The depth of the code blocks and front matter that the parser is
        // in, whose text is not prose.
        let mut raw = 0;
        // The start of an open `code`, `kbd`, `samp`, or `pre` element,
        // and its closing tag.
        let mut element: Option<(usize, String)> = None;
        // The range of each open link, and the end of its text so far.
        let mut links: Vec<(LinkType, Range<usize>, usize)> = Vec::new();
        // Whether each open block is a list item, or a term or a
        // definition of a definition list, innermost last.
        let mut open: Vec<bool> = Vec::new();
        // The index in `blocks` of the paragraph that the model adds for
        // the text of such a block.
        let mut loose: Option<usize> = None;

        let parsed = front_matter_only(text, region.front_matter);
        for (event, range) in Parser::new_ext(&parsed, options()).into_offset_iter() {
            let inline = match &event {
                Event::Start(tag) => matches!(
                    tag,
                    Tag::Emphasis
                        | Tag::Strong
                        | Tag::Strikethrough
                        | Tag::Superscript
                        | Tag::Subscript
                        | Tag::Link { .. }
                        | Tag::Image { .. }
                ),
                Event::End(end) => matches!(
                    end,
                    TagEnd::Emphasis
                        | TagEnd::Strong
                        | TagEnd::Strikethrough
                        | TagEnd::Superscript
                        | TagEnd::Subscript
                        | TagEnd::Link
                        | TagEnd::Image
                ),
                Event::Html(_) | Event::Rule => false,
                _ => true,
            };
            if !inline {
                loose = None;
                match &event {
                    Event::Start(tag) => {
                        open.push(matches!(
                            tag,
                            Tag::Item | Tag::DefinitionListTitle | Tag::DefinitionListDefinition
                        ));
                    }
                    Event::End(_) => {
                        open.pop();
                    }
                    _ => {}
                }
            } else if let Some(i) = loose {
                blocks[i].1.end = blocks[i].1.end.max(range.end);
            } else if open.last() == Some(&true) {
                loose = Some(blocks.len());
                blocks.push((BlockKind::Paragraph, range.clone()));
            }
            if let Some(link) = links.last_mut()
                && !matches!(event, Event::End(TagEnd::Link | TagEnd::Image))
            {
                link.2 = link.2.max(range.end);
            }
            match event {
                Event::Start(tag) => {
                    let kind = match tag {
                        Tag::Paragraph => Some(BlockKind::Paragraph),
                        Tag::Heading { level, .. } => Some(BlockKind::Heading(level as u8)),
                        Tag::Item => Some(BlockKind::ListItem),
                        Tag::BlockQuote(_) => Some(BlockKind::BlockQuote),
                        Tag::Table(_) => Some(BlockKind::Table),
                        Tag::CodeBlock(_) => Some(BlockKind::CodeBlock),
                        _ => None,
                    };
                    if let Some(kind) = kind {
                        blocks.push((kind, range.clone()));
                    }
                    match tag {
                        Tag::CodeBlock(_) | Tag::MetadataBlock(_) => raw += 1,
                        Tag::Link { link_type, .. } | Tag::Image { link_type, .. } => {
                            // The text starts after `[` or `![`.
                            let open = text[range.start..].find('[').map_or(0, |i| i + 1);
                            links.push((link_type, range.clone(), range.start + open));
                        }
                        Tag::Emphasis
                        | Tag::Strong
                        | Tag::Strikethrough
                        | Tag::Superscript
                        | Tag::Subscript
                            if raw == 0 =>
                        {
                            prose[range].fill(true);
                        }
                        _ => {}
                    }
                }
                Event::End(end) => match end {
                    TagEnd::CodeBlock | TagEnd::MetadataBlock(_) => raw -= 1,
                    TagEnd::Link | TagEnd::Image => {
                        if let Some((link_type, range, text_end)) = links.pop() {
                            prose[range.clone()].fill(true);
                            if matches!(link_type, LinkType::Autolink | LinkType::Email) {
                                hidden.push(range);
                            } else {
                                hidden.push(text_end..range.end);
                            }
                        }
                    }
                    TagEnd::Emphasis
                    | TagEnd::Strong
                    | TagEnd::Strikethrough
                    | TagEnd::Superscript
                    | TagEnd::Subscript => {}
                    // An element ends with the paragraph, the heading, the
                    // cell, or the item that holds it.
                    _ => element = None,
                },
                Event::Text(_) | Event::FootnoteReference(_) | Event::TaskListMarker(_) => {
                    if raw == 0 {
                        prose[range].fill(true);
                    }
                }
                Event::SoftBreak | Event::HardBreak => {}
                Event::Code(_) | Event::InlineMath(_) | Event::DisplayMath(_) => {
                    prose[range.clone()].fill(true);
                    hidden.push(range);
                }
                Event::InlineHtml(html) => {
                    prose[range.clone()].fill(true);
                    let tag = html.to_ascii_lowercase();
                    match &element {
                        Some((start, close)) if tag.starts_with(close.as_str()) => {
                            hidden.push(*start..range.end);
                            element = None;
                        }
                        Some(_) => {}
                        None => {
                            element = ["code", "kbd", "samp", "pre"]
                                .into_iter()
                                .find(|name| {
                                    tag.strip_prefix('<')
                                        .and_then(|t| t.strip_prefix(name))
                                        .is_some_and(|t| t.starts_with(['>', ' ', '\t', '\n']))
                                })
                                .map(|name| (range.start, format!("</{name}")));
                        }
                    }
                    hidden.push(range);
                }
                Event::Html(_) | Event::Rule => {}
            }
        }

        let mut blanked = vec![false; text.len()];
        for range in hidden {
            blanked[range].fill(true);
        }

        // The index of the character at each byte of the text.
        let mut char_at = vec![0; text.len() + 1];
        let mut lines = Vec::new();
        let mut count = 0;
        // Whether the lines above this one are the opening line of a MyST
        // directive and its options.
        let mut directive = false;
        for source in text.split_inclusive('\n') {
            let offset = source.as_ptr() as usize - text.as_ptr() as usize;
            let body = source.strip_suffix('\n').unwrap_or(source);
            let body = body.strip_suffix('\r').unwrap_or(body);
            let bytes = offset..offset + body.len();
            if DIRECTIVE.is_match(body) {
                directive = true;
            } else {
                directive &= OPTION.is_match(body);
            }
            let has_prose = prose[bytes.clone()].contains(&true);
            let line_text = body
                .char_indices()
                .map(|(i, c)| {
                    if has_prose && !directive && !blanked[offset + i] {
                        c
                    } else {
                        ' '
                    }
                })
                .collect();
            lines.push(Line {
                text: line_text,
                source: body.to_string(),
                prose: has_prose,
                directive,
                start: count,
            });
            for (i, c) in source.char_indices() {
                char_at[offset + i..offset + i + c.len_utf8()].fill(count);
                count += 1;
            }
        }
        char_at[text.len()] = count;

        let line_of = |index: usize| lines.partition_point(|l| l.start <= index).max(1) - 1;
        let blocks = blocks
            .into_iter()
            .map(|(kind, range)| {
                // A list item takes the blank lines after it, which the
                // block leaves out.
                let end = range.start + text[range.clone()].trim_end().len();
                let chars = char_at[range.start]..char_at[end];
                let last = chars.end.max(chars.start + 1) - 1;
                Block {
                    kind,
                    lines: line_of(chars.start)..line_of(last) + 1,
                    chars,
                }
            })
            .collect();
        Self { blocks, lines }
    }

    /// Returns the index in [`Markdown::lines`] and the prose of each
    /// line of `block`. Each character outside the block, such as the
    /// list marker before the first line of a paragraph, is a space.
    /// pulldown-cmark counts the `>` marks that open each later line of a
    /// block in a blockquote as part of the block. Those marks are spaces
    /// too.
    pub fn block_lines<'a>(
        &'a self,
        block: &'a Block,
    ) -> impl Iterator<Item = (usize, String)> + 'a {
        block.lines.clone().map(move |i| {
            let line = &self.lines[i];
            let text: String = line
                .text
                .chars()
                .enumerate()
                .map(|(j, c)| {
                    if block.chars.contains(&(line.start + j)) {
                        c
                    } else {
                        ' '
                    }
                })
                .collect();
            if i == block.lines.start {
                (i, text)
            } else {
                (i, blank(&text, &QUOTE_MARKS))
            }
        })
    }

    /// Returns whether a block of kind `kind` holds the character at
    /// `index`.
    pub fn inside(&self, kind: BlockKind, index: usize) -> bool {
        self.blocks
            .iter()
            .any(|b| b.kind == kind && b.chars.contains(&index))
    }
}

/// Returns `text` with each match of `re` blanked to spaces, one space
/// for each character.
pub fn blank(text: &str, re: &Regex) -> String {
    re.replace_all(text, |c: &regex::Captures<'_>| {
        " ".repeat(c[0].chars().count())
    })
    .into_owned()
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Returns the prose of each line of `text`, without the spaces at
    /// its end.
    fn prose(text: &str) -> Vec<String> {
        Markdown::new(&Region::markdown(text))
            .lines
            .into_iter()
            .map(|line| line.text.trim_end().to_string())
            .collect()
    }

    #[test]
    fn lines() {
        struct Case {
            name: &'static str,
            text: &'static str,
            want: Vec<&'static str>,
        }
        let cases = [
            Case {
                name: "markers stay",
                text: "# Plan\n\n- An item.\n> A quote.\n",
                want: vec!["# Plan", "", "- An item.", "> A quote."],
            },
            Case {
                name: "fenced code",
                text: "Run it.\n\n```sh\nmake build\n```\nAfter.",
                want: vec!["Run it.", "", "", "", "", "After."],
            },
            Case {
                name: "fence in tildes in a blockquote",
                text: "> ~~~\n> make build\n\nThe job runs nightly, e.g. at noon.\n",
                want: vec!["", "", "", "The job runs nightly, e.g. at noon."],
            },
            Case {
                name: "fence marker four columns in that continues a paragraph",
                text: "Restart the pod\n    ~~~\nto clear the cache.\n",
                want: vec!["Restart the pod", "    ~~~", "to clear the cache."],
            },
            Case {
                name: "code span in three backticks opens no fence",
                text: "```x``` opens no fence here.\nThe job restarts.\n",
                want: vec!["        opens no fence here.", "The job restarts."],
            },
            Case {
                name: "unclosed fence ends with its list item",
                text: "- ```sh\n  make build\n\nThe job runs.\n",
                want: vec!["", "", "", "The job runs."],
            },
            Case {
                name: "indented code after a blank line",
                text: "Run it.\n\n    make build\n",
                want: vec!["Run it.", "", ""],
            },
            Case {
                name: "indented code after a thematic break",
                text: "Run it.\n\n***\n    make build\n",
                want: vec!["Run it.", "", "", ""],
            },
            Case {
                name: "indented code after a heading",
                text: "# Setup\n    make build\n",
                want: vec!["# Setup", ""],
            },
            Case {
                name: "indented code in a blockquote",
                text: "> Run it.\n>\n>     make build\n",
                want: vec!["> Run it.", "", ""],
            },
            Case {
                name: "indented code in a list item",
                text: "- Run it.\n\n      make build\n",
                want: vec!["- Run it.", "", ""],
            },
            Case {
                name: "paragraph of a list item",
                text: "- Run it.\n\n    Then wait.\n",
                want: vec!["- Run it.", "", "    Then wait."],
            },
            Case {
                name: "indented code after spaces and a tab",
                text: "Run it.\n\n  \tmake build\n",
                want: vec!["Run it.", "", ""],
            },
            Case {
                name: "code span that wraps",
                text: "Match on `Some(x)\n=> x` to unwrap it.\n",
                want: vec!["Match on", "      to unwrap it."],
            },
            Case {
                name: "code span that wraps onto a line with a pipe",
                text: "It may help with `x\n| y` to restart the pod.\n",
                want: vec!["It may help with", "     to restart the pod."],
            },
            Case {
                name: "run of backticks that no span closes",
                text: "A lone ` mark.\n\nThe next ` mark.\n",
                want: vec!["A lone ` mark.", "", "The next ` mark."],
            },
            Case {
                name: "HTML comment block",
                text: "Run it.\n\n<!-- a\nb -->\nAfter.\n",
                want: vec!["Run it.", "", "", "", "After."],
            },
            Case {
                name: "HTML comment that its list item ends",
                text: "- The pod holds the cache.\n\n  <!-- note\nThe pod holds the cache e.g. in memory.\n  -->\n",
                want: vec![
                    "- The pod holds the cache.",
                    "",
                    "",
                    "The pod holds the cache e.g. in memory.",
                    "  -->",
                ],
            },
            Case {
                name: "HTML comment that its blockquote ends",
                text: "> <!-- note\nThe pod holds the cache e.g. in memory.\n> -->\n",
                want: vec!["", "The pod holds the cache e.g. in memory.", "> -->"],
            },
            Case {
                name: "inline HTML",
                text: "Press <kbd>Ctrl</kbd> or <b>a</b> <!-- b --> now.\n",
                want: vec!["Press                 or    a                now."],
            },
            Case {
                name: "link destinations",
                text: "Read [the guide](https://example.com \"Guide\") or <https://example.com>.\n",
                want: vec![
                    "Read [the guide                               or                      .",
                ],
            },
            Case {
                name: "link reference definitions",
                text: "Run it.\n\n[guide]: https://example.com\n   \"The guide\"\n[api]: https://example.com 'The API'\n[guide]: https://example.org\n",
                want: vec!["Run it.", "", "", "", "", ""],
            },
            Case {
                name: "link reference definition inside a paragraph",
                text: "The pod holds the cache.\n[x]: https://example.com\nIt runs on the node.\n",
                want: vec![
                    "The pod holds the cache.",
                    "[x]: https://example.com",
                    "It runs on the node.",
                ],
            },
            Case {
                name: "front matter",
                text: "---\ntitle: Guide\n---\n\nRun it.\n",
                want: vec!["", "", "", "", "Run it."],
            },
            Case {
                name: "metadata block after the start",
                text: "Intro.\n\n---\nThe job runs.\n---\n\n+++\nThe pod stops.\n+++\n",
                want: vec![
                    "Intro.",
                    "",
                    "",
                    "The job runs.",
                    "",
                    "",
                    "+++",
                    "The pod stops.",
                    "+++",
                ],
            },
            Case {
                name: "MyST directive and its options",
                text: ":::{note}\n:class: read/write\n:name: tip\nThe pod runs.\n:::\n",
                want: vec!["", "", "", "The pod runs.", ":::"],
            },
            Case {
                name: "option line after the text of a directive",
                text: ":::{note}\nThe pod runs.\n:class: tip\n",
                want: vec!["", "The pod runs.", ":class: tip"],
            },
            Case {
                name: "CRLF line endings",
                text: "Run `make`.\r\n\r\n```\r\nx\r\n```\r\nAfter.\r\n",
                want: vec!["Run       .", "", "", "", "", "After."],
            },
        ];
        for case in cases {
            assert_eq!(prose(case.text), case.want, "{}", case.name);
        }
    }

    #[test]
    fn front_matter() {
        struct Case {
            name: &'static str,
            text: &'static str,
            front_matter: bool,
            want: &'static str,
        }
        let cases = [
            Case {
                name: "front matter",
                text: "---\ntitle: Guide\n---\n\nRun it.\n",
                front_matter: true,
                want: "---\ntitle: Guide\n---\n\nRun it.\n",
            },
            Case {
                name: "two blocks after the start",
                text: "Run it.\n\n---\nA\n---\n\n---\nB\n---\n",
                front_matter: true,
                want: "Run it.\n\n___\nA\n---\n\n___\nB\n---\n",
            },
            Case {
                name: "front matter and a block after it",
                text: "+++\nt = 1\n+++\n\n+++\nRun it.\n+++\n",
                front_matter: true,
                want: "+++\nt = 1\n+++\n\n\\++\nRun it.\n+++\n",
            },
            Case {
                name: "setext underline",
                text: "Run it.\n---\nStop it.\n---\n",
                front_matter: true,
                want: "Run it.\n---\nStop it.\n---\n",
            },
            Case {
                name: "block at the start of a comment",
                text: "+++\nRun it.\n+++\n\n---\nStop it.\n---\n",
                front_matter: false,
                want: "\\++\nRun it.\n+++\n\n___\nStop it.\n---\n",
            },
        ];
        for case in cases {
            assert_eq!(
                front_matter_only(case.text, case.front_matter),
                case.want,
                "{}",
                case.name
            );
        }
    }

    #[test]
    fn directive_lines() {
        let text = "The pod runs.\n:::{note}\n:class: tip\nThe pod stops.\n:::\n";
        let got: Vec<_> = Markdown::new(&Region::markdown(text))
            .lines
            .iter()
            .map(|line| line.directive)
            .collect();
        assert_eq!(got, [false, true, true, false, false]);
    }

    #[test]
    fn block_lines_in_a_blockquote() {
        // The `>` marks that open the second line fall inside the
        // paragraph, and the model blanks them.
        let model = Markdown::new(&Region::markdown("> > The pod runs\n> > and stops.\n"));
        let got: Vec<_> = model
            .blocks
            .iter()
            .filter(|b| b.kind == BlockKind::Paragraph)
            .flat_map(|b| model.block_lines(b))
            .map(|(_, text)| text.trim_end().to_string())
            .collect();
        assert_eq!(got, ["    The pod runs", "    and stops."]);
    }

    #[test]
    fn regions_start_fresh() {
        // A fence that one region leaves open does not reach the next
        // region.
        assert_eq!(prose("```sh\nmake build\n"), ["", ""]);
        assert_eq!(prose("The pod runs.\n"), ["The pod runs."]);
    }

    #[test]
    fn positions() {
        let region = Region::markdown("A\r\n- `x` \u{e9} b\n");
        let model = Markdown::new(&region);
        let line = &model.lines[1];
        let text = &line.text;
        let at = line.at(text, text.find('b').expect("the line holds b"));
        assert_eq!(
            region.position(at),
            crate::region::Position { line: 2, col: 9 }
        );
    }

    #[test]
    fn blocks() {
        let text = "# Plan\n\n- An item\n  > A quote.\n\n| a |\n| - |\n| b |\n\n```\nx\n```\n";
        let model = Markdown::new(&Region::markdown(text));
        let got: Vec<_> = model
            .blocks
            .iter()
            .map(|b| (b.kind, b.lines.clone()))
            .collect();
        assert_eq!(
            got,
            [
                (BlockKind::Heading(1), 0..1),
                (BlockKind::ListItem, 2..4),
                (BlockKind::Paragraph, 2..3),
                (BlockKind::BlockQuote, 3..4),
                (BlockKind::Paragraph, 3..4),
                (BlockKind::Table, 5..8),
                (BlockKind::CodeBlock, 9..12),
            ]
        );
        assert_eq!(model.blocks[0].chars, 0..6);
    }

    #[test]
    fn definitions() {
        // pulldown-cmark does not wrap the definition of a tight definition
        // list in a paragraph, so the model gives it one.
        let model = Markdown::new(&Region::markdown("Term\n: Text.\n"));
        let got: Vec<_> = model
            .blocks
            .iter()
            .map(|b| (b.kind, b.chars.clone()))
            .collect();
        assert_eq!(
            got,
            [(BlockKind::Paragraph, 0..4), (BlockKind::Paragraph, 7..12)]
        );
    }

    #[test]
    fn definition_terms() {
        // A line that opens with `:` makes the paragraph above it the term
        // of a definition list, and the model gives the term a paragraph.
        let model = Markdown::new(&Region::markdown("The hook runs.\n\n:::{note}\n"));
        let got: Vec<_> = model
            .blocks
            .iter()
            .map(|b| (b.kind, b.lines.clone()))
            .collect();
        assert_eq!(
            got,
            [(BlockKind::Paragraph, 0..1), (BlockKind::Paragraph, 2..3)]
        );
    }

    #[test]
    fn harper_html_code() {
        use harper_core::parsers::Parser as _;

        struct Case {
            name: &'static str,
            text: &'static str,
            want: Vec<&'static str>,
        }
        let cases = [
            Case {
                name: "closed element in a block",
                text: "<div>\n<code>x</code>\n</div>\n\nThe pod runs.\n",
                want: vec!["The", "pod", "runs"],
            },
            Case {
                name: "uppercase tag with an attribute",
                text: "<div>\n<KBD class=\"k\">x</KBD>\n</div>\n\nThe pod runs.\n",
                want: vec!["The", "pod", "runs"],
            },
            Case {
                name: "inline element",
                text: "Call <code>x</code> now.\n",
                want: vec!["Call", "now"],
            },
        ];
        for case in cases {
            let chars: Vec<char> = case.text.chars().collect();
            let got: Vec<String> = HarperMarkdown { front_matter: true }
                .parse(&chars)
                .into_iter()
                .filter(|t| matches!(t.kind, TokenKind::Word(_)))
                .map(|t| chars[t.span.start..t.span.end].iter().collect())
                .collect();
            assert_eq!(got, case.want, "{}", case.name);
        }
    }

    #[test]
    fn harper_definitions() {
        use harper_core::parsers::Parser as _;

        struct Case {
            name: &'static str,
            text: &'static str,
            want: Vec<&'static str>,
        }
        // `|` marks a paragraph break.
        let cases = [
            Case {
                name: "tight list",
                text: "Term\n: The pod `x` runs.\n: It *stops* now.\n",
                want: vec![
                    "Term", "|", "The", "pod", "runs", "|", "It", "stops", "now", "|",
                ],
            },
            Case {
                name: "no line ending at the end",
                text: "Term\n: The pod runs.",
                want: vec!["Term", "|", "The", "pod", "runs"],
            },
            Case {
                name: "loose list",
                text: "Term\n\n: The pod runs.\n",
                want: vec!["Term", "|", "The", "pod", "runs", "|"],
            },
            Case {
                name: "term of two lines with emphasis",
                text: "The *pod*\nruns.\n: Text.\n",
                want: vec!["The", "pod", "runs", "|", "Text", "|"],
            },
            Case {
                name: "paragraph above a MyST directive",
                text: "The pod runs.\n\n:::{note}\n",
                want: vec!["The", "pod", "runs", "|", "note", "|"],
            },
        ];
        for case in cases {
            let chars: Vec<char> = case.text.chars().collect();
            let got: Vec<String> = HarperMarkdown { front_matter: true }
                .parse(&chars)
                .into_iter()
                .filter_map(|t| match t.kind {
                    TokenKind::Word(_) => Some(chars[t.span.start..t.span.end].iter().collect()),
                    TokenKind::ParagraphBreak => Some("|".to_string()),
                    _ => None,
                })
                .collect();
            assert_eq!(got, case.want, "{}", case.name);
        }
    }
}
