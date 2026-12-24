// Command openapi prints the API description that is committed as
// api/openapi.json. Run it through "make generate".
package main

import (
	"fmt"
	"log"
	"net/http"

	"github.com/acasaorg/acasa/internal/api"
)

func main() {
	description, err := api.Description(api.Register(http.NewServeMux(), api.Services{}))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s\n", description)
}
