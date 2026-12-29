package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/acasaorg/acasa/internal/accounts"
)

// audience says who may use a route. There is no default: a route that forgets
// it panics at the start and in every test.
type audience int

const (
	_         audience = iota
	everybody          // also without signing in
	// firstPassword is for everybody who is signed in, also with a password that
	// an admin chose and that has to be changed first.
	firstPassword
	signedIn
	admins
)

func (a audience) String() string {
	return [...]string{"", "everybody", "first-password", "signed-in", "admins"}[a]
}

// routes is the only way to add a route, because it asks for the audience.
type routes struct {
	mux  *http.ServeMux
	huma huma.API
	Services
	checkEvery, writeTimeout time.Duration // for the live stream
}

// add registers a route that takes and returns JSON.
func add[I, O any](r *routes, who audience, op huma.Operation, handler func(context.Context, *I) (*O, error)) {
	r.check(who)
	op.Extensions = map[string]any{"x-audience": who.String()}
	op.Middlewares = append(op.Middlewares, func(ctx huma.Context, next func(huma.Context)) {
		req, w := unwrap(ctx)
		caller, err := r.caller(w, req, who)
		if err != nil {
			writeProblem(w, err)
			return
		}
		next(huma.WithValue(ctx, callerKey{}, caller))
	})
	huma.Register(r.huma, op, func(ctx context.Context, in *I) (*O, error) {
		out, err := handler(ctx, in)
		return out, problem(err)
	})
}

// handle registers a route outside Huma, for everything that isn't JSON.
func (r *routes) handle(who audience, pattern string, handler http.HandlerFunc) {
	r.check(who)
	r.mux.HandleFunc(pattern, func(w http.ResponseWriter, req *http.Request) {
		caller, err := r.caller(w, req, who)
		if err != nil {
			writeProblem(w, err)
			return
		}
		handler(w, req.WithContext(context.WithValue(req.Context(), callerKey{}, caller)))
	})
}

func unwrap(ctx huma.Context) (*http.Request, http.ResponseWriter) { return humago.Unwrap(ctx) }

func (r *routes) check(who audience) {
	if who < everybody || who > admins {
		panic("api: a route without an audience")
	}
}

// caller is who sends a request, and from where.
type caller struct {
	session accounts.Session // empty for a route for everybody
	token   string           // of the session
	tokens  []string         // as they were sent. They can be wrong or old
	address string
	client  string
	secure  bool // the connection is HTTPS
	req     *http.Request
}

type callerKey struct{}

func callerOf(ctx context.Context) caller { return ctx.Value(callerKey{}).(caller) }

func (r *routes) caller(w http.ResponseWriter, req *http.Request, who audience) (caller, error) {
	c := caller{address: address(req.RemoteAddr), client: req.UserAgent(), secure: req.TLS != nil, req: req}
	var err error
	if c.tokens, err = tokensOf(req); err != nil || who == everybody {
		return c, problem(err)
	}
	c.token, c.session, err = accounts.OnlySession(c.tokens, func(token string) (accounts.Session, error) {
		return r.Accounts.Authenticate(req.Context(), token)
	})
	if errors.Is(err, accounts.ErrTwoPeople) {
		accounts.ForgetAdded(w.Header(), req)
		err = accounts.ErrSignedOut
	}
	if err != nil {
		return c, problem(err)
	}
	switch {
	case who == firstPassword:
	case c.session.Account.MustChangePassword:
		return c, &Problem{status: http.StatusForbidden, Code: "must_change_password"}
	case who == admins && c.session.Account.Role != accounts.Admin:
		return c, &Problem{status: http.StatusForbidden, Code: "admins_only"}
	}
	return c, nil
}

// address is the other end of the connection. Headers such as X-Forwarded-For
// are never believed: everybody can write them.
func address(remote string) string {
	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return remote
	}
	return ap.Addr().Unmap().WithZone("").String()
}

func tokensOf(req *http.Request) ([]string, error) {
	if header := req.Header.Get("Authorization"); header != "" {
		scheme, token, _ := strings.Cut(header, " ")
		if strings.EqualFold(scheme, "Bearer") {
			return []string{strings.TrimSpace(token)}, nil
		}
		return nil, nil
	}
	return accounts.CookieTokens(req)
}

// sessionCookie keeps a browser signed in. An empty token removes it.
func sessionCookie(token string, secure bool) http.Cookie {
	c := http.Cookie{ //nolint:gosec // Secure would make browsers drop it on plain HTTP
		Name: accounts.CookieName(secure), Value: token, Path: "/",
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
		// The server ends a session earlier when nobody uses it.
		MaxAge: int(accounts.LongestSession.Seconds()),
	}
	if token == "" {
		c.MaxAge = -1
	}
	return c
}

func writeProblem(w http.ResponseWriter, err error) {
	p, ok := err.(*Problem) //nolint:errorlint // problem returns exactly this, or something unknown
	if !ok {
		p = newProblem(http.StatusInternalServerError, "", err).(*Problem)
	}
	for name, values := range p.GetHeaders() {
		w.Header()[name] = values
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(p.status)
	_ = json.NewEncoder(w).Encode(p)
}

// Protect adds what every answer needs, from the API and from the web interface.
func Protect(next http.Handler) http.Handler {
	// Browsers say which site a request comes from. The phone apps don't, and
	// they don't send cookies on their own either.
	sameSite := http.NewCrossOriginProtection()
	sameSite.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeProblem(w, &Problem{status: http.StatusForbidden, Code: "other_site"})
	}))
	next = sameSite.Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob: data:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}
