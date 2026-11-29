package heal

import (
	"context"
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
