package sleepguard

import (
	"path"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const (
	// tailValueFlags lists the short tail flags that take a value.
	tailValueFlags = "cns"

	// grepValueFlags lists the short grep flags that take a value.
	// It leaves out -m, because [stopsAtMatch] looks for that flag.
	grepValueFlags = "ABCDdef"
)

// followPipe returns the first pipeline of prog that sends the output
// of a `tail -f` to a `grep` that stops at a match. See the package
// comment for why such a pipeline does not end.
func followPipe(prog *syntax.File) (*syntax.BinaryCmd, bool) {
	var found *syntax.BinaryCmd

	syntax.Walk(prog, func(node syntax.Node) bool {
		if found != nil {
			return false
		}

		pipe, ok := node.(*syntax.BinaryCmd)
		if !ok || !isPipe(pipe) {
			return true
		}

		stages := pipeStages(pipe)

		tail := slices.IndexFunc(stages, followsFile)
		if tail >= 0 && slices.ContainsFunc(stages[tail+1:], stopsAtMatch) {
			found = pipe
		}

		return true
	})

	return found, found != nil
}

// isPipe reports whether cmd joins its two sides with a pipe.
func isPipe(cmd *syntax.BinaryCmd) bool {
	return cmd.Op == syntax.Pipe || cmd.Op == syntax.PipeAll
}

// pipeStages returns the simple commands of a pipeline in order. It
// leaves out each stage that is a compound command, such as a loop.
func pipeStages(pipe *syntax.BinaryCmd) []*syntax.CallExpr {
	var stages []*syntax.CallExpr

	for _, side := range []*syntax.Stmt{pipe.X, pipe.Y} {
		switch cmd := side.Cmd.(type) {
		case *syntax.CallExpr:
			stages = append(stages, cmd)
		case *syntax.BinaryCmd:
			if isPipe(cmd) {
				stages = append(stages, pipeStages(cmd)...)
			}
		}
	}

	return stages
}

// followsFile reports whether call runs tail with a follow flag, either
// directly or through `timeout`. A tail with --pid does not count,
// because it ends with the process.
func followsFile(call *syntax.CallExpr) bool {
	words := literalWords(call)

	if len(words) > 0 && path.Base(words[0]) == "timeout" {
		tail := slices.IndexFunc(words, func(w string) bool { return path.Base(w) == "tail" })
		words = words[max(tail, 0):]
	}

	if len(words) == 0 || path.Base(words[0]) != "tail" {
		return false
	}

	follow := false

	for _, flag := range flags(words[1:], tailValueFlags) {
		name, _, _ := strings.Cut(flag, "=")

		switch name {
		case "--pid":
			return false
		case "-f", "-F", "--follow":
			follow = true
		}
	}

	return follow
}

// stopsAtMatch reports whether call runs the bare name `grep` with a
// flag that makes grep stop at a match. The function of Claude Code
// replaces only that name, so a grep by path does not count.
func stopsAtMatch(call *syntax.CallExpr) bool {
	words := literalWords(call)
	if len(words) == 0 || words[0] != "grep" {
		return false
	}

	return slices.ContainsFunc(flags(words[1:], grepValueFlags), func(flag string) bool {
		name, _, _ := strings.Cut(flag, "=")

		return slices.Contains([]string{"-m", "--max-count", "-q", "--quiet", "--silent"}, name)
	})
}

// flags returns the flags of args and stops at `--`. It splits a short
// cluster into its flags, so `-nq` yields `-n` and `-q`, and it leaves
// out the value of each short flag that valueFlags lists.
func flags(args []string, valueFlags string) []string {
	var found []string

	for i := 0; i < len(args); i++ {
		arg := args[i]

		switch {
		case arg == "--":
			return found
		case strings.HasPrefix(arg, "--"):
			found = append(found, arg)

			continue

		case !strings.HasPrefix(arg, "-"):
			continue
		}

		for j, letter := range arg[1:] {
			found = append(found, "-"+string(letter))

			if !strings.ContainsRune(valueFlags, letter) {
				continue
			}

			// The value is the rest of the cluster, or the next word
			// when the flag ends the cluster.
			if j == len(arg)-2 {
				i++
			}

			break
		}
	}

	return found
}

// literalWords returns the value of each word of call. Each part of a
// word that is not literal, such as a parameter expansion, becomes a
// NUL byte, so that `--pid="$pid"` remains a --pid flag.
func literalWords(call *syntax.CallExpr) []string {
	words := make([]string, 0, len(call.Args))

	for _, arg := range call.Args {
		var b strings.Builder

		writeLiteral(&b, arg.Parts)

		words = append(words, b.String())
	}

	return words
}

// writeLiteral writes the literal text of parts to b, and a NUL byte
// for each part that is not literal.
func writeLiteral(b *strings.Builder, parts []syntax.WordPart) {
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			writeLiteral(b, p.Parts)
		default:
			b.WriteByte(0)
		}
	}
}
