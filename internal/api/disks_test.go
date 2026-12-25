package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acasaorg/acasa/internal/storage"
)

func TestDisks(t *testing.T) {
	s, ana, ion, _ := family(t)
	ask := func(token string, list func(context.Context) ([]storage.Disk, error)) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		Register(mux, Services{Accounts: s.routes.Accounts, Disks: list})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/disks", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		Protect(mux).ServeHTTP(rec, req)
		return rec
	}

	a := ask(ana, storage.Example)
	var got Disks
	if err := json.Unmarshal(a.Body.Bytes(), &got); err != nil || a.Code != http.StatusOK || len(got.Disks) != 7 {
		t.Fatalf("%d %s", a.Code, a.Body)
	}
	if d := got.Disks[1]; d.Use != "pool" || d.Pool != "zfs" || d.Contents[0].Label != "tank" || d.SizeBytes != 4e12 {
		t.Errorf("got %+v", d)
	}
	if d := got.Disks[4]; d.Use != "in_use" || !d.Unclear || d.Contents == nil {
		t.Errorf("got %+v", d)
	}

	if a := ask(ion, storage.Example); a.Code != http.StatusForbidden {
		t.Errorf("a member gets %d %s", a.Code, a.Body)
	}
	none := func(context.Context) ([]storage.Disk, error) { return nil, nil }
	if a := ask(ana, none); a.Code != http.StatusOK || a.Body.String() != `{"disks":[]}` {
		t.Errorf("without disks: %d %s", a.Code, a.Body)
	}
	broken := func(context.Context) ([]storage.Disk, error) { return nil, errors.New("lsblk: secret detail") }
	if a := ask(ana, broken); a.Code != http.StatusInternalServerError || a.Body.String() != `{"code":"internal_error"}` {
		t.Errorf("lsblk fails: %d %q", a.Code, a.Body)
	}
}
