// Command openapi prints the API description that is committed as
// api/openapi.json. Run it through "make generate".
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"

	"github.com/acasaorg/acasa/internal/api"
)

func main() {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(api.Register(http.NewServeMux())); err != nil {
		log.Fatal(err)
	}
}
