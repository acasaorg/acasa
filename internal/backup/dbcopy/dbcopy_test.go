package dbcopy

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/database"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// first returns the migrations of an older version.
func first(t *testing.T, n int) fs.FS {
	t.Helper()
	names, err := fs.Glob(db.Migrations(), "*.sql")
	must(t, err)
	older := fstest.MapFS{}
	for _, name := range names[:n] {
		text, err := fs.ReadFile(db.Migrations(), name)
		must(t, err)
		older[name] = &fstest.MapFile{Data: text}
	}
	return older
}

func make1(t *testing.T, migrations fs.FS, statements ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "acasa.db")
	d, err := database.Open(t.Context(), path, migrations)
	must(t, err)
	change(t, d, statements...)
	must(t, d.Close())
	return path
}

func change(t *testing.T, d *database.DB, statements ...string) {
	t.Helper()
	must(t, d.Write(t.Context(), func(tx *sql.Tx) error {
		for _, s := range statements {
			if _, err := tx.ExecContext(t.Context(), s); err != nil {
				return fmt.Errorf("%s: %w", s, err)
			}
		}
		return nil
	}))
}

const (
	people = `INSERT INTO accounts (id, name, name_key, role, created_at) VALUES ('A1', 'Ana', 'ana', 'admin', 1), ('M1', 'Ion', 'ion', 'member', 1)`
	hashes = `INSERT INTO identities (provider, subject, account_id, secret, created_at) VALUES ('password', 'M1', 'M1', 'hash of ion', 1)`
	signed = `INSERT INTO sessions (id, token_hash, account_id, client, created_at, last_used_at) VALUES ('S1', x'01', 'M1', 'phone', 1, 1)`
)

func prepareFile(t *testing.T, path string) ([]Account, string, error) {
	t.Helper()
	text, err := os.ReadFile(path)
	must(t, err)
	core := t.TempDir()
	live := filepath.Join(core, "acasa.db")
	must(t, os.WriteFile(live, []byte("the live one"), 0o600))
	var out bytes.Buffer
	err = Prepare(t.Context(), live, bytes.NewReader(text), 0, &out)
	left, _ := os.ReadDir(core)
	if now, _ := os.ReadFile(live); string(now) != "the live one" || len(left) != 1 {
		t.Errorf("the live database is now %q, and the folder has %v", now, left)
	}
	if err != nil {
		return nil, "", err
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "acasa.db"))
	must(t, err)
	defer func() { must(t, f.Close()) }()
	accounts, err := Receive(&out, f)
	must(t, err)
	return accounts, f.Name(), nil
}

func values(t *testing.T, path, query string) (all []string) {
	t.Helper()
	d, err := database.Open(t.Context(), path, db.Migrations())
	must(t, err)
	defer func() { must(t, d.Close()) }()
	rows, err := d.Read().QueryContext(t.Context(), query)
	must(t, err)
	defer func() { must(t, rows.Close()) }()
	for rows.Next() {
		var v string
		must(t, rows.Scan(&v))
		all = append(all, v)
	}
	must(t, rows.Err())
	return all
}

