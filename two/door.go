// Throwaway: spike 2. The gateway's door. While the file "closed" exists, nobody gets in.
package main

import (
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
)

func main() {
	target, _ := url.Parse("http://127.0.0.1:2283")
	proxy := httputil.NewSingleHostReverseProxy(target)
	log.Fatal(http.ListenAndServe("127.0.0.1:8080", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(os.Args[1]); err == nil {
			w.Header().Set("Retry-After", "10")
			http.Error(w, "Updating, back in a moment", http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	})))
}
