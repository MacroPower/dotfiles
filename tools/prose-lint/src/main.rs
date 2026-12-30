//! prose-lint lints prose with the Weir rules and the Harper built-ins
//! of `rules/`, and with the native checks of `src/checks`. It lints
//! markdown files, commit messages, and the comments of source files.
//!
//! ```text
//! prose-lint [--only RULES] [--json] <file>...  lint markdown files and source files
//! prose-lint [--only RULES] [--json] --commit   lint a commit message read from stdin
//! prose-lint --version                          print the harper-core version
//! ```
//!
//! Each finding prints as `path:line:col: [Tier] Kind::Rule: message`,
//! Required findings first and then by line. The findings of several
//! files print one file at a time, in the order of the arguments. A
//! commit message prints as the path `<stdin>`. `--json` prints each
//! finding as one line of JSON instead. `--only` takes a comma-separated
//! list of rules and runs only those rules. A bare name, such as
//! `ProseHedge`, picks the rule in each tier that holds it, and
//! `<tier>/<Name>`, such as `optional/ProseHedge`, picks the rule of one
//! tier.
//!
//! The binary exits 2 when it fails, such as on a file that it cannot
//! read. It still lints the remaining files and prints their findings.
//! Otherwise it exits 1 when it prints a finding and 0 when it does not.
//! The binary skips a missing file, a file whose extension it does not
//! know, a generated file, and a file under a skipped directory. A
//! skipped file does not change the exit status.

mod checks;
mod comments;
mod files;
mod guards;
mod markdown;
mod region;
#[cfg(test)]
mod rule_tests;
mod rules;

use std::error::Error as _;
use std::io::{self, Read};
use std::path::{Path, PathBuf};
use std::process::ExitCode;

use crate::comments::{Comments, RegionParser, Syntax};
use crate::files::Input;
use crate::markdown::HarperMarkdown;
use crate::region::{Finding, Region};
use crate::rules::{Rules, TIME_SENSITIVE, Tier};

/// An error that sets exit status 2. An error on one file does not stop
/// the lint of the remaining files.
#[derive(Debug, thiserror::Error)]
enum Error {
    #[error(
        "usage: prose-lint [--only RULES] [--json] <file>... | prose-lint [--only RULES] [--json] --commit | prose-lint --version"
    )]
    Usage,
    #[error("no rule matches {0:?}")]
    UnknownRule(String),
    #[error("reading {}", .path.display())]
    Read {
        path: PathBuf,
        #[source]
        source: io::Error,
    },
    #[error("reading the commit message from stdin")]
    Stdin(#[source] io::Error),
    #[error("finding the comments of {}", .path.display())]
    Comments {
        path: PathBuf,
        #[source]
        source: comments::Error,
    },
    #[error("building the rules")]
    Rules(#[from] rules::Error),
}

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    match run(&args) {
        Ok(Outcome::Clean) => ExitCode::SUCCESS,
        Ok(Outcome::Findings) => ExitCode::from(1),
        Ok(Outcome::Failed) => ExitCode::from(2),
        Err(err) => {
            report(&err);
            ExitCode::from(2)
        }
    }
}

/// Prints `err` and its chain of sources to stderr.
fn report(err: &Error) {
    let mut message = format!("prose-lint: {err}");
    let mut source = err.source();
    while let Some(cause) = source {
        message.push_str(&format!(": {cause}"));
        source = cause.source();
    }
    eprintln!("{message}");
}

/// The result of a command, which sets the exit status. When the files
/// of one command have different outcomes, the greatest one counts.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
enum Outcome {
    /// The command did not print a finding.
    Clean,
    /// The command printed a finding.
    Findings,
    /// The command could not lint a file, and it reported the error.
    Failed,
}

/// Runs the command of `args` and returns its outcome. When one file
/// fails to lint, the function reports the error and lints the
/// remaining files.
fn run(args: &[String]) -> Result<Outcome, Error> {
    if let [flag] = args
        && flag == "--version"
    {
        println!("{}", harper_core::core_version());
        return Ok(Outcome::Clean);
    }
    let mut only = None;
    let mut json = false;
    let mut commit = false;
    let mut files: Vec<&str> = Vec::new();
    let mut args = args.iter();
    while let Some(arg) = args.next() {
        match arg.as_str() {
            "--json" if !json => json = true,
            "--only" if only.is_none() => only = Some(args.next().ok_or(Error::Usage)?),
            "--commit" if !commit => commit = true,
            file if !file.starts_with('-') => files.push(file),
            _ => return Err(Error::Usage),
        }
    }
    // A command lints a commit message or files, and never both.
    if commit != files.is_empty() {
        return Err(Error::Usage);
    }
    let unselected = match only {
        Some(list) => unselected(list)?,
        None => Vec::new(),
    };

    if commit {
        let findings = lint_commit(&unselected)?;
        return Ok(print("<stdin>", &findings, json));
    }
    let mut outcome = Outcome::Clean;
    for file in files {
        outcome = outcome.max(match lint_file(Path::new(file), &unselected) {
            Ok(findings) => print(file, &findings, json),
            Err(err) => {
                report(&err);
                Outcome::Failed
            }
        });
    }
    Ok(outcome)
}

/// Prints the findings of the input `name`, one on each line, and
/// returns the outcome of the input.
fn print(name: &str, findings: &[Finding], json: bool) -> Outcome {
    for finding in findings {
        if json {
            println!("{}", finding.json(name));
        } else {
            println!("{}", finding.display(name));
        }
    }
    if findings.is_empty() {
        Outcome::Clean
    } else {
        Outcome::Findings
    }
}

