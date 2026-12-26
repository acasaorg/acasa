package notifications

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func wantCode(t *testing.T, what string, err error, code string) {
	t.Helper()
	if got := errorCode(err); got != code {
		t.Errorf("%s: %q (%v), want %q", what, got, err, code)
	}
}

// secureMail is a mail server with a certificate for example.com. It speaks TLS
// from the start, or after STARTTLS.
func secureMail(t *testing.T, mode TLSMode, version uint16) (port int, roots *x509.CertPool) {
	t.Helper()
	web := httptest.NewUnstartedServer(nil)
	web.StartTLS() // for its certificate
	t.Cleanup(web.Close)
	config := &tls.Config{Certificates: web.TLS.Certificates, MaxVersion: version, MinVersion: tls.VersionTLS10} //nolint:gosec // an old server
	roots = x509.NewCertPool()
	roots.AddCert(web.Certificate())
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				if mode == TLSModeTLS {
					conn = tls.Server(conn, config)
				}
				r := bufio.NewReader(conn)
				_, _ = io.WriteString(conn, "220 fake\r\n")
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					switch word, _, _ := strings.Cut(strings.TrimSpace(line), " "); word {
					case "EHLO":
						_, _ = io.WriteString(conn, "250-fake\r\n250 STARTTLS\r\n")
					case "STARTTLS":
						_, _ = io.WriteString(conn, "220 go\r\n")
						conn = tls.Server(conn, config)
						r = bufio.NewReader(conn)
					case "DATA":
						_, _ = io.WriteString(conn, "354 go\r\n")
						for line != ".\r\n" {
							if line, err = r.ReadString('\n'); err != nil {
								return
							}
						}
						_, _ = io.WriteString(conn, "250 ok\r\n")
					default:
						_, _ = io.WriteString(conn, "250 ok\r\n")
					}
				}
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, roots
}

// Without this check, anybody on the way could read the password and the alerts.
func TestTheMailServerHasToProveWhoItIs(t *testing.T) {
	t.Parallel()
	for _, mode := range []TLSMode{TLSModeTLS, TLSModeStartTLS} {
		port, roots := secureMail(t, mode, tls.VersionTLS13)
		email := func(roots *x509.CertPool) *emailChannel {
			return &emailChannel{cfg: EmailConfig{Host: "127.0.0.1", Port: port, TLSMode: mode, From: "a@b.c", To: []string{"d@e.f"}}, roots: roots}
		}
		wantCode(t, string(mode)+" with a trusted certificate", email(roots).Send(t.Context(), Alert{ID: "x", Code: "x"}), "")
		wantCode(t, string(mode)+" with an unknown certificate", email(nil).Send(t.Context(), Alert{ID: "x", Code: "x"}), "tls_failed")

		// The certificate is for another name.
		other := email(roots)
		other.cfg.Host = "localhost"
		wantCode(t, string(mode)+" with the name of another", other.Send(t.Context(), Alert{ID: "x", Code: "x"}), "tls_failed")

		old, oldRoots := secureMail(t, mode, tls.VersionTLS11)
		outdated := email(oldRoots)
		outdated.cfg.Port = old
		wantCode(t, string(mode)+" with old TLS", outdated.Send(t.Context(), Alert{ID: "x", Code: "x"}), "tls_failed")
	}
}

func TestAMailServerCantFillTheMemory(t *testing.T) {
	t.Parallel()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	sent := make(chan int, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		total := 0
		for total < 100<<20 {
			n, err := io.WriteString(conn, "220-"+strings.Repeat("x", 8000)+"\r\n")
			total += n
			if err != nil {
				break
			}
		}
		sent <- total
	}()
	ch := &emailChannel{cfg: EmailConfig{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, TLSMode: TLSModeNone, From: "a@b.c", To: []string{"d@e.f"}}}
	wantCode(t, "a greeting without end", ch.Send(t.Context(), Alert{ID: "x", Code: "x"}), "smtp_failed")
	if n := <-sent; n >= 100<<20 {
		t.Errorf("read all %d bytes", n)
	}
}

