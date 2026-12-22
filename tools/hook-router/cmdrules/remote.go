package cmdrules

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// RemoteResolver returns the URL that git fetches from for the remote
// name in the repository of the absolute directory dir. It reports
// false when it cannot read a repository at dir, or when that
// repository does not have the remote.
type RemoteResolver func(ctx context.Context, dir, name string) (string, bool)

// originOption is the git clone option that names the remote. The
// short form -o means the same.
const originOption = "--origin"

// cloneValueOptions lists the long options of git clone that take a
// value.
var cloneValueOptions = []string{
	"--branch",
	"--bundle-uri",
	"--config",
	"--depth",
	"--filter",
	"--jobs",
	originOption,
	"--ref-format",
	"--reference",
	"--reference-if-able",
	"--revision",
	"--separate-git-dir",
	"--server-option",
	"--shallow-exclude",
	"--shallow-since",
	"--template",
	"--upload-pack",
}

// cloneShortValueOptions holds the letter of each short option of git
// clone that takes a value.
const cloneShortValueOptions = "bcjou"

// script is what [Engine.Check] knows at one call of a script, from
// the text of the script before that call. [Rule.ExceptLocalRemote]
// reads it to find the repository of a call and the URL of a remote.
//
// It follows the script in the order of its text. It does not tell
// which commands of the script run, so it reads `cd a || cd b` as a
// change to b.
type script struct {
	// vars holds each variable whose value the text gives. HOME starts
	// with the value of the environment.
	vars map[string]string
	// given holds each remote name whose URL the script sets. The value
	// tells whether every such URL is a local path.
	given map[string]bool
	// dir is the working directory, or "" when the text does not give
	// it.
	dir string
}

// newScript returns the [script] of a command that starts in the
// directory dir.
func newScript(dir string) *script {
	s := &script{
		vars:  map[string]string{},
		given: map[string]bool{},
	}

	if filepath.IsAbs(dir) {
		s.dir = dir
	}

	if home := os.Getenv("HOME"); home != "" {
		s.vars["HOME"] = home
	}

	return s
}

// enter records the effect of node on s and returns a function that
// [Engine.Check] calls after it visits the children of node. A
// subshell, a command substitution, a process substitution, and a
// function body keep their changes of directory and of variables to
// themselves. The function undoes those changes and keeps the remotes
// that they set.
func (s *script) enter(node syntax.Node) func() {
	switch n := node.(type) {
	case *syntax.Subshell, *syntax.CmdSubst, *syntax.ProcSubst, *syntax.FuncDecl:
		dir, vars := s.dir, maps.Clone(s.vars)

		return func() { s.dir, s.vars = dir, vars }

	case *syntax.CallExpr:
		// Assignments before a command name hold for that command
		// alone.
		if len(n.Args) == 0 {
			s.assign(n.Assigns)
		} else {
			s.run(n)
		}

	case *syntax.DeclClause:
		s.assign(n.Args)

	case *syntax.WordIter:
		delete(s.vars, n.Name.Value)
	}

	return func() {}
}

// assign records the value of each assignment. A variable whose new
// value the text does not give becomes unknown.
func (s *script) assign(assigns []*syntax.Assign) {
	for _, a := range assigns {
		// A naked word does not set a value, as in `export S` or `declare -x`.
		// Only a naked one can lack a Name.
		if a.Naked {
			continue
		}

		name := a.Name.Value

		value, ok := "", true
		if a.Value != nil {
			value, ok = s.expand(a.Value)
		}

		if !ok || a.Append || a.Index != nil || a.Array != nil {
			delete(s.vars, name)

			continue
		}

		s.vars[name] = value
	}
}

// run records the effect of a call on the working directory and on the
// remotes.
func (s *script) run(call *syntax.CallExpr) {
	name, ok := s.expand(call.Args[0])
	if !ok {
		return
	}

	switch name {
	case "cd":
		s.dir = s.cdTarget(call.Args[1:])
	case "pushd", "popd":
		s.dir = ""
	case gitCommand:
		s.runGit(call)
	}
}

