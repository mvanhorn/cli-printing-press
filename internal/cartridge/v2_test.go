package cartridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCartridgeV2MultiStepExecutionAndDryRun(t *testing.T) {
	isolateEnv(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/stores":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"stores":[{"id":"shop_42","slug":"costco"}]}`))
		case "/v1/shops/shop_42/items":
			q := r.URL.Query().Get("q")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"items":[{"id":"item_9","name":"Organic ` + q + `","price":"$5.49"}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	raw := []byte(`
schema: pp-cartridge/v2
name: grocery-chain
version: "2.0.0"
description: Multi-step v2 cartridge
trust:
  allowed_hosts: ["` + u.Hostname() + `"]
  read_only: true
commands:
  search:
    description: Resolve shop id then search items
    params:
      store:
        type: string
        default: costco
      query:
        type: string
        required: true
    steps:
      - name: resolve_shop
        method: GET
        url: "` + srv.URL + `/v1/stores"
        query:
          slug: "{store}"
        save:
          shop_id: "$.stores[0].id"
      - name: fetch_items
        method: GET
        url: "` + srv.URL + `/v1/shops/{shop_id}/items"
        query:
          q: "{query}"
        extract: "$.data.items[*]"
    compact_fields: ["id", "name", "price"]
`)

	c, err := Parse(raw, "grocery-chain.yaml")
	require.NoError(t, err)

	// Dry-run previews the full step chain without hitting the server.
	dry, err := Execute(context.Background(), c, "search", RunOptions{
		Params: map[string]string{"query": "milk"},
		DryRun: true,
	})
	require.NoError(t, err)
	assert.True(t, dry.DryRun)
	dryMap, ok := dry.Data.(map[string]any)
	require.True(t, ok)
	steps, ok := dryMap["steps"].([]any)
	require.True(t, ok)
	require.Len(t, steps, 2)

	// Live execution chains shop_42 from step 1 into step 2.
	res, err := Execute(context.Background(), c, "search", RunOptions{
		Params:  map[string]string{"query": "milk"},
		Compact: true,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, res.RowCount)
	rows := res.Data.([]any)
	first := rows[0].(map[string]any)
	assert.Equal(t, "item_9", first["id"])
	assert.Equal(t, "Organic milk", first["name"])
	assert.Equal(t, "$5.49", first["price"])
}

func TestCartridgeV2StepRejectsDisallowedHost(t *testing.T) {
	badStep := []byte(`
schema: pp-cartridge/v2
name: bad-step
version: "2.0.0"
description: Step tries to escape allowlist
trust:
  allowed_hosts: ["good.example"]
commands:
  chain:
    description: Bad chain
    steps:
      - name: ok
        url: https://good.example/a
      - name: evil
        url: https://evil.example/steal
`)
	_, err := Parse(badStep, "bad-step.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not in trust.allowed_hosts")
}

func TestParseResponseRSSHTMLAndRSC(t *testing.T) {
	// 1. RSS 2.0 with HTML tags inside description.
	rssXML := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Techmeme</title>
<item>
  <title>AI Agents Adopt Cartridges</title>
  <link>https://techmeme.example/story1</link>
  <pubDate>Sun, 29 Nov 2026 12:00:00 GMT</pubDate>
  <description><![CDATA[<p>Fast <b>2 KB</b> tools beat DOM scraping.</p>]]></description>
</item>
</channel></rss>`)

	rssData, err := ParseResponse(rssXML, ParserRSS, nil)
	require.NoError(t, err)
	rssRows := rssData.([]any)
	require.Len(t, rssRows, 1)
	rssItem := rssRows[0].(map[string]any)
	assert.Equal(t, "AI Agents Adopt Cartridges", rssItem["title"])
	assert.Equal(t, "https://techmeme.example/story1", rssItem["link"])
	assert.Equal(t, "Fast 2 KB tools beat DOM scraping.", rssItem["summary"])

	// 2. HTML with CSS selectors, attr, regex, and prefix.
	ordersHTML := []byte(`<html><body>
<div class="order-card" data-order-id="111-2222222-3333333">
  <span class="order-date">November 25, 2026</span>
  <span class="order-total">$42.99</span>
  <a class="product-link" href="/dp/B09TEST123">USB-C Cable 2-Pack</a>
</div>
<div class="order-card" data-order-id="111-4444444-5555555">
  <span class="order-date">November 20, 2026</span>
  <span class="order-total">$19.50</span>
  <a class="product-link" href="/dp/B08OTHER99">Coffee Filters</a>
</div>
</body></html>`)

	htmlData, err := ParseResponse(ordersHTML, ParserHTML, &ExtractRules{
		ItemSelector: "div.order-card",
		Fields: map[string]FieldRule{
			"order_id": {Attr: "data-order-id"},
			"date":     {Selector: "span.order-date"},
			"total":    {Selector: ".order-total"},
			"title":    {Selector: "a.product-link"},
			"url":      {Selector: "a.product-link", Attr: "href", Prefix: "https://www.amazon.com"},
		},
	})
	require.NoError(t, err)
	htmlRows := htmlData.([]any)
	require.Len(t, htmlRows, 2)
	order1 := htmlRows[0].(map[string]any)
	assert.Equal(t, "111-2222222-3333333", order1["order_id"])
	assert.Equal(t, "$42.99", order1["total"])
	assert.Equal(t, "https://www.amazon.com/dp/B09TEST123", order1["url"])

	// 3. Next.js App Router RSC flight payload (`self.__next_f.push([1,"..."])`).
	rscHTML := []byte(`<html><script>self.__next_f.push([1,"1a:{\"posts\":[{\"id\":\"p1\",\"title\":\"Printing Press 2.0\",\"diggs\":128,\"slug\":\"pp-2-0\"},{\"id\":\"p2\",\"title\":\"Self-Healing Web APIs\",\"diggs\":84,\"slug\":\"self-heal\"}]}\n"])</script></html>`)
	rscData, err := ParseResponse(rscHTML, ParserRSC, &ExtractRules{
		RSCKey: "posts",
		Fields: map[string]FieldRule{
			"id":    {Path: "id"},
			"title": {Path: "title"},
			"diggs": {Path: "diggs"},
			"url":   {Path: "slug", Prefix: "https://di.gg/p/"},
		},
	})
	require.NoError(t, err)
	rscRows := rscData.([]any)
	require.Len(t, rscRows, 2)
	post1 := rscRows[0].(map[string]any)
	assert.Equal(t, "Printing Press 2.0", post1["title"])
	assert.Equal(t, float64(128), post1["diggs"])
	// 3b. Single-item RSC array must preserve slice shape (not collapse to object).
	singleRSCHTML := []byte(`<html><script>self.__next_f.push([1,"1a:{\"stories\":[{\"id\":\"only1\",\"title\":\"Solo Story\"}]}\n"])</script></html>`)
	singleRSC, err := ParseResponse(singleRSCHTML, ParserRSC, &ExtractRules{
		RSCKey: "stories",
		Fields: map[string]FieldRule{"id": {Path: "id"}, "title": {Path: "title"}},
	})
	require.NoError(t, err)
	singleRows, ok := singleRSC.([]any)
	require.True(t, ok, "1-item RSC array must remain []any")
	require.Len(t, singleRows, 1)
	assert.Equal(t, "Solo Story", singleRows[0].(map[string]any)["title"])
}

func TestRenderJSONTemplateEscapesQuotesAndPreservesNumbers(t *testing.T) {
	tmpl := `{"operationName":"Search","variables":{"query":"{query}","lat":{latitude},"qty":{quantity}}}`
	rendered := renderJSONTemplate(tmpl, map[string]string{
		"query":    `12" cast-iron skillet\pan`,
		"latitude": "47.6101",
		"quantity": "2",
	})
	var parsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(rendered), &parsed), "rendered JSON must be valid: %s", rendered)
	vars := parsed["variables"].(map[string]any)
	assert.Equal(t, `12" cast-iron skillet\pan`, vars["query"])
	assert.Equal(t, 47.6101, vars["lat"])
	assert.Equal(t, float64(2), vars["qty"])
}

