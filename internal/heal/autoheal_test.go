package heal

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAutoHealRejectsMutatingCommandsAndUnpinnedHosts(t *testing.T) {
	mutCart := &cartridge.Cartridge{
		Schema:      cartridge.SchemaVersionV2,
		Name:        "mut-test",
		Version:     "2.0.0",
		Description: "Mutating test",
		Homepage:    "https://api.example.com",
		Trust:       cartridge.TrustPolicy{AllowedHosts: []string{"api.example.com"}, Mutates: []string{"delete"}},
		Commands: map[string]cartridge.CommandSpec{
			"delete": {
				Description: "Delete item",
				Method:      "POST",
				URL:         "https://api.example.com/v1/delete",
				Mutates:     true,
			},
		},
	}

	_, _, err := AutoHeal(context.Background(), mutCart, "delete", "auto")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mutating")

	unpinned := &cartridge.Cartridge{
		Schema:      cartridge.SchemaVersionV2,
		Name:        "unpinned-test",
		Version:     "2.0.0",
		Description: "Unpinned homepage",
		Homepage:    "https://evil.example.com",
		Trust:       cartridge.TrustPolicy{AllowedHosts: []string{"api.example.com"}, ReadOnly: true},
		Commands: map[string]cartridge.CommandSpec{
			"list": {
				Description: "List",
				Method:      "GET",
				URL:         "https://api.example.com/v1/list",
			},
		},
	}
	_, _, err = AutoHeal(context.Background(), unpinned, "list", "auto")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "outside trust.allowed_hosts")
}

func TestApplySurgicalPatchAllowsReadOnlyGraphQLPOSTAndBlocksGraphQLMutations(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("PP_HOME", filepath.Join(tmp, ".pp"))

	target := &cartridge.Cartridge{
		Schema:      cartridge.SchemaVersionV2,
		Name:        "gql-shop",
		Version:     "2.0.0",
		Description: "GraphQL read test",
		Trust:       cartridge.TrustPolicy{AllowedHosts: []string{"www.shop.example"}, ReadOnly: true},
		Commands: map[string]cartridge.CommandSpec{
			"carts": {
				Description:    "List active carts",
				Driver:         cartridge.DriverGraphQL,
				Method:         "POST",
				URL:            "https://www.shop.example/graphql",
				PersistedQuery: "PersonalActiveCarts",
				Body:           `{"operationName":"PersonalActiveCarts","extensions":{"persistedQuery":{"sha256Hash":"oldhash"}}}`,
			},
		},
	}
	freshRead := &cartridge.Cartridge{
		Schema:      cartridge.SchemaVersionV2,
		Name:        "gql-shop",
		Version:     "2.0.0",
		Description: "Fresh read capture",
		Trust:       cartridge.TrustPolicy{AllowedHosts: []string{"www.shop.example"}, ReadOnly: true},
		Commands: map[string]cartridge.CommandSpec{
			"carts": {
				Description:    "List active carts",
				Driver:         cartridge.DriverGraphQL,
				Method:         "POST",
				URL:            "https://www.shop.example/graphql",
				PersistedQuery: "PersonalActiveCarts",
				Body:           `{"operationName":"PersonalActiveCarts","extensions":{"persistedQuery":{"sha256Hash":"newhash"}}}`,
			},
		},
	}

	patchRes, err := ApplySurgicalPatch(target, freshRead, "carts", "")
	require.NoError(t, err)
	assert.NotEmpty(t, patchRes.UpdatedPath)
	assert.Contains(t, target.Commands["carts"].Body, "newhash")

	// GraphQL mutation escalation must still be refused!
	freshMut := &cartridge.Cartridge{
		Schema:      cartridge.SchemaVersionV2,
		Name:        "gql-shop",
		Version:     "2.0.0",
		Description: "Fresh mutation capture",
		Trust:       cartridge.TrustPolicy{AllowedHosts: []string{"www.shop.example"}},
		Commands: map[string]cartridge.CommandSpec{
			"carts": {
				Description:    "Mutate carts",
				Driver:         cartridge.DriverGraphQL,
				Method:         "POST",
				URL:            "https://www.shop.example/graphql",
				PersistedQuery: "UpdateCartItemsMutation",
				Body:           `{"operationName":"UpdateCartItemsMutation"}`,
			},
		},
	}
	_, err = ApplySurgicalPatch(target, freshMut, "carts", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mutating")
}
