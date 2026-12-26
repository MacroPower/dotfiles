package pkillguard

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// ReasonPrefix opens the deny reason that [Check] returns.
const ReasonPrefix = "Self-matching pkill is denied:"

// srcMaxBytes bounds how much of the offending call is quoted back in
// the deny reason.
const srcMaxBytes = 60

var (
	// signalFlag matches an option word that names a signal, such as
	// `-9`, `-TERM`, or `-SIGKILL`. pkill reads the names in any case, and
	// it reads `-term` as a signal, not as a cluster of short options. The
	// pattern lists the names, so it does not match an option with an
	// attached value, such as `-P123`.
	signalFlag = regexp.MustCompile(`(?i)^-(\d+|(?:SIG)?(?:` +
		`HUP|INT|QUIT|ILL|TRAP|ABRT|IOT|BUS|FPE|KILL|USR1|SEGV|USR2|PIPE|` +
		`ALRM|TERM|STKFLT|CHLD|CLD|CONT|STOP|TSTP|TTIN|TTOU|URG|XCPU|XFSZ|` +
		`VTALRM|PROF|WINCH|IO|POLL|PWR|SYS|RTMIN(?:\+\d+)?|RTMAX(?:-\d+)?))$`)

	// harmless names the signals that do not end or stop the shell, by
	// name and by their Linux number. Signal 0 only tests whether a
	// process exists. Bash always ignores SIGQUIT. It survives SIGINT
	// when the command that it waits for, here pkill, does not die from
	// that signal too. The other signals do not end or stop a process by
	// default.
	harmless = map[string]bool{
		"0":     true,
		"2":     true,
		"3":     true,
		"17":    true,
		"18":    true,
		"23":    true,
		"28":    true,
		"CHLD":  true,
		"CONT":  true,
		"INT":   true,
		"QUIT":  true,
		"URG":   true,
		"WINCH": true,
	}

	// longOptions maps the long options that the guard reads, and each
	// long option that takes a value, to the short form. An option
	// without a short form maps to '?', which stands for an option with
	// a value that the guard ignores.
	longOptions = map[string]byte{
		"cgroup":           '?',
		"env":              '?',
		"euid":             'u',
		"exact":            'x',
		"full":             'f',
		"group":            'G',
		"ignore-ancestors": 'A',
		"ignore-case":      'i',
		"ns":               '?',
		"nslist":           '?',
		"older":            'O',
		"parent":           'P',
		"pgroup":           'g',
		"pid":              'p',
		"pidfile":          'F',
		"queue":            'q',
		"runstates":        'r',
		"session":          's',
		"signal":           'S',
		"terminal":         't',
		"uid":              'U',
	}
)

const (
	// valued holds the short options that take a value. 'S' stands for
	// --signal, which has no short form.
	valued = "FGOPSUgpqrstu?"

	// narrowing holds the options that select processes by something the
	// shell does not share with the target.
	narrowing = "FOPgpst"
)

// options holds what the guard reads from the arguments of one pkill
// call.
type options struct {
	pattern    string
	hasPattern bool
	full       bool
	exact      bool
	ignoreCase bool
	// spares says that an option keeps the call from ending the shell.
	spares bool
}

// guard is the state of one walk through a command.
type guard struct {
	// vars holds the value of each variable that the command has given a
	// literal value so far.
	vars map[string]string
	// cmdline is the command line of the shell that runs the command.
	cmdline string
}

// Check walks prog and returns a deny reason for the first `pkill -f`
// call whose pattern matches the command line of the shell that runs
// the command. command is the original command text.
func Check(prog *syntax.File, command string) (string, bool) {
	g := guard{vars: map[string]string{}, cmdline: shellCmdline(command)}

	var deny string

	syntax.Walk(prog, func(node syntax.Node) bool {
		// Returning false only prunes the current subtree, so this guard
		// keeps the reason of the first offending call.
		if deny != "" {
			return false
		}

		switch n := node.(type) {
		case *syntax.Assign:
			g.assign(n)
		case *syntax.WordIter:
			g.iterate(n)
		case *syntax.CallExpr:
			if g.selfMatch(n) {
				deny = reason(callSrc(command, n))
			}
		}

		return true
	})

	return deny, deny != ""
}