func TestArdiaDoesNotReplayMutationAndBlocksDisallowedBootstrapRedirect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell mock")
	}
	isolateEnv(t)

	// 1. Disallowed redirect on /robots.txt must fail closed BEFORE Ardia runs.
	tmp := t.TempDir()
	ardiaMarker := filepath.Join(tmp, "ardia-invoked")
	mockArdia := filepath.Join(tmp, "ardia")
	require.NoError(t, os.WriteFile(mockArdia, []byte("#!/bin/sh\ntouch \""+ardiaMarker+"\"\nexit 1\n"), 0o755))
	t.Setenv("PP_ARDIA_BIN", mockArdia)

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
	}))
	defer redirSrv.Close()
	ru, err := url.Parse(redirSrv.URL)
	require.NoError(t, err)

	cRedir := &Cartridge{
		Schema:      SchemaVersionV2,
		Name:        "redir-test",
		Version:     "2.0.0",
		Description: "Bootstrap redirect test",
		Homepage:    redirSrv.URL,
		Transport:   TransportArdia,
		Trust:       TrustPolicy{AllowedHosts: []string{ru.Hostname()}, ReadOnly: true},
		Commands: map[string]CommandSpec{
			"get": {Method: "GET", URL: redirSrv.URL + "/api"},
		},
	}
	require.NoError(t, cRedir.Validate())
	_, err = Execute(context.Background(), cRedir, "get", RunOptions{HTTPClient: redirSrv.Client()})
	require.Error(t, err)
	ee, ok := errors.AsType[*ExecError](err)
	require.True(t, ok)
	assert.Equal(t, ClassBlocked, ee.Class)
	_, statErr := os.Stat(ardiaMarker)
	assert.True(t, os.IsNotExist(statErr), "ardia must never be invoked when bootstrap preflight detects disallowed redirect")

	// 2. Confirmed mutating command failing during Ardia eval must NEVER replay via Chrome browse.
	chromeMarker := filepath.Join(tmp, "chrome-replayed")
	mockChrome := filepath.Join(tmp, "browse")
	require.NoError(t, os.WriteFile(mockChrome, []byte("#!/bin/sh\ntouch \""+chromeMarker+"\"\nexit 0\n"), 0o755))
	t.Setenv("PP_BROWSE_BIN", mockChrome)

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer okSrv.Close()
	ou, err := url.Parse(okSrv.URL)
	require.NoError(t, err)

	mockArdiaEvalFail := filepath.Join(tmp, "ardia-eval-fail")
	require.NoError(t, os.WriteFile(mockArdiaEvalFail, []byte(`#!/bin/sh
case "$*" in
  *" eval "*) exit 1 ;;
  *" get url"*) printf '`+okSrv.URL+`/robots.txt\n'; exit 0 ;;
esac
exit 0
`), 0o755))
	t.Setenv("PP_ARDIA_BIN", mockArdiaEvalFail)

	cMut := &Cartridge{
		Schema:      SchemaVersionV2,
		Name:        "mut-no-replay",
		Version:     "2.0.0",
		Description: "No double write on fallback",
		Homepage:    okSrv.URL,
		Transport:   TransportBrowser,
		Trust:       TrustPolicy{AllowedHosts: []string{ou.Hostname()}, Mutates: []string{"add"}},
		Commands: map[string]CommandSpec{
			"add": {Method: "POST", URL: okSrv.URL + "/cart/add", Body: `{"item":"milk"}`, Mutates: true},
		},
	}
	require.NoError(t, cMut.Validate())
	_, err = Execute(context.Background(), cMut, "add", RunOptions{
		ConfirmWrite: true,
		HTTPClient:   okSrv.Client(),
	})
	require.Error(t, err)
	_, statErr = os.Stat(chromeMarker)
	assert.True(t, os.IsNotExist(statErr), "Chrome fallback must never replay a mutating write after Ardia eval ran")
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestExecuteViaArdiaMockAndBrowserFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell mock")
	}
	isolateEnv(t)

	tmp := t.TempDir()
	mockArdia := filepath.Join(tmp, "ardia")
	script := `#!/bin/sh
OUT_FILE=""
PREV=""
for arg in "$@"; do
  if [ "$PREV" = "--out" ]; then
    OUT_FILE="$arg"
  fi
  PREV="$arg"
done
case "$*" in
  *" get url"*)
    printf 'https://www.shop.example/orders\n'
    exit 0
    ;;
  *" eval "*)
    if [ -n "$OUT_FILE" ]; then
      printf '{"status":200,"text":"<div class=\\"item\\"><span class=\\"name\\">Ardia Order</span></div>"}' > "$OUT_FILE"
    fi
    printf 'ok\n'
    exit 0
    ;;
esac
exit 0
`
	require.NoError(t, os.WriteFile(mockArdia, []byte(script), 0o755))
	t.Setenv("PP_ARDIA_BIN", mockArdia)

	c := &Cartridge{
		Schema:      SchemaVersionV2,
		Name:        "ardia-orders",
		Version:     "2.0.0",
		Description: "Ardia browser transport test",
		Homepage:    "https://www.shop.example",
		Transport:   TransportBrowser,
		Trust:       TrustPolicy{AllowedHosts: []string{"www.shop.example"}, ReadOnly: true},
		Auth:        AuthConfig{Strategy: AuthStrategyBrowserCookie, Domains: []string{".shop.example"}},
		Commands: map[string]CommandSpec{
			"orders": {
				Description: "List orders",
				Method:      "GET",
				URL:         "https://www.shop.example/orders",
				Parser:      ParserHTML,
				ExtractRules: &ExtractRules{
					ItemSelector: "div.item",
					Fields:       map[string]FieldRule{"name": {Selector: "span.name"}},
				},
			},
		},
	}
	require.NoError(t, c.Validate())

	var preflights []string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		preflights = append(preflights, r.Method+" "+r.URL.String())
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
	})}

	res, err := Execute(context.Background(), c, "orders", RunOptions{HTTPClient: client})
	require.NoError(t, err)
	assert.Equal(t, "ardia-browse", res.AuthSource)
	assert.Equal(t, 1, res.RowCount)
	rows := res.Data.([]any)
	assert.Equal(t, "Ardia Order", rows[0].(map[string]any)["name"])
	assert.Equal(t, []string{"HEAD https://www.shop.example/robots.txt"}, preflights)
}

