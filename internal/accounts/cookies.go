package accounts

// The names of the cookie that holds a session. Browsers refuse to replace one
// that came over HTTPS from plain HTTP, so each has a name of its own.
const (
	PlainCookie  = "acasa_session"
	SecureCookie = "__Host-acasa_session"
)