// shellCmdline returns the command line of the shell that runs command,
// as pkill reads it. Claude Code passes the command to eval in single
// quotes. pkill reads a newline as a space and each other control
// character as a question mark.
func shellCmdline(command string) string {
	quoted := strings.ReplaceAll(command, "'", `'"'"'`)
	visible := strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return ' '
		case unicode.IsControl(r):
			return '?'
		default:
			return r
		}
	}, quoted)

	return "/bin/bash -c eval '" + visible + "'"
}

// assign records the value of a plain assignment. An assignment whose
// value the guard cannot read makes the variable unknown.
func (g guard) assign(a *syntax.Assign) {
	if a.Name == nil || a.Naked {
		return
	}

	delete(g.vars, a.Name.Value)

	if a.Append || a.Index != nil || a.Array != nil || a.Value == nil {
		return
	}

	if value, ok := g.resolve(a.Value); ok {
		g.vars[a.Name.Value] = value
	}
}

// iterate records the first readable word of the list of a `for` loop
// as the value of the loop variable.
func (g guard) iterate(iter *syntax.WordIter) {
	delete(g.vars, iter.Name.Value)

	for _, item := range iter.Items {
		if value, ok := g.resolve(item); ok {
			g.vars[iter.Name.Value] = value

			return
		}
	}
}

// selfMatch reports whether call is a `pkill -f` that ends the shell
// that runs it.
func (g guard) selfMatch(call *syntax.CallExpr) bool {
	if len(call.Args) == 0 {
		return false
	}

	name, ok := g.resolve(call.Args[0])
	if !ok || path.Base(name) != "pkill" {
		return false
	}

	opts := g.parse(call.Args[1:])
	if !opts.full || !opts.hasPattern || opts.spares {
		return false
	}

	pattern := opts.pattern
	if opts.exact {
		pattern = "^(" + pattern + ")$"
	}

	if opts.ignoreCase {
		pattern = "(?i)" + pattern
	}

	re, err := regexp.Compile(pattern)
	if err != nil {
		return false
	}

	return re.MatchString(g.cmdline)
}

// parse reads the arguments of a pkill call. Options can follow the
// pattern. When the guard cannot read an argument, it reads only the
// options in the literal text that opens the argument, such as the -P of
// `-P$pid`. Such an argument does not count as the pattern.
func (g guard) parse(args []*syntax.Word) options {
	var opts options

	operandsOnly := false

	for i := 0; i < len(args); i++ {
		arg, ok := g.resolve(args[i])
		if !ok {
			// The rest of the word holds the value of an option that takes
			// one, so the next argument is not that value.
			if prefix := literalPrefix(args[i]); !operandsOnly &&
				len(prefix) >= 2 && prefix[0] == '-' {
				opts.flags(prefix)
			}

			continue
		}

		if operandsOnly || len(arg) < 2 || arg[0] != '-' {
			if !opts.hasPattern {
				opts.pattern, opts.hasPattern = arg, true
			}

			continue
		}

		if arg == "--" {
			operandsOnly = true

			continue
		}

		if m := signalFlag.FindStringSubmatch(arg); m != nil {
			opts.signal(m[1])

			continue
		}

		option, value, inline := opts.flags(arg)
		if option == 0 {
			continue
		}

		if !inline {
			i++

			if i < len(args) {
				value, _ = g.resolve(args[i])
			}
		}

		if option == 'S' {
			opts.signal(value)
		}
	}

	return opts
}

// flags applies the option word arg, which is a long option or a
// cluster of short options. When arg ends in an option that takes a
// value, it returns that option and the value. inline says whether arg
// itself holds the value. Otherwise the value is the next argument. The
// returned option is 0 when arg does not take a value.
func (o *options) flags(arg string) (byte, string, bool) {
	if long, ok := strings.CutPrefix(arg, "--"); ok {
		name, value, inline := strings.Cut(long, "=")
		option := longOptions[name]
		o.flag(option)

		if !takesValue(option) {
			return 0, "", false
		}

		return option, value, inline
	}

	for i := 1; i < len(arg); i++ {
		o.flag(arg[i])

		if takesValue(arg[i]) {
			return arg[i], arg[i+1:], i+1 < len(arg)
		}
	}

	return 0, "", false
}

