// Throwaway: spike 4. Stands in for acasad: no root, and passes each request to the worker of the person.
// The real one takes the person from the session. This one takes a header, for the test.
package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"strings"
)

func main() {
	if os.Getuid() == 0 {
		log.Fatal("never as root")
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host = "http", r.In.Header.Get("X-Test-Person")
			r.Out.URL.Path = strings.TrimPrefix(r.In.URL.Path, "/api/v1")
		},
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			person, _, _ := strings.Cut(addr, ":")
			return (&net.Dialer{}).DialContext(ctx, "unix", "/run/acasa-filed/"+person+".sock")
		}},
	}
	log.Fatal(http.ListenAndServe("127.0.0.1:8080", proxy))
}
