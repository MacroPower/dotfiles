package review

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

var (
	// errChoice reports a value that a flag does not take.
	errChoice = errors.New("not one of")

	// errNumber reports a value that is not a positive number.
	errNumber = errors.New("not a number of 1 or more")

	// errModel reports a value of the --model flag without a known role or
	// a known model.
	errModel = errors.New("not ROLE=MODEL")

	// flagLike matches an argument that is a flag. It does not match an
	// answer such as "- drop the flag" or "-1".
	flagLike = regexp.MustCompile(`(?s)^--?[A-Za-z][\w-]*(=.*)?$`)
)

// command is one command of the program.
type command struct {
	// setup adds the flags of the command, and it returns the function
	// that runs the command with its positional arguments.
	setup func(fs *flag.FlagSet) func(r *run, args []string) error

	name string

	// args names the positional arguments. An argument in brackets is
	// optional, and three periods mark one that repeats.
	args string
	help string

	// detail follows the usage line of the help of the command.
	detail string

	// required names the flags that the command needs.
	required []string

	// min and max limit the count of positional arguments. A max of 0 does
	// not set a limit when args names an argument.
	min int
	max int
}

// usage returns the help of the program.
func usage() string {
	var out strings.Builder

	fmt.Fprintf(&out, "usage: %s COMMAND\n\n%s\n\nCommands:", program, summary)

	for _, c := range table() {
		fmt.Fprintf(&out, "\n  %-10s %s", c.name, c.help)
	}

	fmt.Fprintf(&out, "\n\nRun `%s COMMAND --help` for the flags of a command.", program)

	return out.String()
}

// usage returns the help of the command, whose flags fs holds.
func (c *command) usage(fs *flag.FlagSet) string {
	var out strings.Builder

	fmt.Fprintf(&out, "usage: %s %s", program, c.name)

	for _, name := range c.required {
		value, _ := flag.UnquoteUsage(fs.Lookup(name))
		fmt.Fprintf(&out, " --%s %s", name, value)
	}

	flags := 0

	fs.VisitAll(func(*flag.Flag) { flags++ })

	if flags > len(c.required) {
		out.WriteString(" [FLAGS]")
	}

	if c.args != "" {
		out.WriteString(" " + c.args)
	}

	fmt.Fprintf(&out, "\n\n%s", sentence(c.help))

	if c.detail != "" {
		out.WriteString(" " + c.detail)
	}

	if flags > 0 {
		out.WriteString("\n\nFlags:")
	}

	fs.VisitAll(func(f *flag.Flag) {
		value, help := flag.UnquoteUsage(f)
		if value != "" {
			value = " " + value
		}

		fmt.Fprintf(&out, "\n  --%s%s\n      %s", f.Name, value, sentence(help))
	})

	return out.String()
}

// sentence returns a text with a capital letter and a period.
func sentence(text string) string {
	return strings.ToUpper(text[:1]) + text[1:] + "."
}

// check checks the count of the positional arguments and the presence of
// the required flags.
func (c *command) check(fs *flag.FlagSet, args []string) error {
	for _, name := range c.required {
		if fs.Lookup(name).Value.String() == "" {
			return fmt.Errorf("%s needs the flag --%s", c.name, name)
		}
	}

	if len(args) < c.min {
		return fmt.Errorf("%s takes the arguments %s", c.name, c.args)
	}

	if most := c.max; len(args) > most && (most > 0 || c.args == "") {
		return fmt.Errorf("unexpected argument %q", args[most])
	}

	return nil
}

