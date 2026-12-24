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
	for name, c := range map[string]struct {
		in    string
		years int
		want  string
	}{
		"whole second":  {"2026-12-24T01:02:03+02:00", 0, "2026-12-23T23:02:03.000Z"},
		"nanoseconds":   {"2026-12-24T01:02:03.456789123+02:00", 0, "2026-12-23T23:02:03.456Z"},
		"far future":    {"2026-12-24T01:02:03+02:00", 9000, "9999-12-31T23:59:59.000Z"},
		"before year 1": {"2026-12-24T01:02:03+02:00", -3000, "0001-01-01T00:00:00.000Z"},
	} {
		t.Run(name, func(t *testing.T) {
			when, err := time.Parse(time.RFC3339Nano, c.in)
			if err != nil {
				t.Fatal(err)
			}
			when = when.In(east).AddDate(c.years, 0, 0)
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
		func(context.Context, *struct {
			Body sample
		},
		) (*struct{ Body sample }, error) {
			return &struct{ Body sample }{sample{Later: &time.Time{}}}, nil
		})
	huma.Register(a, huma.Operation{OperationID: "names", Method: http.MethodGet, Path: "/names"},
		func(context.Context, *struct {
			Page int `query:"page"`
		},
		) (*struct{ Body sample }, error) {
			return &struct{ Body sample }{sample{List: []string{"caf\xe9.jpg", "b.jpg"}}}, nil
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

	const zero = `"0001-01-01T00:00:00.000Z"`
	for _, c := range []struct {
		method, url, body string
		status            int
		want              string
	}{
		{"POST", "/sample", `{"list":[],"time":"2026-12-24T01:02:03Z"}`, 200, `{"list":[],"time":` + zero + `,"later":` + zero + `}`},
		{"POST", "/sample", `{"list":[],"time":"2026-12-24T01:02:03Z","new":1}`, 422, "unexpected property"},
		{"GET", "/names", "", 200, "[\"caf\uFFFD.jpg\",\"b.jpg\"]"},
		{"GET", "/names?page=%ff", "", 422, `{"code":"bad_request","details":["query.page: invalid integer"]}`},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), c.method, c.url, strings.NewReader(c.body))
		req.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(rec, req)
		if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s %s %s: status %d, body %s", c.method, c.url, c.body, rec.Code, rec.Body)
		}
	}
}

func TestDescriptionIsServed(t *testing.T) {
	mux := http.NewServeMux()
	o := Register(mux, Services{})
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
