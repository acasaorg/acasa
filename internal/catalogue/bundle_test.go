package catalogue

import "testing"

func TestLoadStarterBundleAndMultiVersionWarnings(t *testing.T) {
	bundle, err := LoadStarterBundle()
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Apps) < 5 {
		t.Fatalf("expected at least 5 starter apps, got %d", len(bundle.Apps))
	}
	var foundKuma *StoreApp
	for i := range bundle.Apps {
		a := &bundle.Apps[i]
		if a.App.ID == "" || a.ComposeYAML == "" || a.IconSVG == "" {
			t.Fatalf("incomplete starter app entry: %+v", a.App)
		}
		if a.App.ID == "uptime-kuma" {
			foundKuma = a
		}
	}
	if foundKuma == nil {
		t.Fatal("expected uptime-kuma in starter bundle")
	}
	pending := ChangesSince(foundKuma.Changelog, "2.5.12")
	if len(pending) != 1 || pending[0].Version != "2.5.13" || !HasBreakingChanges(pending) {
		t.Fatalf("unexpected pending changes for uptime-kuma: %+v", pending)
	}
	if len(ChangesSince(foundKuma.Changelog, "2.5.13")) != 0 {
		t.Fatal("expected zero pending changes when already on latest version")
	}
}
