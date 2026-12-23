// Command acasa is the command line for the person who runs the server.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/acasaorg/acasa/internal/brand"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "version" {
		_, _ = fmt.Fprintln(stdout, "acasa", brand.Version())
		return 0
	}
	_, _ = fmt.Fprintln(stderr, "usage: acasa version")
	return 2
}