func TestNamesInAnEmail(t *testing.T) {
	t.Parallel()
	host, port, received := startFakeSMTP(t)
	ch := &emailChannel{language: "ro", cfg: EmailConfig{
		Host: host, Port: port, TLSMode: TLSModeNone, From: "Ștefan <a@b.c>", To: []string{"Ana, acasă <d@e.f>", "g@h.i"},
	}}
	if normalizeAndValidateConfig(KindEmail, &ChannelConfig{Email: &ch.cfg}) == nil {
		t.Error("a comma in a name needs quotes")
	}
	ch.cfg.To[0] = `"Ana, acasă" <d@e.f>`
	alert := Alert{ID: "ALERT1", Code: "disk_space_low", Params: map[string]string{"free": "9.3 GiB", "percent": "4.5"}}
	for range 2 {
		if err := ch.Send(t.Context(), alert); err != nil {
			t.Fatal(err)
		}
	}
	first, second := <-received, <-received
	if first != second || !strings.Contains(first, "Message-ID: <ALERT1@acasa.local>\r\n") {
		t.Errorf("a second try has to look the same:\n%s\n%s", first, second)
	}
	head, body, _ := strings.Cut(first, "\r\n\r\n")
	if strings.ContainsFunc(head, func(r rune) bool { return r > 126 }) {
		t.Errorf("not every mail server takes this:\n%s", head)
	}
	plain, err := new(mime.WordDecoder).DecodeHeader(head)
	if err != nil || !strings.Contains(plain, "Ștefan") || !strings.Contains(plain, "Ana, acasă") || !strings.Contains(plain, "To: ") {
		t.Errorf("%v\n%s", err, plain)
	}
	if !strings.Contains(body, "9,3 GiB") || !strings.Contains(body, "4,5") {
		t.Errorf("Romanian numbers have a comma: %s", body)
	}
}

func TestWhereAlertsCantGo(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"http://169.254.169.254/x", "http://[fe80::1%25lo]/x", "http://[::ffff:169.254.1.1]/x"} {
		start := time.Now()
		ch := &webhookChannel{cfg: WebhookConfig{URL: address}, client: defaultHTTPClient()}
		wantCode(t, address, ch.Send(t.Context(), Alert{ID: "x", Code: "x"}), "connection_failed")
		if time.Since(start) > time.Second {
			t.Error(address, "was tried")
		}
		if err := refuseLinkLocal("tcp", strings.TrimSuffix(strings.TrimPrefix(address, "http://"), "/x")+":80", nil); err == nil && !strings.Contains(address, "%25") {
			t.Error(address, "is allowed")
		}
	}
	for _, address := range []string{"127.0.0.1:80", "192.168.1.5:80", "[fd00::1]:80"} {
		if err := refuseLinkLocal("tcp", address, nil); err != nil {
			t.Error(address, err)
		}
	}
}

func TestNtfyReplacesARepeatedMessage(t *testing.T) {
	t.Parallel()
	var ids []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ids = append(ids, r.Header.Get("X-Sequence-ID")) }))
	defer srv.Close()
	ch := &ntfyChannel{cfg: NtfyConfig{Server: srv.URL, Topic: "x"}, client: defaultHTTPClient()}
	if err := ch.Send(t.Context(), Alert{ID: "ALERT1", Code: "x"}); err != nil || len(ids) != 1 || ids[0] != "ALERT1" {
		t.Error(ids, err)
	}
}