// runGit records the remote URL that a git call sets.
func (s *script) runGit(call *syntax.CallExpr) {
	subcommands := []struct {
		record func([]*syntax.Word)
		args   []string
	}{
		{s.clone, []string{"clone"}},
		{s.remoteAdd, []string{"remote", "add"}},
		{s.remoteSetURL, []string{"remote", "set-url"}},
		{s.config, []string{"config"}},
	}

	for _, sub := range subcommands {
		if rest, ok := matchRule(call, Rule{Command: gitCommand, Args: sub.args}); ok {
			sub.record(rest)
		}
	}
}

// cdTarget returns the directory that `cd` with args changes to, or ""
// when the text does not give it.
func (s *script) cdTarget(args []*syntax.Word) string {
	for _, arg := range args {
		target, ok := s.expand(arg)
		if !ok || target == "-" {
			return ""
		}

		if strings.HasPrefix(target, "-") {
			continue
		}

		return joinDir(s.dir, target)
	}

	return s.vars["HOME"]
}

// clone records the remote that a git clone with the words args sets.
// git names that remote origin, or the value of -o or --origin. Its
// URL is the repository, which is the first word that is neither an
// option nor the value of one.
func (s *script) clone(args []*syntax.Word) {
	var repository *syntax.Word

	name, named := "origin", true

	for i := 0; i < len(args); i++ {
		head, whole := literalStart(args[i])

		if head == "--" && whole {
			if repository == nil && i+1 < len(args) {
				repository = args[i+1]
			}

			break
		}

		if !strings.HasPrefix(head, "-") {
			if repository == nil {
				repository = args[i]
			}

			continue
		}

		option, attached := cloneOption(head)
		if option == "" {
			continue
		}

		// An expansion right after the option, as in -o"$name", is the
		// value, so this word holds it.
		if attached == 0 && !whole {
			attached = len(head)
		}

		// The value is the next word, unless this word holds it.
		separate := attached == 0
		if separate {
			i++
		}

		if option != originOption || i >= len(args) {
			continue
		}

		name, named = s.expand(args[i])
		if named && !separate {
			name = name[attached:]
		}
	}

	if repository != nil && named {
		s.give(name, s.localRepository(repository))
	}
}

// cloneOption reads word, the literal start of an option word of git
// clone. It returns the option of word that takes a value, or "" when
// word has none, and it returns --origin for -o. When word holds the
// value, as in --origin=src and -osrc, the int is the length of the
// text before it. Otherwise the int is 0. git accepts the start of a
// long name for the whole name, and it accepts several short options in
// one word.
func cloneOption(word string) (string, int) {
	if strings.HasPrefix(word, "--") {
		flag, _, joined := strings.Cut(word, "=")

		i := slices.IndexFunc(cloneValueOptions, func(option string) bool {
			return strings.HasPrefix(option, flag)
		})
		if i < 0 {
			return "", 0
		}

		if joined {
			return cloneValueOptions[i], len(flag) + 1
		}

		return cloneValueOptions[i], 0
	}

	i := strings.IndexAny(word, cloneShortValueOptions)
	if i < 0 {
		return "", 0
	}

	option := "-" + word[i:i+1]
	if option == "-o" {
		option = originOption
	}

	if i+1 == len(word) {
		return option, 0
	}

	return option, i + 1
}

// localRepository reports whether the repository word of a git clone
// names a local path. When the text does not give the word, the word
// must start with a local path, or with an expansion and then a `/`,
// as in "$dir/up".
func (s *script) localRepository(word *syntax.Word) bool {
	if text, ok := s.expand(word); ok {
		return !isRemoteURL(text)
	}

	return classify(word) == wordLocalPath || pathBelowExpansion(word)
}

// pathBelowExpansion reports whether word is an expansion and then
// literal text that starts with `/`, with no `:` in any of its literal
// text.
func pathBelowExpansion(word *syntax.Word) bool {
	parts := unquoted(word.Parts)
	if len(parts) < 2 {
		return false
	}

	switch parts[0].(type) {
	case *syntax.ParamExp, *syntax.CmdSubst:
	default:
		return false
	}

	for i, part := range parts[1:] {
		text, literal := literalStart(&syntax.Word{Parts: []syntax.WordPart{part}})

		if i == 0 && !strings.HasPrefix(text, "/") {
			return false
		}

		if literal && strings.Contains(text, ":") {
			return false
		}
	}

	return true
}

