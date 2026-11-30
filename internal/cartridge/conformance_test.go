package cartridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCrossLanguageConformanceFixtures(t *testing.T) {
	isolateEnv(t)

	fixturePath := filepath.Join("..", "..", "testdata", "cartridge-conformance", "fixtures.json")
	raw, err := os.ReadFile(fixturePath)
	require.NoError(t, err)

	var fix struct {
		HostAllowlist []struct {
			Host    string   `json:"host"`
			Allowed []string `json:"allowed"`
			Want    bool     `json:"want"`
		} `json:"host_allowlist"`
		RSSFixture struct {
			Raw           string         `json:"raw"`
			ExpectedCount int            `json:"expected_count"`
			ExpectedFirst map[string]any `json:"expected_first"`
		} `json:"rss_fixture"`
		HTMLFixture struct {
			Raw           string         `json:"raw"`
			Rules         ExtractRules   `json:"rules"`
			ExpectedCount int            `json:"expected_count"`
			ExpectedFirst map[string]any `json:"expected_first"`
		} `json:"html_fixture"`
		RSCFixture struct {
			Raw           string         `json:"raw"`
			Rules         ExtractRules   `json:"rules"`
			ExpectedCount int            `json:"expected_count"`
			ExpectedFirst map[string]any `json:"expected_first"`
		} `json:"rsc_fixture"`
		NamedRegexFixture struct {
			Raw           string         `json:"raw"`
			Rules         ExtractRules   `json:"rules"`
			ExpectedCount int            `json:"expected_count"`
			ExpectedFirst map[string]any `json:"expected_first"`
		} `json:"named_regex_fixture"`
		MultistepCartridge Cartridge `json:"multistep_cartridge"`
	}
	require.NoError(t, json.Unmarshal(raw, &fix))

	for _, tc := range fix.HostAllowlist {
		c := &Cartridge{Trust: TrustPolicy{AllowedHosts: tc.Allowed}}
		assert.Equal(t, tc.Want, c.HostAllowed(tc.Host), "host=%s allowed=%v", tc.Host, tc.Allowed)
	}

	rssOut, err := ParseResponse([]byte(fix.RSSFixture.Raw), ParserRSS, nil)
	require.NoError(t, err)
	rssRows := rssOut.([]any)
	require.Len(t, rssRows, fix.RSSFixture.ExpectedCount)
	for k, v := range fix.RSSFixture.ExpectedFirst {
		assert.Equal(t, v, rssRows[0].(map[string]any)[k])
	}

	htmlOut, err := ParseResponse([]byte(fix.HTMLFixture.Raw), ParserHTML, &fix.HTMLFixture.Rules)
	require.NoError(t, err)
	htmlRows := htmlOut.([]any)
	require.Len(t, htmlRows, fix.HTMLFixture.ExpectedCount)
	for k, v := range fix.HTMLFixture.ExpectedFirst {
		assert.Equal(t, v, htmlRows[0].(map[string]any)[k])
	}

	rscOut, err := ParseResponse([]byte(fix.RSCFixture.Raw), ParserRSC, &fix.RSCFixture.Rules)
	require.NoError(t, err)
	rscRows := rscOut.([]any)
	require.Len(t, rscRows, fix.RSCFixture.ExpectedCount)
	for k, v := range fix.RSCFixture.ExpectedFirst {
		assert.Equal(t, v, rscRows[0].(map[string]any)[k])
	}

	regexOut, err := ParseResponse([]byte(fix.NamedRegexFixture.Raw), ParserText, &fix.NamedRegexFixture.Rules)
	require.NoError(t, err)
	regexRows := regexOut.([]any)
	require.Len(t, regexRows, fix.NamedRegexFixture.ExpectedCount)
	for k, v := range fix.NamedRegexFixture.ExpectedFirst {
		assert.Equal(t, v, regexRows[0].(map[string]any)[k])
	}

	// Verify the shared multi-step Cartridge fixture against a local test server.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/stores/costco":
			_, _ = w.Write([]byte(`{"shop":{"id":"shop_99"},"meta":"loc=408"}`))
		case "/shops/shop_99/items":
			assert.Equal(t, "408", r.URL.Query().Get("loc"))
			assert.Equal(t, "milk", r.URL.Query().Get("q"))
			_, _ = w.Write([]byte(`{"data":{"items":[{"id":"i1","name":"Organic Milk","pricing":{"display":"$5.49"},"noise":"skip"}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	srvURL, err := url.Parse(srv.URL)
	require.NoError(t, err)

	cart := fix.MultistepCartridge
	cart.Trust.AllowedHosts = []string{srvURL.Hostname()}
	searchCmd := cart.Commands["search"]
	for i := range searchCmd.Steps {
		searchCmd.Steps[i].URL = strings.ReplaceAll(searchCmd.Steps[i].URL, "https://api.shop.test", srv.URL)
	}
	cart.Commands["search"] = searchCmd
	addCmd := cart.Commands["add"]
	addCmd.URL = strings.ReplaceAll(addCmd.URL, "https://api.shop.test", srv.URL)
	cart.Commands["add"] = addCmd
	require.NoError(t, cart.Validate())

	res, err := Execute(context.Background(), &cart, "search", RunOptions{
		Params:  map[string]string{"q": "2% milk"},
		Compact: true,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, res.RowCount)
	first := res.Data.([]any)[0].(map[string]any)
	assert.Equal(t, "i1", first["id"])
	assert.Equal(t, "Organic Milk", first["name"])
	assert.Equal(t, "$5.49", first["price"])
	assert.NotContains(t, first, "noise")
}
