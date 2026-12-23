package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

type sample struct {
	List  []string   `json:"list"`
	Time  time.Time  `json:"time"`
	Later *time.Time `json:"later,omitempty"`
}

func TestAnswersThatEveryClientReads(t *testing.T) {
	east := time.FixedZone("", 2*60*60)
	for name, c := range map[string]struct{ in, want string }{
		"whole second": {"2026-12-24T01:02:03+02:00", "2026-12-23T23:02:03.000Z"},
		"nanoseconds":  {"2026-12-24T01:02:03.456789123+02:00", "2026-12-23T23:02:03.456Z"},
	} {
		t.Run(name, func(t *testing.T) {
			when, err := time.Parse(time.RFC3339Nano, c.in)
			if err != nil {
				t.Fatal(err)
			}
			when = when.In(east)
			var out bytes.Buffer
			if err := wireFormat().Marshal(&out, sample{Time: when, Later: &when}); err != nil {
				t.Fatal(err)
			}
			want := `{"list":[],"time":"` + c.want + `","later":"` + c.want + `"}`
			if out.String() != want {
				t.Errorf("got  %s\nwant %s", out.String(), want)
			}
		})
	}
}

func TestRequestsAndDescription(t *testing.T) {
	mux := http.NewServeMux()
	a := newAPI(mux)
	huma.Register(a, huma.Operation{OperationID: "sample", Method: http.MethodPost, Path: "/sample"},
		func(context.Context, *struct{ Body sample }) (*struct{ Body sample }, error) {
			return &struct{ Body sample }{}, nil
		})

	description, err := Description(a.OpenAPI())
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`"additionalProperties": false`, `"null"`} {
		if strings.Contains(string(description), bad) {
			t.Errorf("the description contains %s", bad)
		}
	}

	for body, want := range map[string]int{
		`{"list":[],"time":"2026-12-24T01:02:03Z"}`:         http.StatusOK,
		`{"list":[],"time":"2026-12-24T01:02:03Z","new":1}`: http.StatusUnprocessableEntity,
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/sample", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: status %d, want %d", body, rec.Code, want)
		}
	}
}

func TestDescriptionIsServed(t *testing.T) {
	mux := http.NewServeMux()
	o := Register(mux)
	want, err := Description(o)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/openapi.json", nil))
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) {
		t.Errorf("status %d, and not the same as the committed description", rec.Code)
	}
}