func TestLimitsOfAChannel(t *testing.T) {
	t.Parallel()
	mail := func(host string, to ...string) ChannelInput {
		return ChannelInput{Kind: KindEmail, Name: "x", Config: ChannelConfig{Email: &EmailConfig{Host: host, Port: 587, From: "a@b.c", To: to}}}
	}
	many := make([]string, maxRecipients+1)
	for i := range many {
		many[i] = strings.Repeat("a", i+1) + "@b.c"
	}
	long := hook("https://a")
	long.Secret = strings.Repeat("x", maxSecret+1)
	svc, _, _ := openTestService(t)
	for name, in := range map[string]ChannelInput{
		"host with a port and more": mail("127.0.0.1:25/x y", "d@e.f"),
		"host with a slash":         mail("a.b/c", "d@e.f"),
		"too many recipients":       mail("a.b", many...),
		"long secret":               long,
		"long address":              hook("https://a/" + strings.Repeat("x", maxAddress)),
	} {
		if _, err := svc.CreateChannel(t.Context(), in); !errors.Is(err, ErrInvalidChannel) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, in := range []ChannelInput{mail("mail_1.example-home.org", many[1:]...), mail("::1", "d@e.f"), mail("192.168.1.5", "d@e.f")} {
		if _, err := svc.CreateChannel(t.Context(), in); err != nil {
			t.Errorf("%+v: %v", in.Config.Email.Host, err)
		}
	}
}

func TestLimitsOfAnAlert(t *testing.T) {
	t.Parallel()
	svc, _, _ := openTestService(t)
	params := func(n, size int) map[string]string {
		m := map[string]string{}
		for i := range n {
			m[strings.Repeat("k", i+1)] = strings.Repeat("v", size)
		}
		return m
	}
	for _, c := range []struct {
		n, size int
		ok      bool
	}{{maxParamEntries, maxParamValue, true}, {maxParamEntries + 1, 1, false}, {1, maxParamValue + 1, false}} {
		if _, err := svc.Notify(t.Context(), "", SeverityInfo, "x", params(c.n, c.size)); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// Whoever can point a channel at another server would get its password.
func TestASecretStaysWithItsDestination(t *testing.T) {
	t.Parallel()
	svc, _, _ := openTestService(t)
	base := func() ChannelConfig {
		return ChannelConfig{Email: &EmailConfig{Host: "a.b", Port: 587, TLSMode: TLSModeStartTLS, Username: "u", From: "a@b.c", To: []string{"d@e.f"}}}
	}
	ntfy := func(server, topic string) ChannelConfig {
		return ChannelConfig{Ntfy: &NtfyConfig{Server: server, Topic: topic}}
	}
	web := func(url string) ChannelConfig { return ChannelConfig{Webhook: &WebhookConfig{URL: url}} }
	changed := func(change func(*EmailConfig)) ChannelConfig {
		cfg := base()
		change(cfg.Email)
		return cfg
	}
	for name, c := range map[string]struct {
		kind     Kind
		from, to ChannelConfig
		keeps    bool
	}{
		"mail, other recipient":  {KindEmail, base(), changed(func(e *EmailConfig) { e.To = []string{"x@y.z"} }), true},
		"mail, from STARTTLS":    {KindEmail, base(), changed(func(e *EmailConfig) { e.TLSMode = TLSModeTLS }), true},
		"mail, other server":     {KindEmail, base(), changed(func(e *EmailConfig) { e.Host = "c.d" }), false},
		"mail, other port":       {KindEmail, base(), changed(func(e *EmailConfig) { e.Port = 465 }), false},
		"mail, other username":   {KindEmail, base(), changed(func(e *EmailConfig) { e.Username = "v" }), false},
		"mail, no encryption":    {KindEmail, base(), changed(func(e *EmailConfig) { e.TLSMode = TLSModeNone }), false},
		"ntfy, other topic":      {KindNtfy, ntfy("https://a", "x"), ntfy("https://a", "y"), true},
		"ntfy, other server":     {KindNtfy, ntfy("https://a", "x"), ntfy("https://b", "x"), false},
		"webhook, same address":  {KindWebhook, web("https://a/x"), web("https://a/x"), true},
		"webhook, not mentioned": {KindWebhook, web("https://a/x"), web(""), true},
		"webhook, other path":    {KindWebhook, web("https://a/x"), web("https://a/y"), false},
		"webhook, other server":  {KindWebhook, web("https://a/x"), web("https://b/x"), false},
	} {
		ch, err := svc.CreateChannel(t.Context(), ChannelInput{Kind: c.kind, Name: "x", Config: c.from, Secret: "old"})
		if err != nil {
			t.Fatal(name, err)
		}
		_, err = svc.UpdateChannel(t.Context(), ch.ID, ChannelInput{Name: "x", Config: c.to})
		if c.keeps != (err == nil) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := svc.UpdateChannel(t.Context(), ch.ID, ChannelInput{Name: "x", Config: c.to, SetSecret: true, Secret: "new"}); err != nil {
			t.Errorf("%s, with a new secret: %v", name, err)
		}
		row, err := svc.read.GetChannel(t.Context(), ch.ID)
		if err != nil || row.Secret != "new" {
			t.Errorf("%s: %+v, %v", name, row, err)
		}
		if c.kind == KindWebhook && !strings.Contains(row.Config, "https://") {
			t.Errorf("%s: the address is gone: %s", name, row.Config)
		}
	}
}

func TestSendingHasATimeLimit(t *testing.T) {
	t.Parallel()
	svc, _, _ := openTestService(t)
	if svc.sendTimeout != 10*time.Second || defaultHTTPClient().Timeout != 10*time.Second {
		t.Error("the usual limit is another")
	}
	svc.sendTimeout = 10 * time.Millisecond
	svc.build = func(Kind, ChannelConfig, string) (Channel, error) {
		return sendFunc(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }), nil
	}
	ch, err := svc.CreateChannel(t.Context(), hook("https://a"))
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, "the test", svc.TestChannel(t.Context(), ch.ID), "notification_send_failed")
	if row, err := svc.read.GetChannel(t.Context(), ch.ID); err != nil || row.LastErrorCode != "timeout" {
		t.Error(row, err)
	}
}

type sendFunc func(context.Context) error

func (f sendFunc) Send(ctx context.Context, _ Alert) error { return f(ctx) }
