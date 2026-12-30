package apps

import (
	"errors"
	"slices"
	"testing"
)

func TestParseAndFormatEnv(t *testing.T) {
	raw := "# comment\nTZ=Europe/Bucharest\nAPI_KEY=\"hello world\"\nEMPTY=\nTZ=UTC\n"
	entries, err := ParseEnv(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("got %d entries, want 3: %+v", len(entries), entries)
	}
	if entries[0].Key != "TZ" || entries[0].Value != "UTC" {
		t.Fatalf("expected last duplicate key to win: %+v", entries[0])
	}
	if entries[1].Key != "API_KEY" || entries[1].Value != "hello world" {
		t.Fatalf("unexpected quoted value: %+v", entries[1])
	}

	formatted := FormatEnv(entries)
	roundTrip, err := ParseEnv(formatted)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(roundTrip, entries) {
		t.Fatalf("round-trip mismatch:\ngot  %+v\nwant %+v", roundTrip, entries)
	}

	for _, bad := range []string{
		"APP_DATA=/etc\n",
		"DOCKER_HOST=tcp://1.2.3.4\n",
		"BAD-KEY=1\n",
		"MISSING_EQUALS\n",
	} {
		if _, err := ParseEnv(bad); !errors.Is(err, ErrInvalidEnv) {
			t.Errorf("ParseEnv(%q): got %v, want ErrInvalidEnv", bad, err)
		}
	}
}

func TestInspectCustomComposeMergesOverridesAndDetectsCapabilities(t *testing.T) {
	base := `
services:
  app:
    image: ghcr.io/example/demo:1.2.0
    environment:
      TZ: ${TZ}
    volumes:
      - ${APP_DATA}/data:/data
`
	override := `
services:
  app:
    privileged: true
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
    ports:
      - "8088:80"
`
	report, err := InspectCustomCompose(t.Context(), "demo", []ComposeFile{
		{Name: "compose.yaml", Content: base},
		{Name: "compose.override.yaml", Content: override},
	}, map[string]string{"TZ": "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(report.Services, []string{"app"}) {
		t.Fatalf("unexpected services: %+v", report.Services)
	}
	if !slices.Equal(report.Images, []string{"ghcr.io/example/demo:1.2.0"}) {
		t.Fatalf("unexpected images: %+v", report.Images)
	}
	kinds := map[string]bool{}
	for _, w := range report.Warnings {
		kinds[w.Kind] = true
	}
	for _, want := range []string{"privileged", "docker_socket", "published_port"} {
		if !kinds[want] {
			t.Errorf("expected capability warning %q, got %+v", want, report.Warnings)
		}
	}

	// Reject traversal filenames and missing base compose.yaml.
	if _, err := InspectCustomCompose(t.Context(), "demo", []ComposeFile{
		{Name: "../evil.yaml", Content: base},
	}, nil); !errors.Is(err, ErrInvalidComposeStack) {
		t.Fatalf("expected ErrInvalidComposeStack for traversal name, got %v", err)
	}
}
