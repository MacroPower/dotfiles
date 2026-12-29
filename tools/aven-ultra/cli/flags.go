package cli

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

// Parse parses the flags among args and returns the positional arguments.
// The flags can follow a positional argument, though [flag.FlagSet.Parse]
// stops at the first one. So Parse passes one flag at a time to that
// method.
//
// The answer of a user can open with a hyphen. So an argument that cannot
// be a flag is positional, and so is every argument after two hyphens.
func Parse(fs *flag.FlagSet, args []string) ([]string, error) {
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

		// The method takes a flag and its value, and it reports a flag that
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

// Count adds a flag that takes a positive number. The returned value
// remains fallback without the flag.
func Count(fs *flag.FlagSet, name string, fallback int, help string) *int {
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

// Selection is a flag that takes one of several values. Add one with
// [Choice].
type Selection struct {
	// Value is empty without the flag.
	Value string
	from  []string
}

// String implements [flag.Value].
func (s *Selection) String() string {
	return s.Value
}

// Set implements [flag.Value].
func (s *Selection) Set(text string) error {
	err := CheckChoice(text, s.from)
	if err != nil {
		return err
	}

	s.Value = text

	return nil
}

// CheckChoice checks that a value is one of several values.
func CheckChoice(text string, from []string) error {
	if !slices.Contains(from, text) {
		return fmt.Errorf("%w %s", errChoice, strings.Join(from, ", "))
	}

	return nil
}

// Choice adds a flag that takes one of several values.
func Choice(fs *flag.FlagSet, name string, from []string, help string) *Selection {
	s := &Selection{from: from}
	fs.Var(s, name, help+", which is one of "+strings.Join(from, ", "))

	return s
}

// List is a flag that repeats.
type List []string

// String implements [flag.Value].
func (l *List) String() string {
	return strings.Join(*l, " ")
}

// Set implements [flag.Value].
func (l *List) Set(text string) error {
	*l = append(*l, text)

	return nil
}

// Optional adds a flag with a text. The returned value points to nil
// without the flag, so the command can tell an empty text from no flag.
func Optional(fs *flag.FlagSet, name, help string) **string {
	var value *string

	fs.Func(name, help, func(text string) error {
		value = &text

		return nil
	})

	return &value
}

// Models is a flag that sets the models of the roles of a program. An
// empty model removes the model of its role. Add one with [Model].
type Models struct {
	roles []string
	set   []roleModel
}

// roleModel is one value of a [Models] flag.
type roleModel struct {
	role  string
	model string
}

// String implements [flag.Value].
func (m *Models) String() string {
	return ""
}

// Set implements [flag.Value].
func (m *Models) Set(text string) error {
	role, model, found := strings.Cut(text, "=")
	model = strings.TrimSpace(model)

	if !found || !slices.Contains(m.roles, role) || (model != "" && !slices.Contains(launch.Models, model)) {
		return fmt.Errorf(
			"%w with a role out of %s, and a model out of %s. The Agent tool takes no model id",
			errModel, strings.Join(m.roles, ", "), strings.Join(launch.Models, ", "),
		)
	}

	m.set = append(m.set, roleModel{role: role, model: model})

	return nil
}

// Apply sets the models of the flag in models.
func (m *Models) Apply(models map[string]string) {
	for _, set := range m.set {
		if set.model == "" {
			delete(models, set.role)
		} else {
			models[set.role] = set.model
		}
	}
}

// Model adds the --model flag for the given roles and for
// [launch.DefaultRole].
func Model(fs *flag.FlagSet, roles []string) *Models {
	models := Models{roles: append(slices.Clone(roles), launch.DefaultRole)}

	fs.Var(&models, "model", "the model of the agents of one role in `ROLE=MODEL`. ROLE is one of "+
		strings.Join(roles, ", ")+", or "+launch.DefaultRole+" for each role that has no model of its own. MODEL is"+
		" one of "+strings.Join(launch.Models, ", ")+". The agents of a role without a model follow the session"+
		" model. An empty MODEL removes the model of the role. Repeat the flag to set several roles")

	return &models
}