/// Lints the commit message on stdin without the rules that
/// `unselected` names. Returns the findings in the order of the output.
fn lint_commit(unselected: &[String]) -> Result<Vec<Finding>, Error> {
    let mut text = String::new();
    io::stdin()
        .read_to_string(&mut text)
        .map_err(Error::Stdin)?;
    let mut skips = TIME_SENSITIVE.to_vec();
    skips.extend(unselected.iter().map(String::as_str));
    Ok(lint_markdown(&mut Rules::new(&skips)?, &skips, &text))
}

/// Lints the file at `path` without the rules that `unselected` names.
/// Returns the findings in the order of the output, and no finding for
/// a file that the binary skips.
///
/// Each call builds its own [`Rules`], because Harper caches the lints
/// of a sentence by its characters. With a shared lint group, a sentence
/// of code in one file can hide the findings of the same prose in the
/// next file.
fn lint_file(path: &Path, unselected: &[String]) -> Result<Vec<Finding>, Error> {
    let (mut skips, syntax): (Vec<&str>, _) = match files::classify(path) {
        _ if !path.is_file() => return Ok(Vec::new()),
        Input::Skip => return Ok(Vec::new()),
        Input::Source { syntax, skips } => (skips, Some(syntax)),
        Input::Markdown { skips } => (skips, None),
    };
    let text = std::fs::read_to_string(path).map_err(|source| Error::Read {
        path: path.to_path_buf(),
        source,
    })?;
    if files::generated(&text) {
        return Ok(Vec::new());
    }
    skips.extend(unselected.iter().map(String::as_str));

    let mut rules = Rules::new(&skips)?;
    match syntax {
        Some(syntax) => {
            lint_source(&mut rules, syntax, &skips, &text).map_err(|source| Error::Comments {
                path: path.to_path_buf(),
                source,
            })
        }
        None => Ok(lint_markdown(&mut rules, &skips, &text)),
    }
}

/// Returns each rule that the comma-separated `list` of `--only` leaves
/// out, as `<tier>/<Name>`. An entry of `list` takes the form that
/// [`rules::matches`] reads. Fails when an entry does not name any Weir
/// rule, built-in, or native check.
fn unselected(list: &str) -> Result<Vec<String>, Error> {
    let all: Vec<(&str, Tier)> = rules::names()
        .chain(checks::CHECKS.iter().map(|c| (c.name, c.tier)))
        .collect();
    let picked: Vec<&str> = list.split(',').collect();
    if let Some(entry) = picked.iter().find(|entry| {
        !all.iter()
            .any(|&(name, tier)| rules::matches(&[entry], name, tier))
    }) {
        return Err(Error::UnknownRule((*entry).to_string()));
    }
    Ok(all
        .into_iter()
        .filter(|&(name, tier)| !rules::matches(&picked, name, tier))
        .map(|(name, tier)| format!("{}/{name}", tier.dir()))
        .collect())
}

/// Lints the markdown text of a file or a commit message with the rules
/// and with each native check that `skips` does not name. Returns the
/// findings in the order of the output.
fn lint_markdown(rules: &mut Rules, skips: &[&str], text: &str) -> Vec<Finding> {
    region::order(findings(rules, skips, text))
}

/// Returns the findings of [`lint_markdown`] before [`region::order`]
/// drops each finding that the same finding of a higher tier hides.
fn findings(rules: &mut Rules, skips: &[&str], text: &str) -> Vec<Finding> {
    let region = Region::markdown(&guards::straighten(text));
    let mut findings = harper(
        rules,
        &region,
        &HarperMarkdown {
            front_matter: region.front_matter,
        },
    );
    // The native checks read the text as the file holds it, so
    // ProseTypography reports a curly apostrophe that the Weir rules
    // read as a straight one.
    findings.extend(checks::run(&Region::markdown(text), skips));
    guards::drop_label_colons(text, &mut findings);
    guards::drop_transcript_opinions(text, &mut findings);
    guards::drop_vague_conditions(&mut findings);
    findings
}

/// Lints the comments of a source file of `syntax` with the rules and
/// with each native check that reads comments, other than the rules
/// that `skips` names. Returns the findings in the order of the output.
/// The binary does not report a finding on the license header.
fn lint_source(
    rules: &mut Rules,
    syntax: &Syntax,
    skips: &[&str],
    text: &str,
) -> Result<Vec<Finding>, comments::Error> {
    let comments = Comments::new(syntax, text)?;
    let file = Region::markdown(&guards::straighten(text));
    let mut findings = harper(rules, &file, &RegionParser::new(&comments.regions));
    findings.extend(checks::run_source(
        &Region::markdown(text),
        &comments.regions,
        syntax.kind,
        skips,
    ));
    if let Some(header) = &comments.license {
        findings.retain(|f| !header.contains(&f.line));
    }
    guards::drop_region_label_colons(&comments.regions, &mut findings);
    guards::drop_vague_conditions(&mut findings);
    Ok(region::order(findings))
}

/// Returns the findings of the rules on the text of `file`, which
/// `parser` reads. A finding that lies wholly inside a code identifier,
/// such as `GONE_SECONDS` or `staying()`, does not count, because the
/// identifier names code and is not prose.
fn harper(
    rules: &mut Rules,
    file: &Region,
    parser: &impl harper_core::parsers::Parser,
) -> Vec<Finding> {
    let identifiers = guards::identifiers(&file.text);
    rules
        .lint(&file.text, parser)
        .into_iter()
        .filter(|(_, _, lint)| {
            !identifiers
                .iter()
                .any(|id| id.start <= lint.span.start && lint.span.end <= id.end)
        })
        .map(|(rule, tier, lint)| {
            let at = file.position(lint.span.start);
            Finding {
                rule: rule.to_string(),
                tier,
                kind: lint.lint_kind.to_string(),
                line: at.line,
                col: at.col,
                message: lint.message,
            }
        })
        .collect()
}
