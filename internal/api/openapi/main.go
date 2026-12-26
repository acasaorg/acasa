// Command openapi prints the API description that is committed as
// api/openapi.json. Run it through "make generate".
// With -breaking <old> <new>, it checks that <new> makes no breaking changes
// relative to <old>.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"

	"github.com/acasaorg/acasa/internal/api"
)

func main() {
	breaking := flag.Bool("breaking", false, "compare two OpenAPI JSON files for breaking changes: -breaking <old> <new>")
	flag.Parse()

	if *breaking {
		if flag.NArg() != 2 {
			log.Fatal("usage: openapi -breaking <old.json> <new.json>")
		}
		if err := runBreaking(flag.Arg(0), flag.Arg(1)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	description, err := api.Description(api.Register(http.NewServeMux(), api.Services{}))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s\n", description)
}