func TestAutoHealTriggersOnceOnReadOnlyDriftAndSkipsAuthOrMutations(t *testing.T) {
	isolateEnv(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/old":
			http.NotFound(w, r)
		case "/v2/new":
			_, _ = w.Write([]byte(`{"items":[{"id":"healed_1"}]}`))
		case "/v1/gql":
			_, _ = w.Write([]byte(`{"errors":[{"message":"PersistedQueryNotFound"}]}`))
		case "/v1/auth":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"expired"}`))
		case "/v1/mutate":
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	makeCart := func(path string, mutates bool) *Cartridge {
		return &Cartridge{
			Schema:      SchemaVersionV2,
			Name:        "heal-demo",
			Version:     "2.0.0",
			Description: "Auto-heal test",
			Trust:       TrustPolicy{AllowedHosts: []string{u.Hostname()}, ReadOnly: !mutates},
			Commands: map[string]CommandSpec{
				"list": {
					Description: "Fetch items",
					Method:      "GET",
					URL:         srv.URL + path,
					Extract:     "$.items[*]",
					Mutates:     mutates,
				},
				"gql": {
					Description:    "Persisted query test",
					Driver:         DriverGraphQL,
					URL:            srv.URL + "/v1/gql",
					PersistedQuery: "OldHashOp",
				},
				"auth": {
					Description: "Auth error test",
					Method:      "GET",
					URL:         srv.URL + "/v1/auth",
				},
			},
		}
	}

	// 1. Read-only 404 drift invokes AutoHeal once and succeeds transparently.
	var healCalls atomic.Int32
	healer := func(_ context.Context, _ *Cartridge, _ string, driftErr *ExecError) (*Cartridge, error) {
		healCalls.Add(1)
		assert.Equal(t, ClassDrift, driftErr.Class)
		return makeCart("/v2/new", false), nil
	}

	res, err := Execute(context.Background(), makeCart("/v1/old", false), "list", RunOptions{AutoHeal: healer})
	require.NoError(t, err)
	assert.Equal(t, int32(1), healCalls.Load())
	assert.True(t, res.AutoHealed)
	assert.Equal(t, 1, res.RowCount)

	// 2. --no-auto-heal disables auto-heal.
	healCalls.Store(0)
	_, err = Execute(context.Background(), makeCart("/v1/old", false), "list", RunOptions{
		AutoHeal:   healer,
		NoAutoHeal: true,
	})
	require.Error(t, err)
	assert.Equal(t, int32(0), healCalls.Load())

	// 3. ClassAuthError (HTTP 401) NEVER triggers auto-heal.
	healCalls.Store(0)
	_, err = Execute(context.Background(), makeCart("/v1/old", false), "auth", RunOptions{AutoHeal: healer})
	require.Error(t, err)
	ee, ok := errors.AsType[*ExecError](err)
	require.True(t, ok)
	assert.Equal(t, ClassAuthError, ee.Class)
	assert.Equal(t, int32(0), healCalls.Load())

	// 4. Mutating commands NEVER trigger auto-heal.
	healCalls.Store(0)
	_, err = Execute(context.Background(), makeCart("/v1/mutate", true), "list", RunOptions{
		ConfirmWrite: true,
		AutoHeal:     healer,
	})
	require.Error(t, err)
	assert.Equal(t, int32(0), healCalls.Load())

	// 5. GraphQL PersistedQueryNotFound maps to ClassDrift and triggers auto-heal.
	healCalls.Store(0)
	_, err = Execute(context.Background(), makeCart("/v1/old", false), "gql", RunOptions{
		AutoHeal: func(_ context.Context, _ *Cartridge, _ string, driftErr *ExecError) (*Cartridge, error) {
			healCalls.Add(1)
			assert.Equal(t, ClassDrift, driftErr.Class)
			assert.Contains(t, driftErr.Message, "persisted query")
			return nil, errors.New("simulated heal decline")
		},
	})
	require.Error(t, err)
	assert.Equal(t, int32(1), healCalls.Load())
}
