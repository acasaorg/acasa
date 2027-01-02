// Command visitor is a second device in a network of Tailscale or Headscale, for
// tests in a virtual machine. It is never part of a release. curl goes through it
// with --proxytunnel --proxy http://<listen>.
package main

import (
	"errors"
	"flag"
	"io"
	"log"
	"net/http"
	"time"

	"tailscale.com/tsnet"
)

func main() {
	s := &tsnet.Server{}
	flag.StringVar(&s.Hostname, "name", "visitor", "name in the network")
	flag.StringVar(&s.Dir, "state", "", "folder for its key")
	flag.StringVar(&s.ControlURL, "server", "", "address of the Headscale server")
	flag.StringVar(&s.AuthKey, "key", "", "lets it into the network")
	listen := flag.String("listen", "127.0.0.1:9101", "address of the proxy")
	flag.Parse()
	if err := s.Start(); err != nil {
		log.Fatal(err)
	}
	proxy := &http.Server{Addr: *listen, Handler: tunnel(s), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(errors.Join(proxy.ListenAndServe(), s.Close()))
}

// tunnel connects to the host that the client names, through the network.
func tunnel(s *tsnet.Server) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "only CONNECT", http.StatusMethodNotAllowed)
			return
		}
		there, err := s.Dial(r.Context(), "tcp", r.Host)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = there.Close() }()
		w.WriteHeader(http.StatusOK)
		here, rest, err := http.NewResponseController(w).Hijack()
		if err != nil {
			log.Print(err)
			return
		}
		defer func() { _ = here.Close() }()
		ended := make(chan struct{}, 2)
		go func() { _, _ = io.Copy(there, rest); ended <- struct{}{} }()
		go func() { _, _ = io.Copy(here, there); ended <- struct{}{} }()
		<-ended
	})
}
