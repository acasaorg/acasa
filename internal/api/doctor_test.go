package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func TestDoctorAndDiag(t *testing.T) {
	s, ana, ion, _ := family(t)

	for _, path := range []string{"/api/v1/doctor", "/api/v1/diag"} {
		if a := s.send(request{method: http.MethodGet, path: path}); a.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauthenticated: %d %s", path, a.Code, a.Body)
		}
		if a := s.send(request{method: http.MethodGet, path: path, token: ion}); a.Code != http.StatusForbidden {
			t.Fatalf("%s member: %d %s", path, a.Code, a.Body)
		}
	}

	a := s.send(request{method: http.MethodGet, path: "/api/v1/doctor", token: ana})
	if a.Code != http.StatusOK {
		t.Fatalf("doctor admin: %d %s", a.Code, a.Body)
	}
	var report DoctorReport
	if err := json.Unmarshal(a.Body.Bytes(), &report); err != nil {
		t.Fatalf("decode doctor: %v (%s)", err, a.Body)
	}
	if len(report.Checks) == 0 || report.Status == "" {
		t.Errorf("unexpected report: %+v", report)
	}

	b := s.send(request{method: http.MethodGet, path: "/api/v1/diag", token: ana})
	if b.Code != http.StatusOK {
		t.Fatalf("diag admin: %d %s", b.Code, b.Body)
	}
	if ct := b.Header().Get("Content-Type"); ct != "application/gzip" {
		t.Errorf("Content-Type = %q, want application/gzip", ct)
	}
	gz, err := gzip.NewReader(bytes.NewReader(b.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	seenDoctor := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar: %v", err)
		}
		if hdr.Name == "acasa-diag/doctor.json" {
			seenDoctor = true
		}
	}
	if !seenDoctor {
		t.Errorf("bundle did not contain acasa-diag/doctor.json")
	}
}
