package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"unicode"
)

// Exit is a program that ended with an error.
type Exit struct {
	Program string
	Code    int    // -1 when a signal ended it
	Problem string // the end of what it wrote about its problems
}

func (e *Exit) Error() string {
	return fmt.Sprintf("%s ended with %d: %s", e.Program, e.Code, e.Problem)
}

// PipeAs is RunAs for a program that reads in and writes to out. So this program
// doesn't open a file that the other user could have prepared.
func PipeAs(ctx context.Context, name string, in io.Reader, out io.Writer, program string, args ...string) error {
	who, err := withoutRoot(name)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, program, args...) //nolint:gosec // our own program, and never a shell
	// The kernel ends it with us, so it never works on without a reader.
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: who, Pdeathsig: syscall.SIGKILL}
	return pipe(cmd, in, out)
}

// pipe runs a program with nothing in its environment.
func pipe(cmd *exec.Cmd, in io.Reader, out io.Writer) error {
	problems := &lastBytes{limit: 8 << 10}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, problems
	if cmd.Env == nil {
		cmd.Env = []string{}
	}
	if cmd.Dir == "" {
		cmd.Dir = "/"
	}
	cmd.WaitDelay = waitForChildren
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && cmd.Err == nil {
		return &Exit{Program: cmd.Path, Code: exit.ExitCode(), Problem: printable(problems.kept.String())}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", cmd.Path, err)
	}
	return nil
}

// printable keeps control characters away from the terminal and the log. What a
// program says can hold names out of a folder that somebody else prepared.
func printable(s string) string {
	return strings.TrimSpace(strings.Map(func(c rune) rune {
		if unicode.IsPrint(c) {
			return c
		}
		return ' '
	}, s))
}

// lastBytes keeps only the end, because a program can write without an end.
type lastBytes struct {
	kept  bytes.Buffer // not embedded: io.Copy would use its ReadFrom, without a limit
	limit int
}

func (b *lastBytes) Write(p []byte) (int, error) {
	n := len(p)
	if n > b.limit {
		p = p[n-b.limit:]
	}
	if over := b.kept.Len() + len(p) - b.limit; over > 0 {
		b.kept.Next(over)
	}
	_, err := b.kept.Write(p)
	return n, err
}
