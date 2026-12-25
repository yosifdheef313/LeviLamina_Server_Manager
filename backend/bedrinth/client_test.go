package bedrinth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseIndexPayload_V5Schema(t *testing.T) {
	sample := []byte(`{
		"url": "https://levimc.org/mods/",
		"stats": {"projects": 2, "authors": 2, "versions": 10},
		"mods": [
			{
				"id": "github.com/LiteLDev/LeviOptimize",
				"name": "LeviOptimize",
				"description": "Server performance optimizer",
				"owner": "LiteLDev",
				"logo": "https://example.com/logo.png",
				"tags": ["optimization", "platform:levilamina"],
				"side": ["server", "client"],
				"platform": ["win-x64"],
				"gameVersions": ["1.26.60"],
				"deps": {"github.com/LiteLDev/LeviLamina": ">=26.60.0"},
				"kinds": ["mod"],
				"stars": 66,
				"downloads": 5000,
				"license": "GPL-3.0",
				"updated": "2026-12-01T00:00:00Z",
				"url": "https://levimc.org/mods/github.com/LiteLDev/LeviOptimize/",
				"json": "https://levimc.org/api/v5/mods/github.com/LiteLDev/LeviOptimize/index.json"
			},
			{
				"id": "github.com/Example/ClientOnly",
				"name": "ClientOnly",
				"description": "HUD mod",
				"owner": "Example",
				"tags": ["hud"],
				"side": ["client"],
				"platform": ["android"],
				"kinds": ["mod"],
				"stars": 10
			}
		]
	}`)

	pkgs, err := parseIndexPayload(sample)
	if err != nil {
		t.Fatalf("parseIndexPayload failed: %v", err)
	}
	if len(pkgs) != 2 {
		t.Fatalf("expected 2 packages, got %d", len(pkgs))
	}
	if pkgs[0].Tooth != "github.com/LiteLDev/LeviOptimize" || pkgs[0].Stars != 66 || pkgs[0].Downloads != 5000 {
		t.Fatalf("unexpected first package: %+v", pkgs[0])
	}
	if pkgs[0].ProjectURL != "https://levimc.org/mods/github.com/LiteLDev/LeviOptimize/" {
		t.Fatalf("unexpected project URL: %s", pkgs[0].ProjectURL)
	}
}

func TestParseIndexPayload_LegacySchema(t *testing.T) {
	sample := []byte(`{
		"format_version": 2,
		"packages": {
			"github.com/LiteLDev/LegacyMod": {
				"stargazer_count": 12,
				"updated_at": "2026-01-01T00:00:00Z",
				"info": {"name": "LegacyMod", "description": "Old format", "tags": ["mod"]},
				"variants": {"default": {"versions": ["1.0.0", "1.2.0"]}}
			}
		}
	}`)

	pkgs, err := parseIndexPayload(sample)
	if err != nil {
		t.Fatalf("legacy parse failed: %v", err)
	}
	if len(pkgs) != 1 || pkgs[0].Versions[0] != "1.2.0" {
		t.Fatalf("unexpected legacy parse result: %+v", pkgs)
	}
}

func TestFetchFromNetwork_MockServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"mods":[{"id":"github.com/a/b","name":"ModB","description":"Test","tags":["mod"],"side":["server"],"platform":["win-x64"],"stars":5}]}`))
	}))
	defer srv.Close()

	c := NewBedrinthClient(nil)
	c.indexURL = srv.URL
	pkgs, err := c.fetchFromNetwork()
	if err != nil {
		t.Fatalf("fetchFromNetwork failed: %v", err)
	}
	if len(pkgs) != 1 || pkgs[0].Name != "ModB" {
		t.Fatalf("unexpected fetched packages: %+v", pkgs)
	}
}

func TestGetPackages_LiveIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live network test in short mode")
	}
	c := NewBedrinthClient(nil)
	pkgs, err := c.ForceRefresh()
	if err != nil {
		t.Fatalf("live Bedrinth v5 fetch failed: %v", err)
	}
	if len(pkgs) < 10 {
		t.Fatalf("expected many live packages, got %d", len(pkgs))
	}
	t.Logf("Fetched %d live Bedrinth v5 packages; top=%s (%d stars)", len(pkgs), pkgs[0].Name, pkgs[0].Stars)
}