// flag applies one option by its short form.
func (o *options) flag(option byte) {
	switch {
	case option == 'f':
		o.full = true
	case option == 'x':
		o.exact = true
	case option == 'i':
		o.ignoreCase = true
	case option == 'A', strings.IndexByte(narrowing, option) >= 0:
		o.spares = true
	}
}

// signal applies the signal that the call sends, by name or number.
func (o *options) signal(name string) {
	if harmless[strings.TrimPrefix(strings.ToUpper(name), "SIG")] {
		o.spares = true
	}
}

// takesValue reports whether the option with the given short form takes
// a value.
func takesValue(option byte) bool {
	return strings.IndexByte(valued, option) >= 0
}

// resolve returns the value of word. It reports false when the word
// holds an expansion other than a plain `$NAME` or `${NAME}` of a
// variable in g.vars. An unquoted tilde at the start of word is such an
// expansion, because the guard does not know the home directory.
func (g guard) resolve(word *syntax.Word) (string, bool) {
	if !g.readable(word.Parts) || startsWithTilde(word) {
		return "", false
	}

	cfg := &expand.Config{
		Env: expand.FuncEnviron(func(name string) string { return g.vars[name] }),
	}

	value, err := expand.Literal(cfg, word)
	if err != nil {
		return "", false
	}

	return value, true
}

// startsWithTilde reports whether word starts with an unquoted tilde.
func startsWithTilde(word *syntax.Word) bool {
	return strings.HasPrefix(literalPrefix(word), "~")
}

// literalPrefix returns the unquoted text that opens word, up to the
// first quote or expansion.
func literalPrefix(word *syntax.Word) string {
	if len(word.Parts) == 0 {
		return ""
	}

	lit, ok := word.Parts[0].(*syntax.Lit)
	if !ok {
		return ""
	}

	return lit.Value
}

// readable reports whether parts hold only text and plain expansions of
// the variables in g.vars. The [expand] package panics on some of the
// other parts, and a panic of the hook blocks the call.
func (g guard) readable(parts []syntax.WordPart) bool {
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit, *syntax.SglQuoted:
		case *syntax.DblQuoted:
			if !g.readable(p.Parts) {
				return false
			}

		case *syntax.ParamExp:
			if p.Excl || p.Length || p.Width || p.Index != nil || p.Slice != nil ||
				p.Repl != nil || p.Names != 0 || p.Exp != nil || p.Param == nil {
				return false
			}

			if _, ok := g.vars[p.Param.Value]; !ok {
				return false
			}

		default:
			return false
		}
	}

	return true
}

// callSrc returns the exact source text of call from command, truncated
// to [srcMaxBytes] on a rune boundary so the deny reason remains
// readable.
func callSrc(command string, call *syntax.CallExpr) string {
	src := command[call.Pos().Offset():call.End().Offset()]
	if len(src) <= srcMaxBytes {
		return src
	}

	cut := srcMaxBytes
	for cut > 0 && !utf8.RuneStart(src[cut]) {
		cut--
	}

	return src[:cut] + "..."
}

// reason builds the deny message for the call with the source text src.
func reason(src string) string {
	return fmt.Sprintf(
		"%s %#q also signals the shell that runs this command, because the command line of that shell holds the whole command and the pattern matches it. The call then fails with a bare exit code such as 144, and no later command runs.",
		ReasonPrefix,
		src,
	) + "\n\n" +
		"Stop the process in one of these ways:\n" +
		"\n" +
		"- Save its PID when you start it, and kill that PID: `cmd & p=$!; ...; kill \"$p\"`. This way also spares the processes of other sessions.\n" +
		"- Stop a command that you started with run_in_background: true with the TaskStop tool.\n" +
		"- Add -A, so that pkill leaves out the shell and its other ancestors: `pkill -A -f <pattern>`. It still matches the processes of other sessions."
}
