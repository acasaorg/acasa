// Throwaway: spike 4. Can a taken-over acasad make the root program do something without proof?
//
//	stepup hostd <socket> <credentials file> <setup code>   as root
//	stepup attack <socket> <credentials file> <setup code>  as the user acasa, without root
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/descope/virtualwebauthn"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"golang.org/x/crypto/argon2"
)

const origin = "https://home.example"

// plan is a typed request. There is no "run this command".
type plan struct {
	Action   string `json:"action"` // "install", "set-password", "add-passkey"
	App      string `json:"app,omitempty"`
	Password string `json:"password,omitempty"` // the new one
	Passkey  string `json:"passkey,omitempty"`  // the browser's answer for a new passkey
}

type proof struct {
	ID       string          `json:"id"`
	Setup    string          `json:"setup,omitempty"`
	Password string          `json:"password,omitempty"`
	Passkey  json.RawMessage `json:"passkey,omitempty"`
}

type credentials struct {
	Salt, Hash []byte
	Passkeys   []webauthn.Credential
}

func (c credentials) WebAuthnID() []byte                         { return []byte("admin") }
func (c credentials) WebAuthnName() string                       { return "admin" }
func (c credentials) WebAuthnDisplayName() string                { return "admin" }
func (c credentials) WebAuthnCredentials() []webauthn.Credential { return c.Passkeys }

func hash(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, 32)
}

type pending struct {
	plan    plan
	session *webauthn.SessionData
	expires time.Time
}

type hostd struct {
	mu      sync.Mutex
	file    string
	setup   string
	creds   credentials
	pending map[string]pending
	newKey  *webauthn.SessionData
	wrong   int
	locked  time.Time
	rp      *webauthn.WebAuthn
}

func (h *hostd) save() error {
	raw, err := json.Marshal(h.creds)
	if err != nil {
		return err
	}
	if err := os.WriteFile(h.file+".new", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(h.file+".new", h.file)
}

// begin remembers the plan itself. The proof only names it, so it can't be exchanged later.
func (h *hostd) begin(p plan) (any, int) {
	if p.Action != "install" && p.Action != "set-password" && p.Action != "add-passkey" {
		return "unknown action", 400
	}
	if p.Action == "install" && p.App != "whoami" {
		return "not in the catalogue", 400
	}
	entry := pending{plan: p, expires: time.Now().Add(2 * time.Second)} // minutes in the real one
	answer := map[string]any{}
	if len(h.creds.Passkeys) > 0 {
		options, session, err := h.rp.BeginLogin(h.creds, webauthn.WithUserVerification(protocol.VerificationRequired))
		if err != nil {
			return err.Error(), 500
		}
		entry.session = session
		answer["passkey"] = options
	}
	id := rand.Text()
	h.pending[id] = entry
	answer["id"] = id
	return answer, 200
}

func (h *hostd) proven(p proof, entry pending) bool {
	switch {
	case h.creds.Hash == nil:
		ok := h.setup != "" && subtle.ConstantTimeCompare([]byte(p.Setup), []byte(h.setup)) == 1
		return ok && entry.plan.Action == "set-password"
	case p.Password != "":
		if time.Now().Before(h.locked) {
			return false
		}
		if subtle.ConstantTimeCompare(hash(p.Password, h.creds.Salt), h.creds.Hash) == 1 {
			h.wrong = 0
			return true
		}
		if h.wrong++; h.wrong >= 5 {
			h.locked = time.Now().Add(time.Minute)
		}
		return false
	case p.Passkey != nil && entry.session != nil:
		parsed, err := protocol.ParseCredentialRequestResponseBytes(p.Passkey)
		if err != nil {
			return false
		}
		_, err = h.rp.ValidateLogin(h.creds, *entry.session, parsed)
		return err == nil
	}
	return false
}

func (h *hostd) confirm(p proof) (any, int) {
	entry, ok := h.pending[p.ID]
	delete(h.pending, p.ID) // one attempt, right or wrong
	if !ok || time.Now().After(entry.expires) || !h.proven(p, entry) {
		return "refused", 403
	}
	switch entry.plan.Action {
	case "set-password":
		salt := make([]byte, 16)
		_, _ = rand.Read(salt)
		h.creds.Salt, h.creds.Hash, h.setup = salt, hash(entry.plan.Password, salt), ""
		if err := h.save(); err != nil {
			return err.Error(), 500
		}
	case "add-passkey":
		parsed, err := protocol.ParseCredentialCreationResponseBytes([]byte(entry.plan.Passkey))
		if err != nil || h.newKey == nil {
			return "bad passkey", 400
		}
		c, err := h.rp.CreateCredential(h.creds, *h.newKey, parsed)
		h.newKey = nil
		if err != nil {
			return err.Error(), 400
		}
		h.creds.Passkeys = append(h.creds.Passkeys, *c)
		if err := h.save(); err != nil {
			return err.Error(), 500
		}
	case "install":
		cmd := exec.Command("docker", "run", "-d", "--name", "acasa-"+entry.plan.App, "traefik/whoami:v1.11.0")
		if out, err := cmd.CombinedOutput(); err != nil {
			return string(out), 500
		}
	}
	log.Printf("audit: %s %s", entry.plan.Action, entry.plan.App)
	return "done", 200
}

func answer(w http.ResponseWriter, v any, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func serve(socket, file, setup string) {
	if os.Getuid() != 0 {
		log.Fatal("needs root")
	}
	rp, err := webauthn.New(&webauthn.Config{RPID: "home.example", RPDisplayName: "acasa", RPOrigins: []string{origin}})
	if err != nil {
		log.Fatal(err)
	}
	h := &hostd{file: file, setup: setup, pending: map[string]pending{}, rp: rp}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /begin", func(w http.ResponseWriter, r *http.Request) {
		var p plan
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			answer(w, err.Error(), 400)
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		v, code := h.begin(p)
		answer(w, v, code)
	})
	mux.HandleFunc("POST /new-passkey", func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		options, session, err := h.rp.BeginRegistration(h.creds)
		if err != nil {
			answer(w, err.Error(), 500)
			return
		}
		h.newKey = session
		answer(w, options, 200)
	})
	mux.HandleFunc("POST /confirm", func(w http.ResponseWriter, r *http.Request) {
		var p proof
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			answer(w, err.Error(), 400)
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		v, code := h.confirm(p)
		answer(w, v, code)
	})
	ln, err := net.Listen("unix", socket)
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(http.Serve(ln, mux))
}

