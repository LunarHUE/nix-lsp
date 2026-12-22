// Package nixcmd builds and runs the few Nix commands the server offers. They
// run only because the user asked for that one, never on their own.
package nixcmd

import "context"

// Command is a program with its argument list. There is never a shell.
type Command struct {
	Name string
	Args []string
	Dir  string
	// Env is added to the environment of the server.
	Env []string
}

// Runner runs a command and returns what it printed.
type Runner interface {
	Run(ctx context.Context, c Command) (stdout string, err error)
}
