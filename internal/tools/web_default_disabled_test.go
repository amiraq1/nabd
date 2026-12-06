package tools

import (
	"testing"
)

// F-02: README documents the exact provider names accepted by
// NABD_WEB_SEARCH. Registration for the empty/"off" default is covered by
// TestWebToolsDisabledByDefault and TestWebConfigFailClosed in web_test.go;
// this test pins the documented name list so a reader can trust the table.
func TestWebProviderNamesMatchDocs(t *testing.T) {
	providerEnvKeys := []string{
		WebSearchProviderEnv, WebBraveAPIKeyEnv, WebTavilyAPIKeyEnv,
		WebSearXNGURLEnv, WebFirecrawlAPIKeyEnv, WebFirecrawlAPIKeyFileEnv,
		WebFirecrawlBaseURLEnv,
	}

	cases := []struct {
		provider string
		env      map[string]string
	}{
		{"brave", map[string]string{WebBraveAPIKeyEnv: "brave-test-key-1234"}},
		{"tavily", map[string]string{WebTavilyAPIKeyEnv: "tavily-test-key-1234"}},
		{"searxng", map[string]string{WebSearXNGURLEnv: "https://search.example.com"}},
		{"firecrawl", map[string]string{WebFirecrawlAPIKeyEnv: "fc-test-key-1234"}},
	}
	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			for _, key := range providerEnvKeys {
				t.Setenv(key, "")
			}
			t.Setenv(WebSearchProviderEnv, tc.provider)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := LoadWebConfigFromEnv()
			if err != nil {
				t.Fatalf("%s rejected although README lists it: %v", tc.provider, err)
			}
			if cfg == nil || cfg.Provider != tc.provider {
				t.Fatalf("%s config = %+v", tc.provider, cfg)
			}
			if cfg.APIKey.raw() == "" && tc.provider != "searxng" {
				t.Fatalf("%s did not capture a key", tc.provider)
			}
		})
	}

	// A provider absent from the documented list must fail closed.
	for _, key := range providerEnvKeys {
		t.Setenv(key, "")
	}
	t.Setenv(WebSearchProviderEnv, "bing")
	if _, err := LoadWebConfigFromEnv(); err == nil {
		t.Fatal("undocumented provider accepted")
	}
}