// unquoted returns parts with each double-quoted part replaced by the
// parts that it holds.
func unquoted(parts []syntax.WordPart) []syntax.WordPart {
	var out []syntax.WordPart

	for _, part := range parts {
		if quoted, ok := part.(*syntax.DblQuoted); ok {
			out = append(out, unquoted(quoted.Parts)...)
			continue
		}

		out = append(out, part)
	}

	return out
}

// remoteAdd records the remote that a git remote add with the words
// args sets. The name and the URL are the first two words that are
// neither an option nor the value of one. git also reads an option that
// follows them.
func (s *script) remoteAdd(args []*syntax.Word) {
	var words []*syntax.Word

	for i := 0; i < len(args); i++ {
		head, whole := literalStart(args[i])

		switch {
		case !strings.HasPrefix(head, "-"):
			words = append(words, args[i])
		case whole && remoteAddTakesNext(head):
			i++
		}
	}

	s.giveRemote(words)
}

// remoteAddTakesNext reports whether the word after option is the value
// of an option of git remote add. -t, --track, -m, and --master take a
// value. git accepts the start of a long name for the whole name, and it
// accepts several short options in one word.
func remoteAddTakesNext(option string) bool {
	if strings.HasPrefix(option, "--") {
		return abbreviates(option, "--track", "--master")
	}

	// The letter takes the next word only when it ends the word. Text
	// that follows the letter is its value.
	i := strings.IndexAny(option, "tm")

	return i >= 0 && i == len(option)-1
}

// abbreviates reports whether the word option is the start of one of
// the long option names. The word `--` alone ends the options, so it is
// not such a start.
func abbreviates(option string, names ...string) bool {
	return len(option) > 2 && slices.ContainsFunc(names, func(name string) bool {
		return strings.HasPrefix(name, option)
	})
}

// remoteSetURL records the URL that a git remote set-url with the words
// args sets. The name and the URL are the first two words that are not
// options.
func (s *script) remoteSetURL(args []*syntax.Word) {
	s.giveRemote(slices.DeleteFunc(slices.Clone(args), func(word *syntax.Word) bool {
		head, _ := literalStart(word)
		return strings.HasPrefix(head, "-")
	}))
}

// giveRemote records the URL of a remote from words, which start with
// the name of the remote and its URL. It records nothing when words
// lacks one of them, or when the text does not give the name.
func (s *script) giveRemote(words []*syntax.Word) {
	if len(words) < 2 {
		return
	}

	if name, ok := s.expand(words[0]); ok {
		s.giveURL(name, words[1])
	}
}

// config records the URL that a git config with the words args sets.
// The call sets one when a word follows the key remote.<name>.url.
func (s *script) config(args []*syntax.Word) {
	for i := range len(args) - 1 {
		key, ok := s.expand(args[i])
		if !ok {
			continue
		}

		// git ignores the case of a section and of a variable name.
		lower := strings.ToLower(key)
		if !strings.HasPrefix(lower, "remote.") || !strings.HasSuffix(lower, ".url") {
			continue
		}

		if name := key[len("remote.") : len(key)-len(".url")]; name != "" {
			s.giveURL(name, args[i+1])
		}
	}
}

// giveURL records that the script sets the URL of the remote name to
// the word url. A URL that the text does not give is a local path only
// when the word starts with one.
func (s *script) giveURL(name string, url *syntax.Word) {
	if text, ok := s.expand(url); ok {
		s.give(name, !isRemoteURL(text))

		return
	}

	s.give(name, classify(url) == wordLocalPath)
}

// give records that the script sets a URL of the remote name, and
// whether that URL is a local path. The function keeps a URL that is
// not one on record, because the script does not tell which
// repository each URL belongs to.
func (s *script) give(name string, local bool) {
	if previous, ok := s.given[name]; ok {
		local = local && previous
	}

	s.given[name] = local
}

