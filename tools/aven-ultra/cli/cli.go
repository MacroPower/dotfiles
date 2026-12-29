package cli

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
)

// ErrUsage reports arguments that do not match the usage text.
var ErrUsage = errors.New("invalid arguments")

// StatusError ends the program with a status. The command already printed
// why it ends, or a signal ended it, so the program prints nothing more.
type StatusError int

// Error implements error.
func (e StatusError) Error() string {
	return fmt.Sprintf("the command ended with the status %d", int(e))
}

// Status returns the exit status of the program after a command returned
// err. It also reports whether the program prints err, because a
// [StatusError] and a nil error print nothing.
func Status(err error) (int, bool) {
	var status StatusError

	switch {
	case err == nil:
		return 0, false
	case errors.As(err, &status):
		return int(status), false
	default:
		return 1, true
	}
}

// Output collects what a command writes.
//
// A reader such as head can close the pipe before the command ends. A
// write to stdout or stderr then kills the program, so a command must
// save its state before the first write.
type Output struct {
	stdout io.Writer
	stderr io.Writer

	// Out and Err hold the text for stdout and for stderr.
	Out bytes.Buffer
	Err bytes.Buffer
}

// Flush writes the collected text, first to stderr and then to stdout.
func (o *Output) Flush() error {
	_, err := o.Err.WriteTo(o.stderr)
	_, outErr := o.Out.WriteTo(o.stdout)

	err = errors.Join(err, outErr)
	if err != nil {
		return fmt.Errorf("writing the output: %w", err)
	}

	return nil
}

// Printf adds one line to the text for stdout.
func (o *Output) Printf(format string, args ...any) {
	_, _ = fmt.Fprintf(&o.Out, format+"\n", args...) //nolint:errcheck // a buffer takes every write
}

// Errorf adds one line to the text for stderr.
func (o *Output) Errorf(format string, args ...any) {
	_, _ = fmt.Fprintf(&o.Err, format+"\n", args...) //nolint:errcheck // a buffer takes every write
}

// Command is one command of a [Program]. T is the value on which the
// commands of the program run.
type Command[T any] struct {
	// Setup adds the flags of the command, and it returns the function
	// that runs the command with its positional arguments.
	Setup func(fs *flag.FlagSet) func(on T, args []string) error

	Name string

	// Args names the positional arguments. An argument in brackets is
	// optional, and three periods mark one that repeats.
	Args string
	Help string

	// Detail follows the usage line of the help of the command.
	Detail string

	// Required names the flags that the command needs.
	Required []string

	// Min and Max limit the count of positional arguments. A Max of 0 does
	// not set a limit when Args names an argument.
	Min int
	Max int

	// Raw passes every argument to the command, flags included. The
	// command then only prints its help for a help flag.
	Raw bool
}

// Program is a group of commands.
type Program[T any] struct {
	// Open returns the value on which a command runs. Run calls it after
	// the check of the arguments, so the help of a command does not need
	// that value.
	Open func(out *Output) (T, error)

	// Name is the start of each command, as the caller types it.
	Name    string
	Summary string

	// Commands holds the commands in the order of the help.
	Commands []Command[T]
}

// Run runs the command that the first argument names.
func (p *Program[T]) Run(args []string, stdout, stderr io.Writer) error {
	name := ""
	if len(args) > 0 {
		name = args[0]
	}

	switch {
	case name == "":
		return fmt.Errorf("%w: name a command\n%s", ErrUsage, p.usage())
	case isHelp(name):
		return Show(stdout, p.usage())
	}

	for n := range p.Commands {
		if p.Commands[n].Name == name {
			return p.run(&p.Commands[n], args[1:], stdout, stderr)
		}
	}

	return fmt.Errorf("%w: unknown command %q\n%s", ErrUsage, name, p.usage())
}

// run runs one command with its arguments.
func (p *Program[T]) run(c *Command[T], args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet(c.Name, flag.ContinueOnError)
	act := c.Setup(fs)

	positional, err := c.parse(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return Show(stdout, p.help(c, fs))
	}

	if err != nil {
		return fmt.Errorf("%w: %w\n%s", ErrUsage, err, p.help(c, fs))
	}

	out := &Output{stdout: stdout, stderr: stderr}

	on, err := p.Open(out)
	if err != nil {
		return err
	}

	return errors.Join(act(on, positional), out.Flush())
}

// Names returns the name of each command.
func (p *Program[T]) Names() []string {
	names := make([]string, 0, len(p.Commands))
	for n := range p.Commands {
		names = append(names, p.Commands[n].Name)
	}

	return names
}

// Show prints a text and a newline.
func Show(stdout io.Writer, text string) error {
	_, err := fmt.Fprintln(stdout, text)
	if err != nil {
		return fmt.Errorf("writing to stdout: %w", err)
	}

	return nil
}

// NoFlags returns the setup of a command without flags.
func NoFlags[T any](act func(on T, args []string) error) func(*flag.FlagSet) func(T, []string) error {
	return func(*flag.FlagSet) func(T, []string) error { return act }
}

// usage returns the help of the program.
func (p *Program[T]) usage() string {
	var out strings.Builder

	fmt.Fprintf(&out, "usage: %s COMMAND\n\n%s\n\nCommands:", p.Name, p.Summary)

	for n := range p.Commands {
		fmt.Fprintf(&out, "\n  %-10s %s", p.Commands[n].Name, p.Commands[n].Help)
	}

	fmt.Fprintf(&out, "\n\nRun `%s COMMAND --help` for the flags of a command.", p.Name)

	return out.String()
}

// help returns the help of a command, whose flags fs holds.
func (p *Program[T]) help(c *Command[T], fs *flag.FlagSet) string {
	var out strings.Builder

	fmt.Fprintf(&out, "usage: %s %s", p.Name, c.Name)

	for _, name := range c.Required {
		value, _ := flag.UnquoteUsage(fs.Lookup(name))
		fmt.Fprintf(&out, " --%s %s", name, value)
	}

	flags := 0

	fs.VisitAll(func(*flag.Flag) { flags++ })

	if flags > len(c.Required) {
		out.WriteString(" [FLAGS]")
	}

	if c.Args != "" {
		out.WriteString(" " + c.Args)
	}

	fmt.Fprintf(&out, "\n\n%s", sentence(c.Help))

	if c.Detail != "" {
		out.WriteString(" " + c.Detail)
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

// isHelp reports whether an argument asks for the help.
func isHelp(arg string) bool {
	return slices.Contains([]string{"-h", "-help", "--help"}, arg)
}

// parse returns the positional arguments of the command. It also checks
// their count and the presence of the required flags.
func (c *Command[T]) parse(fs *flag.FlagSet, args []string) ([]string, error) {
	if c.Raw {
		if slices.ContainsFunc(args, isHelp) {
			return nil, flag.ErrHelp
		}

		return args, nil
	}

	args, err := Parse(fs, args)
	if err != nil {
		return nil, err
	}

	for _, name := range c.Required {
		if fs.Lookup(name).Value.String() == "" {
			return nil, fmt.Errorf("%s needs the flag --%s", c.Name, name)
		}
	}

	if len(args) < c.Min {
		return nil, fmt.Errorf("%s takes the arguments %s", c.Name, c.Args)
	}

	if most := c.Max; len(args) > most && (most > 0 || c.Args == "") {
		return nil, fmt.Errorf("unexpected argument %q", args[most])
	}

	return args, nil
}