// parse parses the flags among args and returns the positional arguments.
// The flags can follow a positional argument, though [flag.FlagSet.Parse]
// stops at the first one. So parse passes one flag at a time to Parse.
//
// The answer of a user can open with a hyphen. So an argument that cannot
// be a flag is positional, and so is every argument after two hyphens.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)

	fs.Usage = func() {}

	positional := []string{}

	for len(args) > 0 {
		arg := args[0]

		if arg == "--" {
			return append(positional, args[1:]...), nil
		}

		if !flagLike.MatchString(arg) {
			positional = append(positional, arg)
			args = args[1:]

			continue
		}

		// Parse takes a flag and its value, and it reports a flag that
		// does not exist or that lacks its value.
		used := 1

		name, _, joined := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if f := fs.Lookup(name); f != nil && !joined && !isBool(f) {
			used = min(2, len(args))
		}

		err := fs.Parse(args[:used])
		if err != nil {
			return nil, err //nolint:wrapcheck // the error names the flag
		}

		args = args[used:]
	}

	return positional, nil
}

// isBool reports whether a flag stands without a value.
func isBool(f *flag.Flag) bool {
	value, ok := f.Value.(interface{ IsBoolFlag() bool })

	return ok && value.IsBoolFlag()
}

// countFlag adds a flag that takes a positive number. The returned
// value remains fallback without the flag.
func countFlag(fs *flag.FlagSet, name string, fallback int, help string) *int {
	value := fallback

	fs.Func(name, help, func(text string) error {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 {
			return errNumber
		}

		value = n

		return nil
	})

	return &value
}

// choice is a flag that takes one of several values.
type choice struct {
	value string
	from  []string
}

// String implements [flag.Value].
func (c *choice) String() string {
	return c.value
}

// Set implements [flag.Value].
func (c *choice) Set(text string) error {
	if !slices.Contains(c.from, text) {
		return fmt.Errorf("%w %s", errChoice, strings.Join(c.from, ", "))
	}

	c.value = text

	return nil
}

// choiceFlag adds a flag that takes one of several values.
func choiceFlag(fs *flag.FlagSet, name string, from []string, help string) *choice {
	c := &choice{from: from}
	fs.Var(c, name, help+", which is one of "+strings.Join(from, ", "))

	return c
}

// list is a flag that repeats.
type list []string

// String implements [flag.Value].
func (l *list) String() string {
	return strings.Join(*l, " ")
}

// Set implements [flag.Value].
func (l *list) Set(text string) error {
	*l = append(*l, text)

	return nil
}

// optionalFlag adds a flag with a text. The returned value points to nil
// without the flag, so the command can tell an empty text from no flag.
func optionalFlag(fs *flag.FlagSet, name, help string) **string {
	var value *string

	fs.Func(name, help, func(text string) error {
		value = &text

		return nil
	})

	return &value
}

// roleModels is a flag that sets the models of the roles. An empty model
// removes the model of its role.
type roleModels []roleModel

// roleModel is one value of a [roleModels] flag.
type roleModel struct {
	role  string
	model string
}

// String implements [flag.Value].
func (m *roleModels) String() string {
	return ""
}

// Set implements [flag.Value].
func (m *roleModels) Set(text string) error {
	role, model, found := strings.Cut(text, "=")
	model = strings.TrimSpace(model)

	known := append(slices.Clone(roles), roleDefault)

	if !found || !slices.Contains(known, role) || (model != "" && !slices.Contains(launch.Models, model)) {
		return fmt.Errorf(
			"%w with a role out of %s, and a model out of %s. The Agent tool takes no model id",
			errModel, strings.Join(known, ", "), strings.Join(launch.Models, ", "),
		)
	}

	*m = append(*m, roleModel{role: role, model: model})

	return nil
}

// apply sets the models of the flag in models.
func (m *roleModels) apply(models map[string]string) {
	for _, set := range *m {
		if set.model == "" {
			delete(models, set.role)
		} else {
			models[set.role] = set.model
		}
	}
}

// modelFlag adds the --model flag.
func modelFlag(fs *flag.FlagSet) *roleModels {
	var models roleModels

	fs.Var(&models, "model", "the model of the agents of one role in `ROLE=MODEL`, out of reviewer, reviser, and"+
		" default. MODEL is one of "+strings.Join(launch.Models, ", ")+". An empty MODEL removes the model of the"+
		" role. Repeat the flag to set several roles")

	return &models
}
