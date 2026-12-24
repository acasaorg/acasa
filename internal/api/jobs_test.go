package api

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
)

// testJob tells its progress whenever the test says so.
var testJob = jobs.Kind{Name: "test", Run: func(ctx context.Context, w *jobs.Work) error {
	w.Progress("started", 1, 2)
	<-ctx.Done()
	return ctx.Err()
}}

// tab is a browser tab that listens.
type tab struct {
	t     *testing.T
	lines *bufio.Scanner
	close func()
}

func (s *server) open(h http.Handler, token string) *tab {
	s.t.Helper()
	srv := httptest.NewServer(h)
	ctx, stop := context.WithTimeout(s.t.Context(), 10*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/events", nil)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req) //nolint:bodyclose // close does it
	if err != nil {
		s.t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" {
		s.t.Fatalf("got %d %v", res.StatusCode, res.Header)
	}
	x := &tab{t: s.t, lines: bufio.NewScanner(res.Body), close: func() { stop(); _ = res.Body.Close(); srv.Close() }}
	s.t.Cleanup(x.close)
	return x
}

// next returns the next event, or nil after the end.
func (x *tab) next() map[string]any {
	x.t.Helper()
	for x.lines.Scan() {
		if data, ok := strings.CutPrefix(x.lines.Text(), "data: "); ok {
			var e map[string]any
			if err := json.Unmarshal([]byte(data), &e); err != nil {
				x.t.Fatal(err)
			}
			return e
		}
	}
	return nil
}

func (x *tab) want(kind string) map[string]any {
	x.t.Helper()
	e := x.next()
	if e["type"] != kind {
		x.t.Fatalf("got %v, want %s", e, kind)
	}
	job, _ := e["job"].(map[string]any)
	return job
}

func TestTabsShowTheSameProgress(t *testing.T) {
	s, ana, ion, _ := family(t)
	first, second, member := s.open(s.handler, ana), s.open(s.handler, ana), s.open(s.handler, ion)
	for _, x := range []*tab{first, second, member} {
		of := map[bool]string{true: s.idOf(ion), false: s.idOf(ana)}[x == member]
		if e := x.next(); e["type"] != "ready" || e["account_id"] != of {
			t.Errorf("got %v, want the news of %s", e, of)
		}
	}

	started, err := s.jobs.Start(t.Context(), "test", "app/immich", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []*tab{first, second} {
		job := x.want("job")
		if job["done"] == 0.0 { // the start and the progress may arrive one by one
			job = x.want("job")
		}
		when, _ := job["created_at"].(string)
		if job["id"] != started.ID || job["done"] != 1.0 || job["step"] != "started" || len(when) != len(timeLayout) {
			t.Errorf("got %v", job)
		}
	}
	for token, want := range map[string]int{ana: 1, ion: 0} {
		a := s.send(request{method: "GET", path: "/api/v1/jobs", token: token})
		var list []Job
		if err := json.Unmarshal(a.Body.Bytes(), &list); err != nil || len(list) != want {
			t.Errorf("got %s, want %d jobs", a.Body, want)
		}
	}

	// A new connection gets the state by asking, and hears about what comes next.
	first.close()
	again := s.open(s.handler, ana)
	again.want("ready")
	s.jobs.Close()
	if job := again.want("job"); job["state"] != "interrupted" || job["finished_at"] == nil {
		t.Errorf("got %v", job)
	}

	s.hub.Publish(live.Event{Key: "x", Data: jobs.Job{ID: "for ion"}, Account: s.idOf(ion)})
	if job := member.want("job"); job["id"] != "for ion" { // and nothing about the job of the server
		t.Errorf("the member sees %v", job)
	}
}

func TestTabsHearAboutPeople(t *testing.T) {
	s, ana, ion, _ := family(t)
	admin, member := s.open(s.handler, ana), s.open(s.handler, ion)
	admin.want("ready")
	member.want("ready")
	id := s.idOf(ion)
	path := "/api/v1/accounts/" + id
	for _, c := range []struct {
		r      request
		member bool // hears it too
	}{
		{request{method: "POST", path: "/api/v1/accounts", token: ana, body: fmt.Sprintf(`{"name": "Eva", "password": %q}`, "seven quiet windows")}, false},
		{request{method: "PATCH", path: path, token: ana, body: `{"name": "Ionel"}`}, true},
		{request{method: "POST", path: path + "/password/reset", token: ana, body: fmt.Sprintf(`{"password": %q}`, "nine quiet windows")}, true},
		{request{method: "DELETE", path: path, token: ana}, true},
	} {
		if a := s.send(c.r); a.Code >= 300 {
			t.Fatalf("%s: %s", c.r.method, a.Body)
		}
		admin.want("accounts")
		if c.member {
			member.want("accounts")
			continue
		}
		// Nothing about the others came before this.
		s.hub.Publish(live.Event{Key: "x", Data: jobs.Job{ID: "mark"}, Account: id})
		member.want("job")
		admin.want("job")
	}
}

func (s *server) idOf(token string) string {
	id, _ := s.send(request{method: "GET", path: "/api/v1/session", token: token}).json["id"].(string)
	return id
}

func TestTheStreamEnds(t *testing.T) {
	s, ana, ion, _ := family(t)
	mux := http.NewServeMux()
	r := &routes{mux: mux, huma: newAPI(mux), Services: s.routes.Services, checkEvery: 20 * time.Millisecond, writeTimeout: time.Second}
	addJobs(r)

	signedOut, stays := s.open(mux, ion), s.open(mux, ana)
	signedOut.want("ready")
	stays.want("ready")
	s.want(s.send(request{method: "DELETE", path: "/api/v1/session", token: ion}), 204, "")
	if e := signedOut.next(); e != nil {
		t.Errorf("somebody who signed out still hears %v", e)
	}
	s.hub.Publish(live.Event{Key: "x", Data: jobs.Job{ID: "x"}})
	stays.want("job")
	s.hub.Close() // the server stops
	if e := stays.next(); e != nil {
		t.Errorf("got %v", e)
	}
}

// A job that always has news must not keep somebody signed in.
func TestABusyStreamEndsToo(t *testing.T) {
	s, _, ion, _ := family(t)
	mux := http.NewServeMux()
	addJobs(&routes{mux: mux, huma: newAPI(mux), Services: s.routes.Services, checkEvery: 20 * time.Millisecond, writeTimeout: time.Second})
	x, account := s.open(mux, ion), s.idOf(ion)
	x.want("ready")
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			s.hub.Publish(live.Event{Key: "x", Data: jobs.Job{ID: "x"}, Account: account})
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	x.want("job")
	s.want(s.send(request{method: "DELETE", path: "/api/v1/session", token: ion}), 204, "")
	for range 5 {
		if x.next() == nil {
			return
		}
	}
	t.Error("somebody who signed out still hears everything")
}

// Somebody who stops reading must not keep a connection and its memory.
func TestAReaderWhoSleeps(t *testing.T) {
	s, ana, _, _ := family(t)
	mux := http.NewServeMux()
	addJobs(&routes{mux: mux, huma: newAPI(mux), Services: s.routes.Services, checkEvery: time.Hour, writeTimeout: 50 * time.Millisecond})
	ended := make(chan struct{})
	x := s.open(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mux.ServeHTTP(w, r); close(ended) }), ana)
	x.want("ready")
	large := strings.Repeat("x", 1<<20)
	for n := range 100 {
		s.hub.Publish(live.Event{Key: fmt.Sprint(n), Data: jobs.Job{ID: large}})
		select {
		case <-ended:
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Error("the connection is still open")
}

// The stream of an admin has everything, so it ends when they are one no more.
func TestTheStreamOfAFormerAdmin(t *testing.T) {
	s, ana, _, _ := family(t)
	mux := http.NewServeMux()
	addJobs(&routes{mux: mux, huma: newAPI(mux), Services: s.routes.Services, checkEvery: 20 * time.Millisecond, writeTimeout: time.Second})
	x := s.open(mux, ana)
	x.want("ready")
	err := s.db.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), "UPDATE accounts SET role = 'member'")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := x.next(); e != nil {
		t.Errorf("got %v", e)
	}
}