// localRemote reports whether a git call names a remote whose URL is a
// local path. rest holds the words of the call after [Rule.Args]. See
// [Rule.ExceptLocalRemote] for the semantics.
func (s *script) localRemote(
	ctx context.Context,
	resolve RemoteResolver,
	call *syntax.CallExpr,
	rest []*syntax.Word,
) bool {
	dir := s.callDir(call.Args[1 : len(call.Args)-len(rest)])

	// git reads an option that follows the name of a remote, so an
	// option for several remotes counts in every position.
	severalRemotes := slices.ContainsFunc(rest, func(word *syntax.Word) bool {
		text, ok := s.expand(word)
		return ok && readsSeveralRemotes(text)
	})
	if severalRemotes {
		return false
	}

	for _, word := range rest {
		// An option can hold a value that the text does not give, as in
		// --depth="$n".
		if head, _ := literalStart(word); strings.HasPrefix(head, "-") {
			continue
		}

		text, ok := s.expand(word)
		if !ok {
			return false
		}

		if strings.HasPrefix(text, "-") {
			continue
		}

		// git does not allow a `:` in the name of a remote, so the call
		// names its repository by URL. A later word is a refspec, even
		// when a remote has the same name.
		if isRemoteURL(text) {
			return false
		}

		// The script can change the URL that the repository has now, so a
		// URL that it sets to another host comes first.
		local, set := s.given[text]
		if set && !local {
			return false
		}

		if dir != "" && resolve != nil {
			if url, found := resolve(ctx, dir, text); found {
				return !isRemoteURL(url)
			}
		}

		if set {
			return true
		}
	}

	return false
}

// readsSeveralRemotes reports whether option makes a git fetch or pull
// read more than one remote, as --all, --multiple, and -m do. git
// accepts the start of a long name for the whole name, and it accepts
// several short options in one word.
func readsSeveralRemotes(option string) bool {
	if strings.HasPrefix(option, "--") {
		return abbreviates(option, "--all", "--multiple")
	}

	letters, ok := strings.CutPrefix(option, "-")
	if !ok {
		return false
	}

	// The text after a letter that takes a value is that value, as in
	// -Xhistogram.
	if i := strings.IndexAny(letters, "jorsSX"); i >= 0 {
		letters = letters[:i]
	}

	return strings.Contains(letters, "m")
}

// callDir returns the directory of the repository of a git call, or ""
// when the text does not give it. words holds the words between the
// command name and the words after [Rule.Args], so it holds the
// top-level options of git. Each -C changes the directory. With
// --git-dir, the repository does not depend on the directory, so
// callDir returns "".
func (s *script) callDir(words []*syntax.Word) string {
	dir := s.dir

	for i, word := range words {
		switch head := leadingLit(word); {
		case strings.HasPrefix(head, "--git-dir"):
			return ""
		case head == "-C" && len(word.Parts) == 1 && i+1 < len(words):
			target, ok := s.expand(words[i+1])
			if !ok {
				return ""
			}

			dir = joinDir(dir, target)
		}
	}

	return dir
}

// expand returns the value of word, and it reports whether the text of
// the script gives that value. It reads literal text, quotes, a
// leading `~`, and a plain $NAME or ${NAME} of a variable in s.vars or
// of PWD. Every other expansion, such as a command substitution, has a
// value that it cannot tell.
func (s *script) expand(word *syntax.Word) (string, bool) {
	var b strings.Builder

	if !s.writeExpanded(&b, word.Parts) {
		return "", false
	}

	value := b.String()

	if head := leadingLit(word); head == "~" || strings.HasPrefix(head, "~/") {
		home, ok := s.vars["HOME"]
		if !ok {
			return "", false
		}

		value = home + value[1:]
	}

	return value, true
}

// writeExpanded writes the value of parts to b for [script.expand], and
// it reports whether it can tell the whole value.
func (s *script) writeExpanded(b *strings.Builder, parts []syntax.WordPart) bool {
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			if !s.writeExpanded(b, p.Parts) {
				return false
			}

		case *syntax.ParamExp:
			value, ok := s.param(p)
			if !ok {
				return false
			}

			b.WriteString(value)

		default:
			return false
		}
	}

	return true
}

// param returns the value of a plain parameter expansion.
func (s *script) param(p *syntax.ParamExp) (string, bool) {
	plain := !p.Excl && !p.Length && !p.Width && p.Index == nil &&
		p.Slice == nil && p.Repl == nil && p.Names == 0 && p.Exp == nil
	if !plain {
		return "", false
	}

	if p.Param.Value == "PWD" {
		return s.dir, s.dir != ""
	}

	value, ok := s.vars[p.Param.Value]

	return value, ok
}

// joinDir returns the directory that the path target names from the
// directory dir, or "" when target is relative and dir is unknown.
func joinDir(dir, target string) string {
	switch {
	case filepath.IsAbs(target):
		return filepath.Clean(target)
	case dir == "":
		return ""
	default:
		return filepath.Join(dir, target)
	}
}
