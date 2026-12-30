// Package cli holds the command registry and the top-level dispatcher.
package cli

import (
	"context"
	"fmt"
	"io"
	"sort"
)

// Command is one spindle subcommand.
type Command struct {
	Name    string
	Summary string
	// Hidden commands dispatch normally but are left out of Usage.
	Hidden bool
	Run    func(ctx context.Context, args []string, stdout, stderr io.Writer) int
}

var registry = map[string]Command{}

// Register adds c to the registry. It panics on an empty name, a nil Run or
// a duplicate name: those are programmer errors, and Register is meant to be
// called from init only.
func Register(c Command) {
	if c.Name == "" || c.Run == nil {
		panic("cli: Register needs a name and a Run func")
	}
	if _, dup := registry[c.Name]; dup {
		panic("cli: duplicate command " + c.Name)
	}
	registry[c.Name] = c
}

// Lookup returns the command registered under name.
func Lookup(name string) (Command, bool) {
	c, ok := registry[name]
	return c, ok
}

// Usage writes the command list to w, sorted by name, hidden commands omitted.
func Usage(w io.Writer) {
	names := make([]string, 0, len(registry))
	for name, c := range registry {
		if !c.Hidden {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	fmt.Fprintln(w, "usage: spindle <command> [args]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "commands:")
	for _, name := range names {
		fmt.Fprintf(w, "  %-12s %s\n", name, registry[name].Summary)
	}
}

// Main dispatches args (without the program name) and returns the exit code.
// No args, "help", "--help" or "-h" print usage to stdout and exit 0. A -h
// after a command name goes to that command. An unknown command
// prints usage to stderr and exits 2.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		Usage(stdout)
		return 0
	}
	c, ok := Lookup(args[0])
	if !ok {
		fmt.Fprintf(stderr, "spindle: unknown command %q\n", args[0])
		Usage(stderr)
		return 2
	}
	return c.Run(ctx, args[1:], stdout, stderr)
}