func TestSendWhileAcasadWrites(t *testing.T) {
	path := make1(t, db.Migrations(), people)
	d, err := database.Open(t.Context(), path, db.Migrations())
	must(t, err)
	defer func() { must(t, d.Close()) }()
	must(t, os.MkdirAll(path+".backup/old", 0o700)) // what a power cut left
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for i := 0; ctx.Err() == nil; i++ {
			// Both rows belong together, so a copy has both or none.
			_ = d.Write(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO accounts (id, name, name_key, role, created_at) VALUES (?1, ?1, ?1, 'member', 1), (?2, ?2, ?2, 'member', 1)`,
					fmt.Sprintf("x%d", i), fmt.Sprintf("y%d", i))
				return err
			})
		}
	}()
	for range 5 {
		var out bytes.Buffer
		must(t, Send(t.Context(), path, &out))
		copied := filepath.Join(t.TempDir(), "acasa.db")
		must(t, os.WriteFile(copied, out.Bytes(), 0o600))
		n := values(t, copied, `SELECT sum(id LIKE 'x%') - sum(id LIKE 'y%') FROM accounts`)
		if !slices.Equal(n, []string{"0"}) {
			t.Errorf("the copy has half a change: %v", n)
		}
	}
	stop()
	<-ended
	if _, err := os.Stat(path + ".backup"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the folder for the copy is still there: %v", err)
	}
}

func TestSendNeverMakesADatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acasa.db")
	var out bytes.Buffer
	if err := Send(t.Context(), path, &out); err == nil {
		t.Error("sent a missing database")
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("made one: %v", err)
	}
	must(t, os.WriteFile(path, nil, 0o600))
	if err := Send(t.Context(), path, &out); err == nil || out.Len() > 0 {
		t.Errorf("sent an empty database: %v", err)
	}
}

func TestPrepare(t *testing.T) {
	path := make1(t, db.Migrations(), people, hashes, signed,
		`INSERT INTO devices (id, account_id, name, token_hash, created_at, last_used_at) VALUES ('D1', 'M1', 'Phone', zeroblob(32), 1, 1)`,
		`INSERT INTO pairing_sessions (id, account_id, code_hash, expires_at) VALUES ('P1', 'M1', zeroblob(32), 9999999999999)`,
		`INSERT INTO identities (provider, subject, account_id, secret, kind, created_at) VALUES ('net', 'r user 1', 'A1', '', 'user', 1), ('net', 'r user 2', 'M1', '', 'user', 1)`,
		`INSERT INTO remote_access_config (id, provider, hostname, enabled) VALUES (1, 'tailscale', 'home', 1)`,
		`INSERT INTO mcp_settings (id, enabled, updated_at) VALUES (1, 1, 1)`,
		`INSERT INTO mcp_tokens (id, label, scope, token_hash, created_at) VALUES ('T1', 'a tool', 'admin', zeroblob(32), 1)`,
		`INSERT INTO apps (id, port, target, open) VALUES ('uptime-kuma', 8100, '127.0.0.1:28100', 1)`,
		`INSERT INTO app_access (app_id, account_id) VALUES ('uptime-kuma', 'M1')`,
		`INSERT INTO jobs (id, kind, subject, input, state, created_at) VALUES ('J1', 'update', 'app', '{}', 'running', 1), ('J2', 'update', 'app', '{}', 'done', 1)`)
	accounts, prepared, err := prepareFile(t, path)
	must(t, err)
	if want := []Account{{"A1", "Ana", "admin"}, {"M1", "Ion", "member"}}; !slices.Equal(accounts, want) {
		t.Errorf("accounts %v", accounts)
	}
	for query, want := range map[string][]string{
		"SELECT id FROM sessions":                              nil,
		"SELECT id FROM devices":                               nil,
		"SELECT id FROM pairing_sessions":                      nil,
		"SELECT id FROM mcp_tokens":                            nil,
		"SELECT '' || enabled FROM mcp_settings":               {"0"},
		"SELECT hostname || enabled FROM remote_access_config": {"home0"},
		"SELECT port || ':' || open FROM apps":                 {"8100:0"},
		"SELECT account_id FROM app_access":                    {"M1"},
		"SELECT id || state FROM jobs ORDER BY id":             {"J1interrupted", "J2done"},
		"SELECT subject FROM identities ORDER BY 1":            {"M1", "r user 2"},
		"SELECT secret FROM identities WHERE secret>''":        {"hash of ion"},
	} {
		if got := values(t, prepared, query); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", query, got, want)
		}
	}
}

func TestPrepareEveryOlderVersion(t *testing.T) {
	names, err := fs.Glob(db.Migrations(), "*.sql")
	must(t, err)
	for n := 1; n <= len(names); n++ {
		_, prepared, err := prepareFile(t, make1(t, first(t, n), people, hashes, signed))
		if err != nil {
			t.Errorf("%d migrations: %v", n, err)
			continue
		}
		if got := values(t, prepared, "SELECT name FROM accounts ORDER BY name"); !slices.Equal(got, []string{"Ana", "Ion"}) {
			t.Errorf("%d migrations: %v", n, got)
		}
	}
}

func TestPrepareRefuses(t *testing.T) {
	names, err := fs.Glob(db.Migrations(), "*.sql")
	must(t, err)
	newer := first(t, len(names)).(fstest.MapFS)
	newer[fmt.Sprintf("%04d_later.sql", len(names)+1)] = &fstest.MapFile{Data: []byte("CREATE TABLE later (id INTEGER) STRICT;")}
	if _, _, err := prepareFile(t, make1(t, newer, people)); !errors.Is(err, database.ErrNewer) {
		t.Errorf("a newer database: %v", err)
	}

	for name, statement := range map[string]string{
		"a trigger":  `CREATE TRIGGER t AFTER DELETE ON sessions BEGIN UPDATE accounts SET role = 'admin'; END`,
		"a view":     `CREATE VIEW v AS SELECT * FROM accounts`,
		"a table":    `CREATE TABLE more (id INTEGER) STRICT`,
		"a lost one": `DROP TABLE alert_deliveries`,
	} {
		if _, _, err := prepareFile(t, make1(t, db.Migrations(), people, hashes, signed, statement)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	whole, err := os.ReadFile(make1(t, db.Migrations(), people, hashes))
	must(t, err)
	page := bytes.Clone(whole)
	clear(page[4096:8192])
	for name, text := range map[string][]byte{"nothing": nil, "text": []byte("hello"), "half": whole[:len(whole)/2], "an empty page": page} {
		path := filepath.Join(t.TempDir(), "bad.db")
		must(t, os.WriteFile(path, text, 0o600))
		if _, _, err := prepareFile(t, path); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestReceiveDoesNotTrustAcasad(t *testing.T) {
	for name, text := range map[string]string{
		"nothing": "", "no line": "{", "text": "hello\n", "too short": `{"size":10}` + "\nabc", "too long": `{"size":2}` + "\nabc",
		"negative": `{"size":-1}` + "\n", "larger than the disk": `{"size":9000000000000000000}` + "\n",
		"an endless line": string(bytes.Repeat([]byte("a"), maxHeader+10)),
	} {
		f, err := os.Create(filepath.Join(t.TempDir(), "x"))
		must(t, err)
		if _, err := Receive(bytes.NewReader([]byte(text)), f); err == nil {
			t.Errorf("%s: accepted", name)
		}
		must(t, f.Close())
	}
}
