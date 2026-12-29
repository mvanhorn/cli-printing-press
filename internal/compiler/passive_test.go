package compiler

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompileFromTraceFileProducesV2CartridgeAndStripsSecrets(t *testing.T) {
	trace := PassiveTrace{
		PageURL: "https://shop.example.com/orders?access_token=PAGE_SECRET_TOKEN",
		Entries: []PassiveTraceEntry{
			{
				Method:        "GET",
				URL:           "https://www.google-analytics.com/g/collect?tid=G-123",
				Status:        200,
				ContentType:   "application/json",
				ResponseBody:  `{"ok":true}`,
				Authenticated: false,
			},
			{
				Method:        "GET",
				URL:           "https://api.shop.example.com/v1/orders?limit=10&api_key=SECRET_SHOULD_STRIP",
				Status:        200,
				ContentType:   "application/json",
				ResponseBody:  `{"orders":[{"id":"o1"}]}`,
				Authenticated: true,
			},
			{
				Method:        "POST",
				URL:           "https://api.shop.example.com/graphql",
				Status:        200,
				ContentType:   "application/json",
				RequestBody:   `{"operationName":"RecentCarts","variables":{"store":"costco","api_key":"BODY_SECRET"},"extensions":{"persistedQuery":{"version":1,"sha256Hash":"abc123hash"}}}`,
				ResponseBody:  `{"data":{"carts":[]}}`,
				Authenticated: true,
			},
		},
	}

	raw, err := json.Marshal(trace)
	require.NoError(t, err)
	tracePath := filepath.Join(t.TempDir(), "trace.json")
	require.NoError(t, os.WriteFile(tracePath, raw, 0o600))

	res, err := CompileFromTraceFile(tracePath, "shop-orders")
	require.NoError(t, err)
	require.NotNil(t, res.Cartridge)
	assert.Equal(t, cartridge.SchemaVersionV2, res.Cartridge.Schema)
	assert.Equal(t, "shop-orders", res.Cartridge.Name)
	assert.Equal(t, cartridge.TransportBrowser, res.Cartridge.Transport)
	assert.Equal(t, cartridge.AuthStrategyBrowserCookie, res.Cartridge.Auth.Strategy)
	assert.NotContains(t, res.AllowedHosts, "www.google-analytics.com")
	assert.Contains(t, res.AllowedHosts, "api.shop.example.com")
	assert.NotContains(t, string(res.YAMLBytes), "SECRET_SHOULD_STRIP")
	assert.NotContains(t, string(res.YAMLBytes), "PAGE_SECRET_TOKEN")
	assert.NotContains(t, string(res.YAMLBytes), "BODY_SECRET")
	assert.Equal(t, "https://shop.example.com/orders", res.Cartridge.Homepage)
	gqlCmd, ok := res.Cartridge.Commands["recentcarts"]
	require.True(t, ok)
	assert.Contains(t, gqlCmd.Body, "abc123hash")
	assert.Contains(t, gqlCmd.Body, "costco")
	assert.Equal(t, 2, res.CommandCount)
}

func TestCompileFromTraceRequiresConfirmationForUnprovenGraphQL(t *testing.T) {
	const hash = `"extensions":{"persistedQuery":{"version":1,"sha256Hash":"abc123hash"}}`
	for name, tc := range map[string]struct {
		body    string
		mutates bool
	}{
		"persisted hash only":            {`{"operationName":"AddCartItem",` + hash + `}`, true},
		"mutation document":              {`{"operationName":"AddCartItem","query":"mutation AddCartItem { add { id } }"}`, true},
		"mutation behind a comment":      {`{"operationName":"AddCartItem","query":"# cart\nmutation AddCartItem { add { id } }"}`, true},
		"mutation after a fragment":      {`{"operationName":"AddCartItem","query":"fragment F on Cart { id } mutation AddCartItem { add { ...F } }"}`, true},
		"query document":                 {`{"operationName":"Carts","query":"query Carts { carts { id } }"}`, false},
		"shorthand query":                {`{"operationName":"Carts","query":"{ carts { id } }"}`, false},
		"query naming mutation in text":  {`{"operationName":"Carts","query":"query Carts { search(text: \"mutation\") { id } }"}`, false},
		"query field named subscription": {`{"operationName":"Plan","query":"query Plan { viewer { subscription { status } } }"}`, false},
		"query variable named mutation":  {`{"operationName":"Log","query":"query Log($mutation: Filter = {id: 1}) { log(m: $mutation) { id } }"}`, false},
		"query followed by a mutation":   {`{"operationName":"Add","query":"query Carts { carts { id } } mutation Add { add { id } }"}`, true},
		"truncated query":                {`{"operationName":"Carts","query":"query Carts { carts { id }"}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := CompileFromTrace(&PassiveTrace{
				PageURL: "https://shop.example.com/cart",
				Entries: []PassiveTraceEntry{{
					Method:       "POST",
					URL:          "https://api.shop.example.com/graphql",
					Status:       200,
					ContentType:  "application/json",
					RequestBody:  tc.body,
					ResponseBody: `{"data":{"ok":true}}`,
				}},
			}, "shop", "trace.json")
			require.NoError(t, err)
			require.Len(t, res.Cartridge.Commands, 1)
			for command := range res.Cartridge.Commands {
				assert.Equal(t, tc.mutates, res.Cartridge.IsMutating(command))
			}
		})
	}
}
