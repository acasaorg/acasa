// Command testkey prints the base64-encoded public key used for test-signed
// app catalogues. The Makefile uses it to inject the key into test builds and
// to verify that production releases never trust it.
package main

import (
	"fmt"

	"github.com/acasaorg/acasa/internal/catalogue/testsign"
)

func main() {
	fmt.Println(testsign.Public())
}
