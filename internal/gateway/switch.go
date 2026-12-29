package gateway

import (
	"fmt"
	"net/http"
	"strings"
)

func acctMarkerName(app string) string {
	return sealedPrefix + app + "__acct"
}

func acctMarkerAAD(app string) string {
	return "acct\x00" + app
}

// checkAccountMarker inspects the gateway's sealed last-account cookie for app.
// If the cookie appears more than once, is tampered, or belongs to a different
// account, matched is false so the gateway clears browser storage first.
func checkAccountMarker(r *http.Request, app, accountID string, sealer *Sealer) (matched, present bool) {
	if sealer == nil || accountID == "" {
		return true, false
	}
	wantName := acctMarkerName(app)
	var vals []string
	for _, line := range r.Header.Values("Cookie") {
		for part := range strings.SplitSeq(line, ";") {
			name, val, found := strings.Cut(strings.TrimSpace(part), "=")
			if found && strings.TrimSpace(name) == wantName {
				vals = append(vals, strings.TrimSpace(val))
			}
		}
	}
	if len(vals) == 0 {
		return false, false
	}
	if len(vals) > 1 {
		return false, true
	}
	gotAcct, ok := sealer.open(acctMarkerAAD(app), vals[0])
	return ok && gotAcct == accountID, true
}

func buildAccountMarkerCookie(app, accountID string, secure bool, sealer *Sealer) *http.Cookie {
	val, err := sealer.seal(acctMarkerAAD(app), accountID)
	if err != nil {
		return nil
	}
	return &http.Cookie{ //nolint:gosec // Secure would make browsers drop the marker on plain HTTP
		Name:     acctMarkerName(app),
		Value:    val,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	}
}

func stampAccountMarker(h http.Header, app, accountID string, secure bool, sealer *Sealer) {
	if sealer == nil || accountID == "" {
		return
	}
	if c := buildAccountMarkerCookie(app, accountID, secure, sealer); c != nil {
		h.Add("Set-Cookie", c.String())
	}
}

// isBrowserContext reports whether the request originates from a cookie-based
// browser session (carrying Sec-Fetch-* or HTML navigation headers without
// Bearer token auth), so programmatic Authorization clients without browser
// storage are not blocked when no marker cookie exists yet.
func isBrowserContext(r *http.Request) bool {
	if r.Header.Get("Authorization") != "" && isSession(r.Header.Get("Authorization")) {
		return false
	}
	return opensPage(r) || r.Header.Get("Sec-Fetch-Mode") != "" || r.Header.Get("Sec-Fetch-Dest") != ""
}

// serveAccountSwitch clears browser storage before handing the app port over
// to a different acasa account (docs/design/2026-12-25-app-names-and-cookies.md).
func serveAccountSwitch(w http.ResponseWriter, r *http.Request, app, accountID string, sealer *Sealer) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.TLS != nil {
		h.Set("Clear-Site-Data", `"cache", "storage"`)
	}
	if !opensPage(r) {
		answer(w, http.StatusConflict, "account_switched")
		return
	}
	if c := buildAccountMarkerCookie(app, accountID, r.TLS != nil, sealer); c != nil {
		http.SetCookie(w, c)
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, `<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Switching account</title></head>
<body style="font-family:system-ui,sans-serif;max-width:34rem;margin:4rem auto;padding:0 1.25rem;line-height:1.5">
<h1>Clearing previous session</h1>
<p>Another account may have used this app in this browser. Please close any other open tabs of this app before continuing.</p>
<p><button type="button" onclick="location.reload()">Continue</button></p>
<script>
(async function () {
  try { localStorage.clear(); } catch (_) {}
  try { sessionStorage.clear(); } catch (_) {}
  try {
    if (window.caches && caches.keys) {
      const keys = await caches.keys();
      await Promise.all(keys.map((k) => caches.delete(k)));
    }
  } catch (_) {}
  try {
    if (window.indexedDB && indexedDB.databases) {
      const dbs = await indexedDB.databases();
      await Promise.all(dbs.map((d) => d.name ? new Promise((res) => {
        const req = indexedDB.deleteDatabase(d.name);
        req.onsuccess = req.onerror = req.onblocked = () => res();
      }) : Promise.resolve()));
    }
  } catch (_) {}
  location.reload();
})();
</script>
</body>
</html>
`)
}
