// Package nixcmd builds and runs the few commands the server offers. The Nix
// commands run only because the user asked for that one, never on their own.
// ShellCheck runs by itself, as it only reads its input.
package nixcmd

import "context"

// Command is a program with its argument list. There is never a shell.
type Command struct {
	Name string
	Args []string
	Dir  string
	// Env is added to the environment of the server.
	Env []string
	// Stdin is what the program reads. Without it the input is empty.
	Stdin string
	// Found is a second exit status that means success, for a linter that found
	// something.
	Found int
}

// Runner runs a command and returns what it printed.
type Runner interface {
	Run(ctx context.Context, c Command) (stdout string, err error)
}