// ---- the taken-over acasad ----

var wrong bool

func is(name string, got, want any) {
	if fmt.Sprint(got) == fmt.Sprint(want) {
		fmt.Printf("ok    %s: %v\n", name, got)
		return
	}
	fmt.Printf("WRONG %s: got %v, want %v\n", name, got, want)
	wrong = true
}

func attack(socket, file, setup string) {
	client := http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	post := func(path string, v any) (int, []byte) {
		raw, _ := json.Marshal(v)
		r, err := client.Post("http://hostd"+path, "application/json", bytes.NewReader(raw))
		if err != nil {
			log.Fatal(err)
		}
		defer r.Body.Close()
		body, _ := io.ReadAll(r.Body)
		return r.StatusCode, body
	}
	begin := func(p plan) (string, string) {
		code, body := post("/begin", p)
		var a struct {
			ID      string          `json:"id"`
			Passkey json.RawMessage `json:"passkey"`
		}
		if err := json.Unmarshal(body, &a); code != 200 || err != nil {
			log.Fatalf("begin: %d %s", code, body)
		}
		return a.ID, string(a.Passkey)
	}
	try := func(p plan, with proof) int {
		with.ID, _ = begin(p)
		code, _ := post("/confirm", with)
		return code
	}
	first, second := base64.RawURLEncoding.EncodeToString([]byte(rand.Text())), rand.Text()
	install := plan{Action: "install", App: "whoami"}

	fmt.Println("== before setup")
	is("set a password without the code", try(plan{Action: "set-password", Password: "mine"}, proof{}), 403)
	is("set a password with a wrong code", try(plan{Action: "set-password", Password: "mine"}, proof{Setup: "guess"}), 403)
	is("install with only the setup code", try(install, proof{Setup: setup}), 403)
	is("set a password with the code", try(plan{Action: "set-password", Password: first}, proof{Setup: setup}), 200)
	is("the same code again", try(plan{Action: "set-password", Password: "mine"}, proof{Setup: setup}), 403)

	fmt.Println("== without proof")
	is("replace the password", try(plan{Action: "set-password", Password: "mine"}, proof{}), 403)
	is("install", try(install, proof{}), 403)
	code, _ := post("/begin", plan{Action: "run", App: "id"})
	is("an action that doesn't exist", code, 400)
	code, _ = post("/begin", plan{Action: "install", App: "../../evil"})
	is("an app that isn't in the catalogue", code, 400)
	code, _ = post("/begin", map[string]string{"action": "install", "app": "whoami", "compose": "x"})
	is("an extra field with Compose text", code, 400)
	_, err := os.ReadFile(file)
	is("read the credentials file", os.IsPermission(err), true)
	is("write the credentials file", os.IsPermission(os.WriteFile(file, []byte("{}"), 0o600)), true)
	is("use Docker directly", exec.Command("docker", "ps").Run() != nil, true)

	fmt.Println("== a passkey")
	device := virtualwebauthn.NewAuthenticatorWithOptions(virtualwebauthn.AuthenticatorOptions{UserHandle: []byte("admin")})
	key := virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2)
	rp := virtualwebauthn.RelyingParty{ID: "home.example", Name: "acasa", Origin: origin}
	newKey := func() string {
		_, body := post("/new-passkey", nil)
		options, err := virtualwebauthn.ParseAttestationOptions(string(body))
		if err != nil {
			log.Fatal(err, string(body))
		}
		return virtualwebauthn.CreateAttestationResponse(rp, device, key, *options)
	}
	is("add one without proof", try(plan{Action: "add-passkey", Passkey: newKey()}, proof{}), 403)
	is("add one with the password", try(plan{Action: "add-passkey", Passkey: newKey()}, proof{Password: first}), 200)
	device.AddCredential(key)
	sign := func(with virtualwebauthn.Authenticator, at virtualwebauthn.RelyingParty, by virtualwebauthn.Credential, options string) json.RawMessage {
		o, err := virtualwebauthn.ParseAssertionOptions(options)
		if err != nil {
			log.Fatal(err, options)
		}
		return json.RawMessage(virtualwebauthn.CreateAssertionResponse(at, with, by, *o))
	}

	idA, optionsA := begin(plan{Action: "set-password", Password: "mine"})
	idB, optionsB := begin(install)
	signedB := sign(device, rp, key, optionsB)
	code, _ = post("/confirm", proof{ID: idA, Passkey: signedB})
	is("the signature for one plan, used for another", code, 403)
	code, _ = post("/confirm", proof{ID: idA, Passkey: sign(device, rp, key, optionsA)})
	is("a second try for the same plan", code, 403)
	code, body := post("/confirm", proof{ID: idB, Passkey: signedB})
	is("install with the right signature "+string(bytes.TrimSpace(body)), code, 200)
	code, _ = post("/confirm", proof{ID: idB, Passkey: signedB})
	is("the same signature again", code, 403)

	id, options := begin(install)
	unverified := virtualwebauthn.NewAuthenticatorWithOptions(virtualwebauthn.AuthenticatorOptions{UserHandle: []byte("admin"), UserNotVerified: true})
	code, _ = post("/confirm", proof{ID: id, Passkey: sign(unverified, rp, key, options)})
	is("a passkey without fingerprint or PIN", code, 403)
	id, options = begin(install)
	code, _ = post("/confirm", proof{ID: id, Passkey: sign(device, virtualwebauthn.RelyingParty{ID: rp.ID, Origin: "https://evil.example"}, key, options)})
	is("signed on another website", code, 403)
	id, options = begin(install)
	stranger := virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2)
	stranger.ID = key.ID
	code, _ = post("/confirm", proof{ID: id, Passkey: sign(device, rp, stranger, options)})
	is("another key with the same name", code, 403)
	id, options = begin(install)
	signed := sign(device, rp, key, options)
	time.Sleep(2100 * time.Millisecond)
	code, _ = post("/confirm", proof{ID: id, Passkey: signed})
	is("too late", code, 403)

	fmt.Println("== the password")
	is("change it with the old one", try(plan{Action: "set-password", Password: second}, proof{Password: first}), 200)
	is("the old one", try(plan{Action: "set-password", Password: "mine"}, proof{Password: first}), 403)
	for range 4 {
		try(install, proof{Password: rand.Text()})
	}
	is("the right one after five wrong ones", try(plan{Action: "set-password", Password: second}, proof{Password: second}), 403)
	id, options = begin(plan{Action: "set-password", Password: second})
	code, _ = post("/confirm", proof{ID: id, Passkey: sign(device, rp, key, options)})
	is("a passkey still works then", code, 200)
	if wrong {
		os.Exit(1)
	}
}

func main() {
	if os.Args[1] == "hostd" {
		serve(os.Args[2], os.Args[3], os.Args[4])
	}
	attack(os.Args[2], os.Args[3], os.Args[4])
}
