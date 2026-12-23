// Command acasa-updater will replace the other programs during an update and
// roll back when the new version fails. It uses only the standard library and
// internal/brand.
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
		_, _ = fmt.Fprintln(stdout, "acasa-updater", brand.Version())
		return 0
	}
	_, _ = fmt.Fprintln(stderr, "usage: acasa-updater version")
	return 2
}
