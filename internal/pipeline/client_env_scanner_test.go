package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mvanhorn/cli-printing-press/v4/internal/generator"
	"github.com/mvanhorn/cli-printing-press/v4/internal/naming"
	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScanClientEnvReads(t *testing.T) {
	t.Run("returns empty when client and config dirs missing", func(t *testing.T) {
		got, err := scanClientEnvReads(t.TempDir())
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("returns sorted dedup set of os.Getenv args", func(t *testing.T) {
		dir := t.TempDir()
		writeClientFile(t, dir, "client.go", `package client

import "os"

func mintToken() string {
	id := os.Getenv("FEDEX_API_KEY")
	if id == "" {
		id = os.Getenv("FEDEX_API_KEY")
	}
	_ = os.Getenv("FEDEX_SECRET_KEY")
	return id
}
`)
		writeClientFile(t, dir, "auth_refresh.go", `package client

import "os"

func tryRefresh() (string, string) {
	return os.Getenv("RENTALWORKS_HOME_USERNAME"), os.Getenv("RENTALWORKS_HOME_PASSWORD")
}
`)

		got, err := scanClientEnvReads(dir)
		require.NoError(t, err)
		assert.Equal(t, []string{
			"FEDEX_API_KEY",
			"FEDEX_SECRET_KEY",
			"RENTALWORKS_HOME_PASSWORD",
			"RENTALWORKS_HOME_USERNAME",
		}, got)
	})

	t.Run("skips non-string-literal Getenv args", func(t *testing.T) {
		dir := t.TempDir()
		writeClientFile(t, dir, "client.go", `package client

import "os"

const tokenVar = "X_TOKEN"

func read(name string) string {
	_ = os.Getenv(name)      // variable arg — skip
	_ = os.Getenv(tokenVar)  // identifier arg — skip
	return os.Getenv("X_API_KEY")
}
`)
		got, err := scanClientEnvReads(dir)
		require.NoError(t, err)
		assert.Equal(t, []string{"X_API_KEY"}, got)
	})

	t.Run("ignores non-os Getenv calls and unrelated calls", func(t *testing.T) {
		dir := t.TempDir()
		writeClientFile(t, dir, "client.go", `package client

type fake struct{}

func (f fake) Getenv(s string) string { return s }

func read() string {
	f := fake{}
	_ = f.Getenv("LOOKS_LIKE_GETENV")
	return ""
}
`)
		got, err := scanClientEnvReads(dir)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("logs but continues past files that fail to parse", func(t *testing.T) {
		dir := t.TempDir()
		writeClientFile(t, dir, "broken.go", `package client
this is not go`)
		writeClientFile(t, dir, "client.go", `package client

import "os"

func read() string { return os.Getenv("GOOD_VAR") }
`)
		got, err := scanClientEnvReads(dir)
		require.NoError(t, err)
		assert.Equal(t, []string{"GOOD_VAR"}, got)
	})

	t.Run("ignores non-go files and subdirs", func(t *testing.T) {
		dir := t.TempDir()
		clientDir := filepath.Join(dir, "internal", "client")
		require.NoError(t, os.MkdirAll(filepath.Join(clientDir, "sub"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(clientDir, "notes.txt"), []byte("os.Getenv(\"IGNORE_ME\")"), 0o644))
		writeClientFile(t, dir, "client.go", `package client

import "os"

func read() string { return os.Getenv("PICK_ME") }
`)
		got, err := scanClientEnvReads(dir)
		require.NoError(t, err)
		assert.Equal(t, []string{"PICK_ME"}, got)
	})

	t.Run("includes os.Getenv reads from internal/config", func(t *testing.T) {
		dir := t.TempDir()
		writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() {
	if v := os.Getenv("HUDU_BASE_URL"); v != "" {
		_ = v
	}
	_ = os.Getenv("HUDU_API_KEY")
	_ = os.Getenv("HUDU_CONFIG")
	_ = os.Getenv("PRINTING_PRESS_VERIFY")
}
`)
		got, err := scanClientEnvReads(dir)
		require.NoError(t, err)
		assert.Equal(t, []string{"HUDU_API_KEY", "HUDU_BASE_URL"}, got,
			"config-package BASE_URL must be declared; config-file path and harness flags must not")
	})

	t.Run("includes cliutil.EnvOverride reads from internal/config", func(t *testing.T) {
		dir := t.TempDir()
		writeConfigFile(t, dir, "config.go", `package config

import "github.com/example/cli/internal/cliutil"

func Load() {
	if v := cliutil.EnvOverride("TENANTAPI_BASE_URL"); v != "" {
		_ = v
	}
	_ = cliutil.EnvOverride("TENANTAPI_API_KEY")
}
`)
		got, err := scanClientEnvReads(dir)
		require.NoError(t, err)
		assert.Equal(t, []string{"TENANTAPI_API_KEY", "TENANTAPI_BASE_URL"}, got)
	})

	t.Run("skips Getenv calls in _test.go files", func(t *testing.T) {
		dir := t.TempDir()
		writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() { _ = os.Getenv("HUDU_API_KEY") }
`)
		writeConfigFile(t, dir, "config_perms_test.go", `package config

import "os"

func helper() { _ = os.Getenv("USERNAME") }
`)
		got, err := scanClientEnvReads(dir)
		require.NoError(t, err)
		assert.Equal(t, []string{"HUDU_API_KEY"}, got)
	})

	t.Run("unions client and config env reads", func(t *testing.T) {
		dir := t.TempDir()
		writeClientFile(t, dir, "client.go", `package client

import "os"

func refresh() string { return os.Getenv("HUDU_REFRESH_SECRET") }
`)
		writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() string { return os.Getenv("HUDU_BASE_URL") }
`)
		got, err := scanClientEnvReads(dir)
		require.NoError(t, err)
		assert.Equal(t, []string{"HUDU_BASE_URL", "HUDU_REFRESH_SECRET"}, got)
	})
}

func TestReconcileMCPBManifestFromClient(t *testing.T) {
	t.Run("no manifest file is a no-op", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, reconcileMCPBManifestFromClient(dir, CLIManifest{}))
	})

	t.Run("no client dir leaves manifest unchanged", func(t *testing.T) {
		dir := t.TempDir()
		cli := CLIManifest{APIName: "noop", MCPBinary: "noop-pp-mcp", AuthType: "api_key"}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name: "noop-pp-mcp",
			Server: MCPBServer{
				MCPConfig: MCPBLaunchSpec{Env: map[string]string{"NOOP_API_KEY": "${user_config.noop_api_key}"}},
			},
			UserConfig: map[string]MCPBVar{
				"noop_api_key": {Type: "string", Title: "NOOP_API_KEY", Required: true, Sensitive: true},
			},
		})

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		assert.Equal(t, map[string]string{"NOOP_API_KEY": "${user_config.noop_api_key}"}, got.Server.MCPConfig.Env)
		assert.Len(t, got.UserConfig, 1)
	})

	t.Run("declared env vars are skipped", func(t *testing.T) {
		dir := t.TempDir()
		cli := CLIManifest{
			APIName:     "stripe",
			DisplayName: "Stripe",
			MCPBinary:   "stripe-pp-mcp",
			AuthType:    "api_key",
		}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name: "stripe-pp-mcp",
			Server: MCPBServer{
				MCPConfig: MCPBLaunchSpec{Env: map[string]string{"STRIPE_API_KEY": "${user_config.stripe_api_key}"}},
			},
			UserConfig: map[string]MCPBVar{
				"stripe_api_key": {Type: "string", Title: "STRIPE_API_KEY", Required: true, Sensitive: true},
			},
		})
		writeClientFile(t, dir, "client.go", `package client

import "os"

func read() string { return os.Getenv("STRIPE_API_KEY") }
`)

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		assert.Len(t, got.Server.MCPConfig.Env, 1)
		assert.Len(t, got.UserConfig, 1)
	})

	t.Run("scraped non-spec fields stay optional and sensitive only when secret-shaped", func(t *testing.T) {
		dir := t.TempDir()
		cli := CLIManifest{
			APIName:     "rentalworks-home",
			DisplayName: "RentalWorks Home",
			MCPBinary:   "rentalworks-home-pp-mcp",
			AuthType:    "bearer_token",
			AuthEnvVars: []string{"RENTALWORKS_HOME_TOKEN"},
		}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name: "rentalworks-home-pp-mcp",
			Server: MCPBServer{
				MCPConfig: MCPBLaunchSpec{Env: map[string]string{"RENTALWORKS_HOME_TOKEN": "${user_config.rentalworks_home_token}"}},
			},
			UserConfig: map[string]MCPBVar{
				"rentalworks_home_token": {Type: "string", Title: "RENTALWORKS_HOME_TOKEN", Required: true, Sensitive: true},
			},
		})
		writeClientFile(t, dir, "auth_refresh.go", `package client

import "os"

func refresh() (string, string) {
	return os.Getenv("RENTALWORKS_HOME_USERNAME"), os.Getenv("RENTALWORKS_HOME_PASSWORD")
}
`)

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		assert.Equal(t, "${user_config.rentalworks_home_token}", got.Server.MCPConfig.Env["RENTALWORKS_HOME_TOKEN"])
		assert.Equal(t, "${user_config.rentalworks_home_username}", got.Server.MCPConfig.Env["RENTALWORKS_HOME_USERNAME"])
		assert.Equal(t, "${user_config.rentalworks_home_password}", got.Server.MCPConfig.Env["RENTALWORKS_HOME_PASSWORD"])
		token := got.UserConfig["rentalworks_home_token"]
		assert.True(t, token.Required, "spec-declared bearer token stays required")
		assert.True(t, token.Sensitive)

		username, ok := got.UserConfig["rentalworks_home_username"]
		require.True(t, ok)
		assert.Equal(t, "RENTALWORKS_HOME_USERNAME", username.Title)
		assert.Equal(t, "string", username.Type)
		assert.False(t, username.Sensitive, "USERNAME is not secret-shaped")
		assert.False(t, username.Required, "a scrape the spec does not declare must not block install")
		assert.Contains(t, username.Description, "RentalWorks Home")
		assert.Contains(t, username.Description, "Optional.")
		assert.Contains(t, username.Description, "not a credential")
		assert.NotContains(t, username.Description, "credential refresh")

		password, ok := got.UserConfig["rentalworks_home_password"]
		require.True(t, ok)
		assert.True(t, password.Sensitive, "PASSWORD stays masked")
		assert.False(t, password.Required)
		assert.Contains(t, password.Description, "Optional.")
		assert.Contains(t, password.Description, "Secret-shaped")
	})

	t.Run("optional auth keeps discovered fields optional", func(t *testing.T) {
		dir := t.TempDir()
		cli := CLIManifest{
			APIName:      "recipe-goat",
			DisplayName:  "Recipe Goat",
			MCPBinary:    "recipe-goat-pp-mcp",
			AuthType:     "api_key",
			AuthOptional: true,
		}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name:   "recipe-goat-pp-mcp",
			Server: MCPBServer{MCPConfig: MCPBLaunchSpec{Env: map[string]string{}}},
		})
		writeClientFile(t, dir, "client.go", `package client

import "os"

func read() string { return os.Getenv("RECIPE_EXTRA_SECRET") }
`)

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		entry, ok := got.UserConfig["recipe_extra_secret"]
		require.True(t, ok)
		assert.False(t, entry.Required, "AuthOptional=true must mark discovered fields optional")
		assert.True(t, entry.Sensitive)
		assert.Contains(t, entry.Description, "Optional.")
	})

	t.Run("composed auth marks discovered fields optional", func(t *testing.T) {
		dir := t.TempDir()
		cli := CLIManifest{
			APIName:   "pizza",
			MCPBinary: "pizza-pp-mcp",
			AuthType:  "composed",
		}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name:   "pizza-pp-mcp",
			Server: MCPBServer{MCPConfig: MCPBLaunchSpec{Env: map[string]string{}}},
		})
		writeClientFile(t, dir, "client.go", `package client

import "os"

func read() string { return os.Getenv("PIZZA_HIDDEN_TOKEN") }
`)

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		entry, ok := got.UserConfig["pizza_hidden_token"]
		require.True(t, ok)
		assert.False(t, entry.Required, "composed auth keeps user_config optional")
	})

	t.Run("discovered User-Agent override is optional and non-sensitive regardless of auth", func(t *testing.T) {
		dir := t.TempDir()
		cli := CLIManifest{
			APIName:     "espn",
			DisplayName: "ESPN",
			MCPBinary:   "espn-pp-mcp",
			AuthType:    "bearer_token",
			AuthEnvVars: []string{"ESPN_TOKEN"},
		}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name: "espn-pp-mcp",
			Server: MCPBServer{
				MCPConfig: MCPBLaunchSpec{Env: map[string]string{"ESPN_TOKEN": "${user_config.espn_token}"}},
			},
			UserConfig: map[string]MCPBVar{
				"espn_token": {Type: "string", Title: "ESPN_TOKEN", Required: true, Sensitive: true},
			},
		})
		writeClientFile(t, dir, "client.go", `package client

import "os"

func read() string { return os.Getenv("ESPN_USER_AGENT") }
`)

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		_, hasUA := got.Server.MCPConfig.Env["ESPN_USER_AGENT"]
		assert.False(t, hasUA, "USER_AGENT has a compile-time fallback and must not be declared")
		_, ok := got.UserConfig["espn_user_agent"]
		assert.False(t, ok, "USER_AGENT must be omitted from user_config when the binary already defaults it")
	})

	t.Run("TLS trust env vars stay out of the install prompt", func(t *testing.T) {
		dir := t.TempDir()
		cli := CLIManifest{
			APIName:     "hudu",
			DisplayName: "Hudu",
			MCPBinary:   "hudu-pp-mcp",
			AuthType:    "api_key",
			AuthEnvVars: []string{"HUDU_API_KEY"},
		}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name: "hudu-pp-mcp",
			Server: MCPBServer{
				MCPConfig: MCPBLaunchSpec{Env: map[string]string{"HUDU_API_KEY": "${user_config.hudu_api_key}"}},
			},
			UserConfig: map[string]MCPBVar{
				"hudu_api_key": {Type: "string", Title: "HUDU_API_KEY", Required: true, Sensitive: true},
			},
		})
		writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() {
	_ = os.Getenv("HUDU_API_KEY")
	if v := os.Getenv("HUDU_CA_CERT"); v != "" {
		_ = v
	}
	if v := os.Getenv("HUDU_TLS_SERVER_NAME"); v != "" {
		_ = v
	}
}
`)

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		for _, name := range []string{"HUDU_CA_CERT", "HUDU_TLS_SERVER_NAME"} {
			_, declared := got.Server.MCPConfig.Env[name]
			assert.False(t, declared, "%s has a working default and must not be an install prompt", name)
		}
		_, hasCA := got.UserConfig["hudu_ca_cert"]
		_, hasName := got.UserConfig["hudu_tls_server_name"]
		assert.False(t, hasCA)
		assert.False(t, hasName)
		assert.Equal(t, "${user_config.hudu_api_key}", got.Server.MCPConfig.Env["HUDU_API_KEY"])
	})

	t.Run("undeclared BASE_URL without compile-time default stays required", func(t *testing.T) {
		dir := t.TempDir()
		cli := CLIManifest{
			APIName:     "hudu",
			DisplayName: "Hudu",
			MCPBinary:   "hudu-pp-mcp",
			AuthType:    "api_key",
			AuthEnvVars: []string{"HUDU_API_KEY"},
		}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name: "hudu-pp-mcp",
			Server: MCPBServer{
				MCPConfig: MCPBLaunchSpec{Env: map[string]string{"HUDU_API_KEY": "${user_config.hudu_api_key}"}},
			},
			UserConfig: map[string]MCPBVar{
				"hudu_api_key": {Type: "string", Title: "HUDU_API_KEY", Required: true, Sensitive: true},
			},
		})
		writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() {
	_ = os.Getenv("HUDU_API_KEY")
	if v := os.Getenv("HUDU_BASE_URL"); v != "" {
		_ = v
	}
	_ = os.Getenv("HUDU_CONFIG")
}
`)

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		assert.Equal(t, "${user_config.hudu_api_key}", got.Server.MCPConfig.Env["HUDU_API_KEY"])
		assert.Equal(t, "${user_config.hudu_base_url}", got.Server.MCPConfig.Env["HUDU_BASE_URL"])
		_, hasConfig := got.Server.MCPConfig.Env["HUDU_CONFIG"]
		assert.False(t, hasConfig, "config-file path must not become MCPB user_config")

		entry, ok := got.UserConfig["hudu_base_url"]
		require.True(t, ok)
		assert.Equal(t, "HUDU_BASE_URL", entry.Title)
		assert.Equal(t, "string", entry.Type)
		assert.True(t, entry.Required, "BASE_URL without a compile-time default must stay required")
		assert.False(t, entry.Sensitive)
		assert.Contains(t, entry.Description, "HUDU_BASE_URL")
		assert.Contains(t, entry.Description, "not a credential")
		assert.NotContains(t, entry.Description, "credential refresh")
		assert.NotContains(t, entry.Description, "Optional.")
	})

	t.Run("platform profile still promotes credentials the binary reads", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "platform"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "platform", "profile.go"), []byte("package platform\n"), 0o644))
		cli := CLIManifest{
			APIName:     "hudu",
			DisplayName: "Hudu",
			MCPBinary:   "hudu-pp-mcp",
			AuthType:    "api_key",
			AuthEnvVars: []string{"HUDU_API_KEY"},
		}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name: "hudu-pp-mcp",
			Server: MCPBServer{
				MCPConfig: MCPBLaunchSpec{Env: map[string]string{}},
			},
		})
		writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() {
	_ = os.Getenv("HUDU_API_KEY")
	_ = os.Getenv("HUDU_BASE_URL")
}
`)

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		assert.Equal(t, "${user_config.hudu_api_key}", got.Server.MCPConfig.Env["HUDU_API_KEY"])
		assert.Equal(t, "${user_config.hudu_base_url}", got.Server.MCPConfig.Env["HUDU_BASE_URL"])
		_, hasProfile := got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"]
		assert.False(t, hasProfile)
		key, ok := got.UserConfig["hudu_api_key"]
		require.True(t, ok, "spec-declared API key must be promoted when the binary reads it")
		assert.True(t, key.Required)
		assert.True(t, key.Sensitive)
		_, ok = got.UserConfig["hudu_base_url"]
		assert.True(t, ok)
		assert.True(t, got.UserConfig["hudu_base_url"].Required, "BASE_URL without a compile-time default stays required")
		assert.False(t, got.UserConfig["hudu_base_url"].Sensitive)
	})

	t.Run("platform profile still declares required endpoint template vars", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "platform"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "platform", "profile.go"), []byte("package platform\n"), 0o644))
		cli := CLIManifest{
			APIName:              "shopify",
			DisplayName:          "Shopify",
			MCPBinary:            "shopify-pp-mcp",
			AuthType:             "api_key",
			AuthEnvVars:          []string{"SHOPIFY_ACCESS_TOKEN"},
			EndpointTemplateVars: []string{"shop"},
		}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name: "shopify-pp-mcp",
			Server: MCPBServer{
				MCPConfig: MCPBLaunchSpec{Env: map[string]string{}},
			},
		})
		writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() {
	_ = os.Getenv("SHOPIFY_ACCESS_TOKEN")
	_ = os.Getenv("SHOPIFY_SHOP")
}
`)

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		assert.Equal(t, "${user_config.shopify_access_token}", got.Server.MCPConfig.Env["SHOPIFY_ACCESS_TOKEN"])
		assert.Equal(t, "${user_config.shopify_shop}", got.Server.MCPConfig.Env["SHOPIFY_SHOP"])
		_, hasProfile := got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"]
		assert.False(t, hasProfile)
		shop, ok := got.UserConfig["shopify_shop"]
		require.True(t, ok, "required {shop} must be promoted when discovered next to the profile selector")
		assert.Equal(t, "SHOPIFY_SHOP", shop.Title)
		assert.True(t, shop.Required, "{shop} has no spec-level default")
		assert.False(t, shop.Sensitive)
		assert.Contains(t, shop.Description, "{shop}")
		assert.NotContains(t, shop.Description, "credential refresh")
	})

	t.Run("platform profile rejects auth-named endpoint override", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "platform"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "platform", "profile.go"), []byte("package platform\n"), 0o644))
		cli := CLIManifest{
			APIName:                      "shopify",
			DisplayName:                  "Shopify",
			MCPBinary:                    "shopify-pp-mcp",
			AuthType:                     "api_key",
			AuthEnvVars:                  []string{"SHOPIFY_ACCESS_TOKEN"},
			EndpointTemplateVars:         []string{"shop"},
			EndpointTemplateEnvOverrides: map[string]string{"shop": "SHOPIFY_ACCESS_TOKEN"},
		}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name: "shopify-pp-mcp",
			Server: MCPBServer{
				MCPConfig: MCPBLaunchSpec{Env: map[string]string{}},
			},
		})
		writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() {
	_ = os.Getenv("SHOPIFY_ACCESS_TOKEN")
	_ = os.Getenv("SHOPIFY_SHOP")
}
`)

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		assert.Equal(t, "${user_config.shopify_access_token}", got.Server.MCPConfig.Env["SHOPIFY_ACCESS_TOKEN"])
		tokenField, hasTokenField := got.UserConfig["shopify_access_token"]
		require.True(t, hasTokenField)
		assert.True(t, tokenField.Sensitive)
		assert.Equal(t, "${user_config.shopify_shop}", got.Server.MCPConfig.Env["SHOPIFY_SHOP"])
		shop, ok := got.UserConfig["shopify_shop"]
		require.True(t, ok)
		assert.False(t, shop.Sensitive)
	})

	t.Run("platform profile promotes Getenv names the binary reads", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "platform"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "platform", "profile.go"), []byte("package platform\n"), 0o644))
		cli := CLIManifest{
			APIName:     "shopify",
			DisplayName: "Shopify",
			MCPBinary:   "shopify-pp-mcp",
			AuthType:    "api_key",
			AuthEnvVars: []string{"SHOPIFY_ACCESS_TOKEN"},
		}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name: "shopify-pp-mcp",
			Server: MCPBServer{
				MCPConfig: MCPBLaunchSpec{Env: map[string]string{}},
			},
		})
		writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() {
	_ = os.Getenv("SHOPIFY_ACCESS_TOKEN")
	_ = os.Getenv("SHOPIFY_SHOP")
}
`)

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		assert.Equal(t, "${user_config.shopify_access_token}", got.Server.MCPConfig.Env["SHOPIFY_ACCESS_TOKEN"])
		assert.Equal(t, "${user_config.shopify_shop}", got.Server.MCPConfig.Env["SHOPIFY_SHOP"])
		_, hasProfile := got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"]
		assert.False(t, hasProfile)
	})

	t.Run("manifest with nil env/userconfig maps gets populated", func(t *testing.T) {
		dir := t.TempDir()
		cli := CLIManifest{APIName: "x", MCPBinary: "x-pp-mcp", AuthType: "api_key"}
		writeMCPBManifest(t, dir, MCPBManifest{
			Name:   "x-pp-mcp",
			Server: MCPBServer{},
		})
		writeClientFile(t, dir, "client.go", `package client

import "os"

func read() string { return os.Getenv("X_HIDDEN") }
`)

		require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))

		got := readMCPBManifest(t, dir)
		assert.Equal(t, "${user_config.x_hidden}", got.Server.MCPConfig.Env["X_HIDDEN"])
		entry, ok := got.UserConfig["x_hidden"]
		require.True(t, ok)
		assert.False(t, entry.Required, "a scrape with no spec auth entry must not block install")
		assert.False(t, entry.Sensitive)
	})
}

// TestWriteMCPBManifestFromStruct_ReconcilesClientEnvReads is the
// integration guard: every WriteMCPBManifest* call site must invoke the
// reconciler automatically. A regression that detaches reconcile from the
// writer would let the lock+promote and bundle paths ship un-reconciled
// manifests, reintroducing #859.
func TestWriteMCPBManifestFromStruct_ReconcilesClientEnvReads(t *testing.T) {
	dir := t.TempDir()
	writeClientFile(t, dir, "auth_refresh.go", `package client

import "os"

func refresh() (string, string) {
	return os.Getenv("RENTALWORKS_HOME_USERNAME"), os.Getenv("RENTALWORKS_HOME_PASSWORD")
}
`)

	m := CLIManifest{
		APIName:     "rentalworks-home",
		DisplayName: "RentalWorks Home",
		MCPBinary:   "rentalworks-home-pp-mcp",
		MCPReady:    "full",
		AuthType:    "bearer_token",
		AuthEnvVars: []string{"RENTALWORKS_HOME_TOKEN"},
	}

	require.NoError(t, WriteMCPBManifestFromStruct(dir, m))

	got := readMCPBManifest(t, dir)
	assert.Equal(t, "${user_config.rentalworks_home_token}", got.Server.MCPConfig.Env["RENTALWORKS_HOME_TOKEN"])
	assert.Equal(t, "${user_config.rentalworks_home_username}", got.Server.MCPConfig.Env["RENTALWORKS_HOME_USERNAME"])
	assert.Equal(t, "${user_config.rentalworks_home_password}", got.Server.MCPConfig.Env["RENTALWORKS_HOME_PASSWORD"])

	username, ok := got.UserConfig["rentalworks_home_username"]
	require.True(t, ok)
	assert.False(t, username.Required)
	assert.False(t, username.Sensitive)
	assert.Contains(t, username.Description, "Optional.")

	password, ok := got.UserConfig["rentalworks_home_password"]
	require.True(t, ok)
	assert.False(t, password.Required, "a scraped password the spec does not declare must not block install")
	assert.True(t, password.Sensitive)
	assert.Contains(t, password.Description, "Optional.")

	token, ok := got.UserConfig["rentalworks_home_token"]
	require.True(t, ok)
	assert.True(t, token.Required, "spec-declared bearer token stays required")
	assert.True(t, token.Sensitive)
}

func TestWriteMCPBManifestFromStruct_ReconcilesConfigBaseURLWithPlatformProfile(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "platform"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "platform", "profile.go"), []byte("package platform\n"), 0o644))
	writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() {
	_ = os.Getenv("HUDU_API_KEY")
	_ = os.Getenv("HUDU_BASE_URL")
	_ = os.Getenv("HUDU_CONFIG")
}
`)

	m := CLIManifest{
		APIName:     "hudu",
		DisplayName: "Hudu",
		MCPBinary:   "hudu-pp-mcp",
		MCPReady:    "full",
		AuthType:    "api_key",
		AuthEnvVars: []string{"HUDU_API_KEY"},
	}

	require.NoError(t, WriteMCPBManifestFromStruct(dir, m))

	got := readMCPBManifest(t, dir)
	assert.Equal(t, "${user_config.hudu_api_key}", got.Server.MCPConfig.Env["HUDU_API_KEY"])
	assert.Equal(t, "${user_config.hudu_base_url}", got.Server.MCPConfig.Env["HUDU_BASE_URL"])
	_, hasProfile := got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"]
	assert.False(t, hasProfile)
	_, hasConfig := got.Server.MCPConfig.Env["HUDU_CONFIG"]
	assert.False(t, hasConfig)
	entry, ok := got.UserConfig["hudu_base_url"]
	require.True(t, ok)
	assert.False(t, entry.Sensitive)
	assert.True(t, entry.Required, "BASE_URL without a compile-time default stays required")
}

// TestWriteMCPBManifest_DiskReadVariantReconciles guards the
// disk-read entry point used by lock.go, publish.go, and mcpsync. A
// regression that broke `WriteMCPBManifest`'s delegation to
// `WriteMCPBManifestFromStruct` would skip reconcile silently for the
// most common call shape.
func TestWriteMCPBManifest_DiskReadVariantReconciles(t *testing.T) {
	dir := t.TempDir()
	writeClientFile(t, dir, "auth_refresh.go", `package client

import "os"

func u() (string, string) {
	return os.Getenv("X_USERNAME"), os.Getenv("X_PASSWORD")
}
`)
	writeManifest(t, dir, CLIManifest{
		APIName:     "x",
		MCPBinary:   "x-pp-mcp",
		MCPReady:    "full",
		AuthType:    "bearer_token",
		AuthEnvVars: []string{"X_TOKEN"},
	})

	require.NoError(t, WriteMCPBManifest(dir))

	got := readMCPBManifest(t, dir)
	assert.Equal(t, "${user_config.x_username}", got.Server.MCPConfig.Env["X_USERNAME"])
	assert.Equal(t, "${user_config.x_password}", got.Server.MCPConfig.Env["X_PASSWORD"])
	username, ok := got.UserConfig["x_username"]
	require.True(t, ok)
	assert.False(t, username.Required)
	assert.False(t, username.Sensitive)
	password, ok := got.UserConfig["x_password"]
	require.True(t, ok)
	assert.False(t, password.Required)
	assert.True(t, password.Sensitive)
	token, ok := got.UserConfig["x_token"]
	require.True(t, ok, "spec-declared token must stay on the disk-read writer path")
	assert.True(t, token.Required)
	assert.True(t, token.Sensitive)
}

// TestWriteMCPBManifestFromStruct_AuthOptionalPropagates guards the
// in-memory CLIManifest plumbing — a regression that dropped AuthOptional
// between the writer and the reconciler would mark discovered fields
// Required on optional-auth APIs.
func TestWriteMCPBManifestFromStruct_AuthOptionalPropagates(t *testing.T) {
	dir := t.TempDir()
	writeClientFile(t, dir, "client.go", `package client

import "os"

func read() string { return os.Getenv("OPTIONAL_HIDDEN") }
`)
	m := CLIManifest{
		APIName:      "optional-cli",
		MCPBinary:    "optional-cli-pp-mcp",
		MCPReady:     "full",
		AuthType:     "api_key",
		AuthOptional: true,
	}

	require.NoError(t, WriteMCPBManifestFromStruct(dir, m))

	got := readMCPBManifest(t, dir)
	entry, ok := got.UserConfig["optional_hidden"]
	require.True(t, ok)
	assert.False(t, entry.Required, "AuthOptional=true must propagate through the writer entry point")
	assert.Contains(t, entry.Description, "Optional.")
}

// TestWriteMCPBManifestFromStruct_IdempotentReconcile ensures running the
// writer twice on the same dir produces identical output bytes — the
// reconciler must not double-append or churn fields.
func TestWriteMCPBManifestFromStruct_IdempotentReconcile(t *testing.T) {
	dir := t.TempDir()
	writeClientFile(t, dir, "auth_refresh.go", `package client

import "os"

func u() string { return os.Getenv("X_USERNAME") }
`)

	m := CLIManifest{
		APIName:     "x",
		MCPBinary:   "x-pp-mcp",
		MCPReady:    "full",
		AuthType:    "bearer_token",
		AuthEnvVars: []string{"X_TOKEN"},
	}

	require.NoError(t, WriteMCPBManifestFromStruct(dir, m))
	first, err := os.ReadFile(filepath.Join(dir, MCPBManifestFilename))
	require.NoError(t, err)

	require.NoError(t, WriteMCPBManifestFromStruct(dir, m))
	second, err := os.ReadFile(filepath.Join(dir, MCPBManifestFilename))
	require.NoError(t, err)

	assert.Equal(t, string(first), string(second), "reconcile must be idempotent across consecutive writer runs")
}

// TestScanClientEnvReadsExcludesSystemEnvVarsFromUserConfig guards the
// platform-convention denylist: XDG_CACHE_HOME, XDG_CONFIG_HOME, etc. are
// read by the generated client (e.g. cache root selection) but must never
// be promoted to user_config — they are user-global settings, not
// per-CLI credentials, and surfacing them as Required+Sensitive would
// break install prompts on every printed CLI.
func TestScanClientEnvReadsExcludesSystemEnvVarsFromUserConfig(t *testing.T) {
	dir := t.TempDir()
	writeClientFile(t, dir, "client.go", `package client

import "os"

func cachePath() string {
	base := os.Getenv("XDG_CACHE_HOME")
	_ = os.Getenv("XDG_CONFIG_HOME")
	_ = os.Getenv("XDG_DATA_HOME")
	_ = os.Getenv("XDG_STATE_HOME")
	_ = os.Getenv("XDG_RUNTIME_DIR")
	_ = os.Getenv("xdg_custom_home")
	_ = os.Getenv("HOME")
	_ = os.Getenv("USERPROFILE")
	_ = os.Getenv("APPDATA")
	_ = os.Getenv("LOCALAPPDATA")
	_ = os.Getenv("PROGRAMFILES")
	_ = os.Getenv("PROGRAMFILES(X86)")
	_ = os.Getenv("PROGRAMDATA")
	_ = os.Getenv("PATH")
	_ = os.Getenv("TEMP")
	_ = os.Getenv("TMP")
	_ = os.Getenv("TMPDIR")
	_ = os.Getenv("USERNAME")
	_ = os.Getenv("HOMEDRIVE")
	_ = os.Getenv("HOMEPATH")
	return base + os.Getenv("REAL_API_KEY")
}
`)
	got, err := scanClientEnvReads(dir)
	require.NoError(t, err)
	assert.Equal(t, []string{"REAL_API_KEY"}, got,
		"platform env vars must never reach user_config; only the credential REAL_API_KEY should survive")
}

// TestScanClientEnvReadsBacktickLiteral guards against a regression that
// would drop backtick-quoted env var names. strconv.Unquote handles both
// forms, but the integration is worth a fixture in case the parser path
// changes.
func TestScanClientEnvReadsBacktickLiteral(t *testing.T) {
	dir := t.TempDir()
	writeClientFile(t, dir, "client.go", "package client\n\nimport \"os\"\n\nfunc read() string { return os.Getenv(`BACKTICK_VAR`) }\n")
	got, err := scanClientEnvReads(dir)
	require.NoError(t, err)
	assert.Equal(t, []string{"BACKTICK_VAR"}, got)
}

func writeClientFile(t *testing.T, dir, name, content string) {
	t.Helper()
	clientDir := filepath.Join(dir, "internal", "client")
	require.NoError(t, os.MkdirAll(clientDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(clientDir, name), []byte(content), 0o644))
}

func writeConfigFile(t *testing.T, dir, name, content string) {
	t.Helper()
	configDir := filepath.Join(dir, "internal", "config")
	require.NoError(t, os.MkdirAll(configDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, name), []byte(content), 0o644))
}

// A scanner fixture can miss a split where config.go.tmpl emits
// *_BASE_URL but the generate-time writer never reads that file. The
// installer ships the printed manifest.json, so that file is the
// contract this proof checks.
func TestWriteManifestForGenerate_IncludesGeneratedConfigBaseURL(t *testing.T) {
	apiSpec := &spec.APISpec{
		Name:      "hudu",
		Version:   "0.1.0",
		BaseURL:   "https://example.huducloud.com/api/v1",
		Owner:     "test-owner",
		OwnerName: "Test Author",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "x-api-key",
			In:      "header",
			EnvVars: []string{"HUDU_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/hudu-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"articles": {
				Description: "Knowledge base articles",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/articles", Description: "List articles"},
				},
			},
		},
	}

	dir := filepath.Join(t.TempDir(), "hudu-pp-cli")
	require.NoError(t, generator.New(apiSpec, dir).Generate())

	configSrc, err := os.ReadFile(filepath.Join(dir, "internal", "config", "config.go"))
	require.NoError(t, err)
	require.Contains(t, string(configSrc), `cliutil.EnvOverride("HUDU_BASE_URL")`,
		"generated config.go must remain the BASE_URL env source this test is proving")
	require.Contains(t, string(configSrc), `os.Getenv("HUDU_CONFIG")`)

	require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "hudu",
		OutputDir: dir,
		Spec:      apiSpec,
	}))

	cli, err := ReadCLIManifest(dir)
	require.NoError(t, err)
	assert.Equal(t, []string{"HUDU_API_KEY"}, cli.AuthEnvVars)
	assert.NotContains(t, cli.AuthEnvVars, "PRINTING_PRESS_CLIENT_PROFILE")

	got := readMCPBManifest(t, dir)
	_, hasBaseURL := got.Server.MCPConfig.Env["HUDU_BASE_URL"]
	assert.False(t, hasBaseURL, "spec-defaulted BASE_URL must not be wired as ${user_config.*}")
	_, hasUA := got.Server.MCPConfig.Env["HUDU_USER_AGENT"]
	assert.False(t, hasUA, "USER_AGENT has a compile-time fallback and must not be declared")
	assert.Equal(t, "${user_config.hudu_api_key}", got.Server.MCPConfig.Env["HUDU_API_KEY"])
	_, hasProfile := got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"]
	assert.False(t, hasProfile, "tenant profile selector is not a credential the binary reads")
	_, hasConfig := got.Server.MCPConfig.Env["HUDU_CONFIG"]
	assert.False(t, hasConfig, "HUDU_CONFIG is a local file path, not an MCPB install prompt")
	_, hasVerify := got.Server.MCPConfig.Env["PRINTING_PRESS_VERIFY"]
	assert.False(t, hasVerify)

	_, ok := got.UserConfig["hudu_base_url"]
	assert.False(t, ok, "compile-time BaseURL default must omit the optional MCPB prompt")
	assertNoOptionalUserConfigWithoutDefault(t, got)
}

func TestWriteManifestForGenerate_EmptyBaseURLStaysRequired(t *testing.T) {
	apiSpec := &spec.APISpec{
		Name:      "tenantapi",
		Version:   "0.1.0",
		Owner:     "test-owner",
		OwnerName: "Test Author",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "x-api-key",
			In:      "header",
			EnvVars: []string{"TENANTAPI_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/tenantapi-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"items": {
				Description: "Items",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/items", Description: "List items"},
				},
			},
		},
	}

	dir := filepath.Join(t.TempDir(), "tenantapi-pp-cli")
	require.NoError(t, generator.New(apiSpec, dir).Generate())
	require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "tenantapi",
		OutputDir: dir,
		Spec:      apiSpec,
	}))

	got := readMCPBManifest(t, dir)
	assert.Equal(t, "${user_config.tenantapi_base_url}", got.Server.MCPConfig.Env["TENANTAPI_BASE_URL"])
	entry, ok := got.UserConfig["tenantapi_base_url"]
	require.True(t, ok, "BASE_URL with no compile-time default must stay declared")
	assert.True(t, entry.Required)
	assert.False(t, entry.Sensitive)
	assertNoOptionalUserConfigWithoutDefault(t, got)
}

// A suffix allowlist cannot name {shop}: SHOPIFY_SHOP has no
// _BASE_URL-style ending, but the printed CLI still reads it before
// the first request. The installer prompt has to collect it alongside
// the credential the binary reads.
func TestWriteManifestForGenerate_IncludesRequiredEndpointTemplateVar(t *testing.T) {
	apiSpec := &spec.APISpec{
		Name:                 "shopify",
		Version:              "2026-04",
		BaseURL:              "https://{shop}.myshopify.com/admin/api/2026-04",
		EndpointTemplateVars: []string{"shop"},
		Owner:                "test-owner",
		OwnerName:            "Test Author",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "X-Shopify-Access-Token",
			EnvVars: []string{"SHOPIFY_ACCESS_TOKEN"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/shopify-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"orders": {
				Description: "Orders",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/orders", Description: "List orders"},
				},
			},
		},
	}

	dir := filepath.Join(t.TempDir(), "shopify-pp-cli")
	require.NoError(t, generator.New(apiSpec, dir).Generate())

	configSrc, err := os.ReadFile(filepath.Join(dir, "internal", "config", "config.go"))
	require.NoError(t, err)
	require.Contains(t, string(configSrc), `cliutil.EnvOverride("SHOPIFY_SHOP")`,
		"generated config.go must remain the {shop} env source this test is proving")

	require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "shopify",
		OutputDir: dir,
		Spec:      apiSpec,
	}))

	got := readMCPBManifest(t, dir)
	assert.Equal(t, "${user_config.shopify_shop}", got.Server.MCPConfig.Env["SHOPIFY_SHOP"])
	assert.Equal(t, "${user_config.shopify_access_token}", got.Server.MCPConfig.Env["SHOPIFY_ACCESS_TOKEN"])
	_, hasProfile := got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"]
	assert.False(t, hasProfile, "tenant profile selector is not a credential the binary reads")

	entry, ok := got.UserConfig["shopify_shop"]
	require.True(t, ok, "generated MCPB manifest must prompt for SHOPIFY_SHOP")
	assert.Equal(t, "SHOPIFY_SHOP", entry.Title)
	assert.True(t, entry.Required)
	assert.False(t, entry.Sensitive)
	assert.Contains(t, entry.Description, "{shop}")
}

func TestWriteManifestForGenerate_CollidingEndpointOverrideAgreesWithGetenv(t *testing.T) {
	apiSpec := &spec.APISpec{
		Name:                 "shopify",
		Version:              "2026-04",
		BaseURL:              "https://{shop}.myshopify.com/admin/api/2026-04",
		EndpointTemplateVars: []string{"shop"},
		EndpointTemplateEnvOverrides: map[string]string{
			"shop": "SHOPIFY_ACCESS_TOKEN",
		},
		Owner:     "test-owner",
		OwnerName: "Test Author",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "X-Shopify-Access-Token",
			EnvVars: []string{"SHOPIFY_ACCESS_TOKEN"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/shopify-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"orders": {
				Description: "Orders",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/orders", Description: "List orders"},
				},
			},
		},
	}

	dir := filepath.Join(t.TempDir(), "shopify-pp-cli")
	require.NoError(t, generator.New(apiSpec, dir).Generate())

	configSrc, err := os.ReadFile(filepath.Join(dir, "internal", "config", "config.go"))
	require.NoError(t, err)
	shopGetenv := extractEndpointGetenv(t, string(configSrc), "_SHOP")
	require.Equal(t, "SHOPIFY_SHOP", shopGetenv,
		"rejected {shop} → ACCESS_TOKEN override must generate the default shop Getenv, not the credential name")

	require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "shopify",
		OutputDir: dir,
		Spec:      apiSpec,
	}))

	cli, err := ReadCLIManifest(dir)
	require.NoError(t, err)
	_, hasOverride := cli.EndpointTemplateEnvOverrides["shop"]
	assert.False(t, hasOverride, "stored override must be dropped so a later manifest write cannot re-bind the credential name")

	got := readMCPBManifest(t, dir)
	require.Contains(t, got.Server.MCPConfig.Env, shopGetenv,
		"MCPB env key must be the generated {shop} Getenv")
	assert.Equal(t, "${user_config."+userConfigKey(shopGetenv)+"}", got.Server.MCPConfig.Env[shopGetenv])
	assert.Equal(t, "${user_config.shopify_access_token}", got.Server.MCPConfig.Env["SHOPIFY_ACCESS_TOKEN"])
	tokenField, hasTokenField := got.UserConfig["shopify_access_token"]
	require.True(t, hasTokenField, "installer must prompt for the credential the binary reads")
	assert.True(t, tokenField.Sensitive)
	_, hasProfile := got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"]
	assert.False(t, hasProfile)
	shop, ok := got.UserConfig[userConfigKey(shopGetenv)]
	require.True(t, ok)
	assert.False(t, shop.Sensitive)
}

// A later MCPB refresh does not regenerate client source. If generate already
// dropped a colliding {shop} → ACCESS_TOKEN override, the printed Getenv is
// SHOPIFY_SHOP and the installer must follow it. If the existing tree still
// Getenvs the credential name, rebinding to SHOPIFY_SHOP leaves the first
// request unset. Keep the installer key paired with the scan-confirmed
// Getenv and mask it so it does not sit unmasked beside the profile selector.
func TestWriteMCPBManifest_LegacyCollidingGetenvKeepsInstallerAligned(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "internal", "platform"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "internal", "platform", "profile.go"), []byte("package platform\n"), 0o644))
	writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() {
	_ = os.Getenv("SHOPIFY_ACCESS_TOKEN")
}
`)
	writeManifest(t, dir, CLIManifest{
		APIName:     "shopify",
		DisplayName: "Shopify",
		CLIName:     "shopify-pp-cli",
		MCPBinary:   "shopify-pp-mcp",
		MCPReady:    "full",
		AuthType:    "api_key",
		AuthEnvVars: []string{"SHOPIFY_ACCESS_TOKEN"},
		AuthEnvVarSpecs: []spec.AuthEnvVar{{
			Name: "SHOPIFY_ACCESS_TOKEN", Kind: spec.AuthEnvVarKindPerCall,
			Required: true, Sensitive: true,
		}},
		EndpointTemplateVars:         []string{"shop"},
		EndpointTemplateEnvOverrides: map[string]string{"shop": "SHOPIFY_ACCESS_TOKEN"},
	})

	require.NoError(t, WriteMCPBManifest(dir))
	got := readMCPBManifest(t, dir)

	require.Contains(t, got.Server.MCPConfig.Env, "SHOPIFY_ACCESS_TOKEN",
		"manifest-only refresh must collect the Getenv the existing client still reads")
	assert.Equal(t, "${user_config.shopify_access_token}", got.Server.MCPConfig.Env["SHOPIFY_ACCESS_TOKEN"])
	_, hasShop := got.Server.MCPConfig.Env["SHOPIFY_SHOP"]
	assert.False(t, hasShop, "must not silently rebind the installer to the default shop name")

	_, hasProfile := got.Server.MCPConfig.Env["PRINTING_PRESS_CLIENT_PROFILE"]
	assert.False(t, hasProfile)

	token, ok := got.UserConfig["shopify_access_token"]
	require.True(t, ok, "legacy colliding Getenv must stay on the installer")
	assert.Equal(t, "SHOPIFY_ACCESS_TOKEN", token.Title)
	assert.True(t, token.Sensitive, "credential-named shop binding must stay masked beside the profile selector")
	assert.True(t, token.Required)

	require.NoError(t, WriteCLIManifest(dir, CLIManifest{
		SchemaVersion:                CurrentCLIManifestSchemaVersion,
		APIName:                      "shopify",
		CLIName:                      "shopify-pp-cli",
		MCPBinary:                    "shopify-pp-mcp",
		MCPReady:                     "full",
		AuthType:                     "api_key",
		AuthEnvVars:                  []string{"SHOPIFY_ACCESS_TOKEN"},
		EndpointTemplateVars:         []string{"shop"},
		EndpointTemplateEnvOverrides: map[string]string{"shop": "SHOPIFY_ACCESS_TOKEN"},
	}))
	cli, err := ReadCLIManifest(dir)
	require.NoError(t, err)
	assert.Equal(t, "SHOPIFY_ACCESS_TOKEN", cli.EndpointTemplateEnvOverrides["shop"],
		"CLI manifest write must keep the scan-confirmed colliding override")
}

func TestAlignPrefixedEnvName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		envName string
		apiName string
		want    string
	}{
		{name: "stale default after hyphenated rename", envName: "SHOPIFY_SHOP", apiName: "shopify-alt", want: "SHOPIFY_ALT_SHOP"},
		{name: "already current prefix", envName: "SHOPIFY_SHOP", apiName: "shopify", want: "SHOPIFY_SHOP"},
		{name: "custom suffix under old prefix", envName: "SHOPIFY_STORE", apiName: "shopify-alt", want: "SHOPIFY_ALT_STORE"},
		{name: "foreign override stays", envName: "ST_TENANT_ID", apiName: "servicetitan-alt", want: "ST_TENANT_ID"},
		{name: "bare prefix", envName: "SHOPIFY", apiName: "shopify-alt", want: "SHOPIFY_ALT"},
		{name: "empty name", envName: "", apiName: "shopify-alt", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, alignPrefixedEnvName(tt.envName, tt.apiName))
		})
	}
}

// Rename rewrites generated os.Getenv names that begin with the old CLI
// prefix, but used to leave EndpointTemplateEnvOverrides on the old
// name. The installer then collected SHOPIFY_SHOP while the client read
// SHOPIFY_ALT_SHOP. This print-then-rename proof is the contract: the
// MCPB env key must be the rewritten Getenv.
func TestRenameCLI_PlatformProfileEndpointEnvMatchesRewrittenGetenv(t *testing.T) {
	apiSpec := &spec.APISpec{
		Name:                 "shopify",
		Version:              "2026-04",
		BaseURL:              "https://{shop}.myshopify.com/admin/api/2026-04",
		EndpointTemplateVars: []string{"shop"},
		EndpointTemplateEnvOverrides: map[string]string{
			"shop": "SHOPIFY_SHOP",
		},
		Owner:     "test-owner",
		OwnerName: "Test Author",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "X-Shopify-Access-Token",
			EnvVars: []string{"SHOPIFY_ACCESS_TOKEN"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/shopify-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"orders": {
				Description: "Orders",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/orders", Description: "List orders"},
				},
			},
		},
	}

	root := t.TempDir()
	cliDir := filepath.Join(root, "shopify-pp-cli")
	require.NoError(t, generator.New(apiSpec, cliDir).Generate())
	require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "shopify",
		OutputDir: cliDir,
		Spec:      apiSpec,
	}))

	_, err := os.Stat(filepath.Join(cliDir, "internal", "platform", "profile.go"))
	require.NoError(t, err, "fixture must be a platform-profile CLI so the rename hits the profile+endpoint bind path")

	preConfig, err := os.ReadFile(filepath.Join(cliDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	require.Contains(t, string(preConfig), `cliutil.EnvOverride("SHOPIFY_SHOP")`)

	preManifest := readMCPBManifest(t, cliDir)
	require.Contains(t, preManifest.Server.MCPConfig.Env, "SHOPIFY_SHOP")

	_, err = RenameCLI(cliDir, "shopify-pp-cli", "shopify-alt-pp-cli", "shopify")
	require.NoError(t, err)

	newDir := filepath.Join(root, naming.LibraryDirName("shopify-alt-pp-cli"))
	configSrc, err := os.ReadFile(filepath.Join(newDir, "internal", "config", "config.go"))
	require.NoError(t, err)
	rewritten := extractEndpointGetenv(t, string(configSrc), "_SHOP")
	require.NotEqual(t, "SHOPIFY_SHOP", rewritten, "rename must rewrite the generated {shop} env read")
	require.Contains(t, string(configSrc), `cliutil.EnvOverride("`+rewritten+`")`)
	require.NotContains(t, string(configSrc), `cliutil.EnvOverride("SHOPIFY_SHOP")`)

	got := readMCPBManifest(t, newDir)
	assert.Equal(t, "${user_config."+userConfigKey(rewritten)+"}", got.Server.MCPConfig.Env[rewritten],
		"MCPB manifest must collect the rewritten Getenv, not the pre-rename override")
	_, stale := got.Server.MCPConfig.Env["SHOPIFY_SHOP"]
	assert.False(t, stale, "stale SHOPIFY_SHOP must not remain on the installer prompt")
	assert.Equal(t, "${user_config.shopify_access_token}", got.Server.MCPConfig.Env["SHOPIFY_ACCESS_TOKEN"],
		"rename must keep the credential the binary reads")

	cliData, err := os.ReadFile(filepath.Join(newDir, CLIManifestFilename))
	require.NoError(t, err)
	var cli CLIManifest
	require.NoError(t, json.Unmarshal(cliData, &cli))
	assert.Equal(t, rewritten, cli.EndpointTemplateEnvOverrides["shop"],
		"stored override must move with the generated Getenv so a later manifest write stays paired")
}

func TestAlignEndpointTemplateEnvNamesScanConfirmed(t *testing.T) {
	t.Parallel()

	t.Run("rewrites stale override when generated client already moved", func(t *testing.T) {
		dir := t.TempDir()
		writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() { _ = os.Getenv("SHOPIFY_ALT_SHOP") }
`)
		got := alignEndpointTemplateEnvNames(dir, CLIManifest{
			APIName:                      "shopify-alt",
			EndpointTemplateVars:         []string{"shop"},
			EndpointTemplateEnvOverrides: map[string]string{"shop": "SHOPIFY_SHOP"},
		})
		assert.Equal(t, "SHOPIFY_ALT_SHOP", got.EndpointTemplateEnvOverrides["shop"])
	})

	t.Run("keeps vendor-short override the generated client still reads", func(t *testing.T) {
		dir := t.TempDir()
		writeConfigFile(t, dir, "config.go", `package config

import "os"

func Load() { _ = os.Getenv("SHOPIFY_SHOP") }
`)
		original := CLIManifest{
			APIName:                      "shopify-plus",
			EndpointTemplateVars:         []string{"shop"},
			EndpointTemplateEnvOverrides: map[string]string{"shop": "SHOPIFY_SHOP"},
		}
		got := alignEndpointTemplateEnvNames(dir, original)
		assert.Equal(t, "SHOPIFY_SHOP", got.EndpointTemplateEnvOverrides["shop"])
	})
}

func extractEndpointGetenv(t *testing.T, src, suffix string) string {
	t.Helper()
	re := regexp.MustCompile(`(?:os\.Getenv|cliutil\.EnvOverride)\("([^"]+` + regexp.QuoteMeta(suffix) + `)"\)`)
	matches := re.FindAllStringSubmatch(src, -1)
	require.NotEmpty(t, matches, "expected a Getenv/EnvOverride ending in %s", suffix)
	require.Len(t, matches[0], 2)
	return matches[0][1]
}

func assertNoOptionalUserConfigWithoutDefault(t *testing.T, got MCPBManifest) {
	t.Helper()
	for key, entry := range got.UserConfig {
		envName := ""
		for name, binding := range got.Server.MCPConfig.Env {
			if binding == "${user_config."+key+"}" {
				envName = name
				break
			}
		}
		if envName == "" {
			continue
		}
		if !entry.Required && strings.TrimSpace(entry.Default) == "" {
			t.Fatalf("user_config[%s] is optional without default but mcp_config.env binds %s", key, envName)
		}
	}
}

// Sanity check that MCPBVar json round-trips the new Sensitive+Required flags.
func TestMCPBVarRoundtripFlags(t *testing.T) {
	in := MCPBVar{Type: "string", Title: "X", Sensitive: true, Required: true}
	data, err := json.Marshal(in)
	require.NoError(t, err)
	var out MCPBVar
	require.NoError(t, json.Unmarshal(data, &out))
	assert.Equal(t, in, out)
}

func TestIsDeniedDiscoveredEnvVar(t *testing.T) {
	t.Parallel()
	denied := []string{
		"APPDATA", "appdata", "LOCALAPPDATA", "PROGRAMFILES", "PROGRAMFILES(X86)",
		"PROGRAMDATA", "PATH", "TEMP", "TMP", "TMPDIR", "USERNAME", "HOMEDRIVE",
		"HOMEPATH", "HOME", "USERPROFILE", "XDG_RUNTIME_DIR", "xdg_custom_dir",
		"HUDU_CONFIG", "PRINTING_PRESS_VERIFY",
	}
	for _, name := range denied {
		assert.Truef(t, isDeniedDiscoveredEnvVar(name), "%s must be denied", name)
	}
	kept := []string{
		"RENTALWORKS_HOME_USERNAME", "SAMPLEBOOK_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS",
		"SAMPLEBOOK_QUOTA_PROJECT", "NOTXDG_CACHE_HOME",
	}
	for _, name := range kept {
		assert.Falsef(t, isDeniedDiscoveredEnvVar(name), "%s must stay eligible", name)
	}
	assert.False(t, isPlatformEnvVar("HUDU_CONFIG"), "config-file suffix is a scrape filter, not a platform var")
	assert.False(t, isPlatformEnvVar("SERVICE_ACCOUNT_CONFIG"))
	assert.True(t, isPlatformEnvVar("APPDATA"))
}

func TestDiscoveredEnvLooksSensitive(t *testing.T) {
	t.Parallel()
	sensitive := []string{
		"FOO_API_KEY", "FOO_TOKEN", "FOO_PASSWORD", "FOO_SECRET", "FOO_PRIVATE_KEY",
		"SESSION_COOKIE", "COOKIE_HEADER", "SERVICE_KEY", "KEY",
	}
	for _, name := range sensitive {
		assert.Truef(t, discoveredEnvLooksSensitive(name), "%s", name)
	}
	plain := []string{
		"GOOGLE_APPLICATION_CREDENTIALS", "GEMINI_NOTEBOOK_QUOTA_PROJECT", "N8N_URL",
		"FACEBOOK_MARKET_DEBUG_GRAPHQL", "UNIFI_READ_ONLY", "UNIFI_INSECURE_SKIP_VERIFY",
		"LOOPS_SEND_JOURNAL_DIR", "FOO_USERNAME", "TURKEY", "APPDATA",
	}
	for _, name := range plain {
		assert.Falsef(t, discoveredEnvLooksSensitive(name), "%s", name)
	}
}

func TestReconcileMCPBManifest_PlatformAndOptionalScrapes(t *testing.T) {
	dir := t.TempDir()
	cli := CLIManifest{
		APIName:     "samplebook",
		DisplayName: "Sample Book",
		MCPBinary:   "samplebook-pp-mcp",
		AuthType:    "api_key",
		AuthEnvVarSpecs: []spec.AuthEnvVar{
			{Name: "SAMPLEBOOK_API_KEY", Kind: spec.AuthEnvVarKindPerCall, Required: true, Sensitive: true},
			{Name: "SAMPLEBOOK_CLIENT_ID", Kind: spec.AuthEnvVarKindAuthFlowInput, Required: true, Sensitive: false},
			{Name: "SAMPLEBOOK_OPTIONAL_TOKEN", Kind: spec.AuthEnvVarKindPerCall, Required: false, Sensitive: true},
		},
	}
	writeMCPBManifest(t, dir, MCPBManifest{
		Name:   "samplebook-pp-mcp",
		Server: MCPBServer{MCPConfig: MCPBLaunchSpec{}},
	})
	writeConfigFile(t, dir, "hooks.go", `package config

import "os"

func probe() {
	_ = os.Getenv("APPDATA")
	_ = os.Getenv("LOCALAPPDATA")
	_ = os.Getenv("PROGRAMFILES")
	_ = os.Getenv("PROGRAMFILES(X86)")
	_ = os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")
	_ = os.Getenv("SAMPLEBOOK_QUOTA_PROJECT")
	_ = os.Getenv("SAMPLEBOOK_DEBUG_HTTP")
	_ = os.Getenv("SAMPLEBOOK_READ_ONLY")
	_ = os.Getenv("SAMPLEBOOK_API_KEY")
	_ = os.Getenv("SAMPLEBOOK_CLIENT_ID")
	_ = os.Getenv("SAMPLEBOOK_OPTIONAL_TOKEN")
	_ = os.Getenv("SAMPLEBOOK_REFRESH_TOKEN")
}
`)

	require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))
	got := readMCPBManifest(t, dir)

	for _, name := range []string{"APPDATA", "LOCALAPPDATA", "PROGRAMFILES", "PROGRAMFILES(X86)"} {
		_, declared := got.Server.MCPConfig.Env[name]
		assert.Falsef(t, declared, "%s must not be an install prompt", name)
		_, configured := got.UserConfig[userConfigKey(name)]
		assert.Falsef(t, configured, "%s must not be user_config", name)
	}

	apiKey := got.UserConfig["samplebook_api_key"]
	assert.True(t, apiKey.Required, "spec-declared API key stays required")
	assert.True(t, apiKey.Sensitive)

	clientID := got.UserConfig["samplebook_client_id"]
	assert.True(t, clientID.Required, "spec required flag stays required")
	assert.False(t, clientID.Sensitive, "spec sensitive:false wins over a public client id")

	optionalToken := got.UserConfig["samplebook_optional_token"]
	assert.False(t, optionalToken.Required, "spec required:false must not be upgraded by the auth type")
	assert.True(t, optionalToken.Sensitive)

	for _, key := range []string{"google_application_credentials", "samplebook_quota_project", "samplebook_debug_http", "samplebook_read_only"} {
		entry, ok := got.UserConfig[key]
		require.Truef(t, ok, "%s should be declared optional", key)
		assert.Falsef(t, entry.Required, "%s", key)
		assert.Falsef(t, entry.Sensitive, "%s", key)
		assert.Contains(t, entry.Description, "Optional.")
	}

	refresh := got.UserConfig["samplebook_refresh_token"]
	assert.False(t, refresh.Required, "scraped alternate credential must not block install")
	assert.True(t, refresh.Sensitive)
}

func TestReconcileMCPBManifest_AuthOptionalDemotesSpecCredential(t *testing.T) {
	dir := t.TempDir()
	cli := CLIManifest{
		APIName:      "samplebook",
		MCPBinary:    "samplebook-pp-mcp",
		AuthType:     "api_key",
		AuthOptional: true,
		AuthEnvVars:  []string{"SAMPLEBOOK_API_KEY"},
	}
	writeMCPBManifest(t, dir, MCPBManifest{Name: "samplebook-pp-mcp", Server: MCPBServer{}})
	writeConfigFile(t, dir, "hooks.go", `package config

import "os"

func probe() { _ = os.Getenv("SAMPLEBOOK_API_KEY") }
`)

	require.NoError(t, reconcileMCPBManifestFromClient(dir, cli))
	got := readMCPBManifest(t, dir)
	entry := got.UserConfig["samplebook_api_key"]
	assert.False(t, entry.Required)
	assert.True(t, entry.Sensitive)
}

func TestWriteMCPBManifest_KeepsDeclaredConfigNamesAndSpecUpdates(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, "hooks.go", `package config

import "os"

func probe() {
	_ = os.Getenv("APPDATA")
	_ = os.Getenv("SERVICE_ACCOUNT_CONFIG")
	_ = os.Getenv("SHOP_CONFIG")
}
`)
	manifest := CLIManifest{
		APIName:                      "samplebook",
		DisplayName:                  "Sample Book",
		CLIName:                      "samplebook-pp-cli",
		MCPBinary:                    "samplebook-pp-mcp",
		MCPReady:                     "full",
		AuthType:                     "api_key",
		AuthEnvVars:                  []string{"SERVICE_ACCOUNT_CONFIG"},
		EndpointTemplateVars:         []string{"shop"},
		EndpointTemplateEnvOverrides: map[string]string{"shop": "SHOP_CONFIG"},
	}
	writeManifest(t, dir, manifest)

	require.NoError(t, WriteMCPBManifest(dir))
	first := readMCPBManifest(t, dir)
	assert.Contains(t, first.Server.MCPConfig.Env, "SERVICE_ACCOUNT_CONFIG")
	assert.Contains(t, first.Server.MCPConfig.Env, "SHOP_CONFIG")
	assert.True(t, first.UserConfig["service_account_config"].Required)
	assert.True(t, first.UserConfig["shop_config"].Required)

	first.Server.MCPConfig.Env["APPDATA"] = "${user_config.appdata}"
	first.UserConfig["appdata"] = MCPBVar{Type: "string", Title: "APPDATA", Required: true, Sensitive: true}
	writeMCPBManifest(t, dir, first)

	require.NoError(t, WriteMCPBManifest(dir))
	second := readMCPBManifest(t, dir)
	assert.Contains(t, second.Server.MCPConfig.Env, "SERVICE_ACCOUNT_CONFIG")
	assert.Contains(t, second.Server.MCPConfig.Env, "SHOP_CONFIG")
	assert.True(t, second.UserConfig["service_account_config"].Required)
	_, hasAppData := second.Server.MCPConfig.Env["APPDATA"]
	assert.False(t, hasAppData)
	_, hasAppConfig := second.UserConfig["appdata"]
	assert.False(t, hasAppConfig)

	manifest.AuthOptional = true
	manifest.EndpointTemplateVarDefaults = map[string]string{"shop": "acme"}
	writeManifest(t, dir, manifest)
	require.NoError(t, WriteMCPBManifest(dir))
	updated := readMCPBManifest(t, dir)
	assert.False(t, updated.UserConfig["service_account_config"].Required, "auth.optional must clear a previously generated requirement")
	assert.Contains(t, updated.UserConfig["service_account_config"].Description, "Optional.")
	shop := updated.UserConfig["shop_config"]
	assert.False(t, shop.Required, "an endpoint default must clear a previously generated requirement")
	assert.Equal(t, "acme", shop.Default)
	assert.Contains(t, updated.Server.MCPConfig.Env, "SERVICE_ACCOUNT_CONFIG")
	assert.Contains(t, updated.Server.MCPConfig.Env, "SHOP_CONFIG")
}

func TestWriteMCPBManifest_PreservesOperatorEditsAndRepairsLegacyScrapes(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, "hooks.go", `package config

import "os"

func probe() {
	_ = os.Getenv("APPDATA")
	_ = os.Getenv("SAMPLEBOOK_API_KEY")
	_ = os.Getenv("SAMPLEBOOK_QUOTA_PROJECT")
	_ = os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")
}
`)
	writeManifest(t, dir, CLIManifest{
		APIName:     "samplebook",
		DisplayName: "Sample Book",
		CLIName:     "samplebook-pp-cli",
		MCPBinary:   "samplebook-pp-mcp",
		MCPReady:    "full",
		AuthType:    "api_key",
		AuthEnvVars: []string{"SAMPLEBOOK_API_KEY"},
	})
	writeMCPBManifest(t, dir, MCPBManifest{
		ManifestVersion: MCPBManifestVersion,
		Name:            "samplebook-pp-mcp",
		Server: MCPBServer{MCPConfig: MCPBLaunchSpec{Env: map[string]string{
			"SAMPLEBOOK_API_KEY":             "${user_config.samplebook_api_key}",
			"SAMPLEBOOK_QUOTA_PROJECT":       "${user_config.samplebook_quota_project}",
			"GOOGLE_APPLICATION_CREDENTIALS": "${user_config.google_application_credentials}",
			"APPDATA":                        "${user_config.appdata}",
			"NOTES_DIR":                      "${user_config.notes_dir}",
		}}},
		UserConfig: map[string]MCPBVar{
			"samplebook_api_key": {
				Type: "string", Title: "Operator token", Description: "Operator kept this optional for ADC.",
				Required: false, Sensitive: true,
			},
			"samplebook_quota_project":       {Type: "string", Title: "SAMPLEBOOK_QUOTA_PROJECT", Required: true, Sensitive: true},
			"google_application_credentials": {Type: "string", Title: "GOOGLE_APPLICATION_CREDENTIALS", Required: true, Sensitive: true},
			"appdata":                        {Type: "string", Title: "APPDATA", Required: true, Sensitive: true},
			"notes_dir":                      {Type: "string", Title: "Notes directory", Description: "Operator-added path.", Required: false},
		},
	})

	require.NoError(t, WriteMCPBManifest(dir))
	first := readMCPBManifest(t, dir)
	apiKey := first.UserConfig["samplebook_api_key"]
	assert.False(t, apiKey.Required, "operator cleared required on the spec credential")
	assert.True(t, apiKey.Sensitive)
	assert.Equal(t, "Operator kept this optional for ADC.", apiKey.Description)
	assert.Equal(t, "Operator token", apiKey.Title)

	quota := first.UserConfig["samplebook_quota_project"]
	assert.False(t, quota.Required, "legacy required+sensitive scrape is repaired")
	assert.False(t, quota.Sensitive)
	assert.Contains(t, quota.Description, "Optional.")

	adc := first.UserConfig["google_application_credentials"]
	assert.False(t, adc.Required)
	assert.False(t, adc.Sensitive)

	_, hasAppData := first.Server.MCPConfig.Env["APPDATA"]
	assert.False(t, hasAppData)
	_, hasAppConfig := first.UserConfig["appdata"]
	assert.False(t, hasAppConfig)

	_, hasNotes := first.UserConfig["notes_dir"]
	assert.False(t, hasNotes, "a prompt the classifier does not emit is not restored")
	_, hasNotesEnv := first.Server.MCPConfig.Env["NOTES_DIR"]
	assert.False(t, hasNotesEnv)

	require.NoError(t, WriteMCPBManifest(dir))
	second := readMCPBManifest(t, dir)
	assert.Equal(t, first, second, "a second publish-style refresh must keep the operator correction")
}

func TestMergeOperatorMCPBUserConfig(t *testing.T) {
	t.Parallel()
	cli := CLIManifest{AuthType: "api_key", AuthEnvVars: []string{"FOO_API_KEY"}}

	t.Run("legacy scrape is repaired without a preserve warning", func(t *testing.T) {
		existing := MCPBManifest{
			Server: MCPBServer{MCPConfig: MCPBLaunchSpec{Env: map[string]string{
				"FOO_QUOTA_PROJECT": "${user_config.foo_quota_project}",
			}}},
			UserConfig: map[string]MCPBVar{
				"foo_quota_project": {Required: true, Sensitive: true, Title: "old"},
			},
		}
		fresh := MCPBManifest{
			Server: MCPBServer{MCPConfig: MCPBLaunchSpec{Env: map[string]string{
				"FOO_QUOTA_PROJECT": "${user_config.foo_quota_project}",
			}}},
			UserConfig: map[string]MCPBVar{
				"foo_quota_project": {Required: false, Sensitive: false, Title: "FOO_QUOTA_PROJECT"},
			},
		}
		merged, warnings, changed := mergeOperatorMCPBUserConfig(existing, fresh, cli)
		assert.False(t, changed)
		assert.Empty(t, warnings)
		assert.False(t, merged.UserConfig["foo_quota_project"].Required)
		assert.Equal(t, "FOO_QUOTA_PROJECT", merged.UserConfig["foo_quota_project"].Title)
	})

	t.Run("spec credential relaxation is preserved", func(t *testing.T) {
		existing := MCPBManifest{UserConfig: map[string]MCPBVar{
			"foo_api_key": {Type: "string", Title: "kept", Required: false, Sensitive: true},
		}}
		fresh := MCPBManifest{UserConfig: map[string]MCPBVar{
			"foo_api_key": {Type: "string", Title: "FOO_API_KEY", Required: true, Sensitive: true},
		}}
		merged, warnings, changed := mergeOperatorMCPBUserConfig(existing, fresh, cli)
		assert.True(t, changed)
		require.Len(t, warnings, 1)
		assert.Contains(t, warnings[0], "preserving operator MCPB user_config foo_api_key")
		assert.False(t, merged.UserConfig["foo_api_key"].Required)
		assert.Equal(t, "kept", merged.UserConfig["foo_api_key"].Title)
	})

	t.Run("platform var is stripped from a fresh manifest", func(t *testing.T) {
		fresh := MCPBManifest{
			Server: MCPBServer{MCPConfig: MCPBLaunchSpec{Env: map[string]string{
				"APPDATA":     "${user_config.appdata}",
				"FOO_API_KEY": "${user_config.foo_api_key}",
			}}},
			UserConfig: map[string]MCPBVar{
				"appdata":     {Required: true, Sensitive: true},
				"foo_api_key": {Required: true, Sensitive: true},
			},
		}
		merged, warnings, changed := mergeOperatorMCPBUserConfig(fresh, fresh, cli)
		assert.True(t, changed)
		assert.Contains(t, warnings, "omitting platform env var APPDATA from MCPB user_config")
		_, hasEnv := merged.Server.MCPConfig.Env["APPDATA"]
		assert.False(t, hasEnv)
		_, hasUser := merged.UserConfig["appdata"]
		assert.False(t, hasUser)
		assert.True(t, merged.UserConfig["foo_api_key"].Required)
	})

	t.Run("partial operator flags on a scrape are preserved", func(t *testing.T) {
		existing := MCPBManifest{UserConfig: map[string]MCPBVar{
			"foo_quota_project": {Type: "string", Title: "Quota", Required: false, Sensitive: true},
		}}
		fresh := MCPBManifest{UserConfig: map[string]MCPBVar{
			"foo_quota_project": {Type: "string", Title: "FOO_QUOTA_PROJECT", Required: false, Sensitive: false},
		}}
		merged, warnings, changed := mergeOperatorMCPBUserConfig(existing, fresh, cli)
		assert.True(t, changed)
		require.Len(t, warnings, 1)
		assert.Contains(t, warnings[0], "required=false sensitive=true")
		assert.True(t, merged.UserConfig["foo_quota_project"].Sensitive)
		assert.False(t, merged.UserConfig["foo_quota_project"].Required)
		assert.Equal(t, "Quota", merged.UserConfig["foo_quota_project"].Title)
	})

	t.Run("classifier-omitted entry is not restored", func(t *testing.T) {
		existing := MCPBManifest{
			Server: MCPBServer{MCPConfig: MCPBLaunchSpec{Env: map[string]string{
				"NOTES_DIR": "${user_config.notes_dir}",
			}}},
			UserConfig: map[string]MCPBVar{
				"notes_dir": {Type: "string", Title: "Notes", Description: "added"},
			},
		}
		fresh := MCPBManifest{}
		merged, warnings, changed := mergeOperatorMCPBUserConfig(existing, fresh, cli)
		assert.False(t, changed)
		assert.Empty(t, warnings)
		_, hasNotes := merged.UserConfig["notes_dir"]
		assert.False(t, hasNotes)
		_, hasEnv := merged.Server.MCPConfig.Env["NOTES_DIR"]
		assert.False(t, hasEnv)
	})

	t.Run("declared config name is kept", func(t *testing.T) {
		entry := MCPBVar{Type: "string", Title: "SERVICE_ACCOUNT_CONFIG", Description: "Sets SERVICE_ACCOUNT_CONFIG for the Sample Book MCP server.", Required: true, Sensitive: true}
		manifest := MCPBManifest{
			Server: MCPBServer{MCPConfig: MCPBLaunchSpec{Env: map[string]string{
				"SERVICE_ACCOUNT_CONFIG": "${user_config.service_account_config}",
				"SHOP_CONFIG":            "${user_config.shop_config}",
			}}},
			UserConfig: map[string]MCPBVar{
				"service_account_config": entry,
				"shop_config":            {Type: "string", Title: "SHOP_CONFIG", Description: "Sets SHOP_CONFIG for the endpoint template variable {shop}.", Required: true},
			},
		}
		merged, warnings, changed := mergeOperatorMCPBUserConfig(manifest, manifest, CLIManifest{
			AuthType:    "api_key",
			AuthEnvVars: []string{"SERVICE_ACCOUNT_CONFIG"},
		})
		assert.False(t, changed)
		assert.Empty(t, warnings)
		assert.True(t, merged.UserConfig["service_account_config"].Required)
		assert.Contains(t, merged.Server.MCPConfig.Env, "SERVICE_ACCOUNT_CONFIG")
		assert.Contains(t, merged.Server.MCPConfig.Env, "SHOP_CONFIG")
	})

	t.Run("generated required yields when the spec stops requiring it", func(t *testing.T) {
		existing := MCPBManifest{UserConfig: map[string]MCPBVar{
			"foo_api_key": {Type: "string", Title: "FOO_API_KEY", Description: "Sets FOO_API_KEY for the Foo MCP server.", Required: true, Sensitive: true},
		}}
		fresh := MCPBManifest{UserConfig: map[string]MCPBVar{
			"foo_api_key": {Type: "string", Title: "FOO_API_KEY", Description: "Optional. Sets FOO_API_KEY for the Foo MCP server.", Required: false, Sensitive: true},
		}}
		merged, warnings, changed := mergeOperatorMCPBUserConfig(existing, fresh, cli)
		assert.False(t, changed)
		assert.Empty(t, warnings)
		assert.False(t, merged.UserConfig["foo_api_key"].Required)
		assert.Contains(t, merged.UserConfig["foo_api_key"].Description, "Optional.")
	})

	t.Run("endpoint default replaces a generated requirement", func(t *testing.T) {
		existing := MCPBManifest{UserConfig: map[string]MCPBVar{
			"shop_config": {Type: "string", Title: "SHOP_CONFIG", Description: "Sets SHOP_CONFIG for the endpoint template variable {shop}.", Required: true},
		}}
		fresh := MCPBManifest{UserConfig: map[string]MCPBVar{
			"shop_config": {Type: "string", Title: "SHOP_CONFIG", Description: "Sets SHOP_CONFIG for the endpoint template variable {shop}.", Required: false, Default: "acme"},
		}}
		merged, warnings, changed := mergeOperatorMCPBUserConfig(existing, fresh, cli)
		assert.False(t, changed)
		assert.Empty(t, warnings)
		assert.False(t, merged.UserConfig["shop_config"].Required)
		assert.Equal(t, "acme", merged.UserConfig["shop_config"].Default)
	})

	t.Run("flag-only relaxation keeps the current generated text", func(t *testing.T) {
		description := "Sets FOO_API_KEY for the Foo MCP server."
		existing := MCPBManifest{UserConfig: map[string]MCPBVar{
			"foo_api_key": {Type: "string", Title: "FOO_API_KEY", Description: description, Required: false, Sensitive: true},
		}}
		fresh := MCPBManifest{UserConfig: map[string]MCPBVar{
			"foo_api_key": {Type: "string", Title: "FOO_API_KEY", Description: description, Required: true, Sensitive: true},
		}}
		merged, warnings, changed := mergeOperatorMCPBUserConfig(existing, fresh, cli)
		assert.True(t, changed)
		require.Len(t, warnings, 1)
		assert.False(t, merged.UserConfig["foo_api_key"].Required)
		assert.Equal(t, description, merged.UserConfig["foo_api_key"].Description)
	})
}

func TestSnapshotAndApplyOperatorMCPBOverridesErrors(t *testing.T) {
	t.Run("missing manifest snapshots as nil", func(t *testing.T) {
		assert.Nil(t, snapshotMCPBManifest(t.TempDir()))
	})

	t.Run("unparseable manifest snapshots as nil", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, MCPBManifestFilename), []byte("{"), 0o644))
		assert.Nil(t, snapshotMCPBManifest(dir))
	})

	t.Run("directory path is not a readable manifest", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, MCPBManifestFilename), 0o755))
		assert.Nil(t, snapshotMCPBManifest(dir))
	})

	t.Run("nil prior does not rewrite", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, MCPBManifestFilename)
		body := []byte("{\n  \"name\": \"keep\"\n}\n")
		require.NoError(t, os.WriteFile(path, body, 0o644))
		require.NoError(t, applyOperatorMCPBOverrides(dir, nil, CLIManifest{}))
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, string(body), string(got))
	})

	t.Run("missing file after a prior snapshot is an error", func(t *testing.T) {
		err := applyOperatorMCPBOverrides(t.TempDir(), &MCPBManifest{}, CLIManifest{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "reading MCPB manifest for operator merge")
	})

	t.Run("invalid fresh manifest is an error", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, MCPBManifestFilename), []byte("{"), 0o644))
		err := applyOperatorMCPBOverrides(dir, &MCPBManifest{Name: "prior"}, CLIManifest{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "parsing MCPB manifest for operator merge")
	})

	t.Run("corrupt manifest is replaced by the writer", func(t *testing.T) {
		dir := t.TempDir()
		writeConfigFile(t, dir, "hooks.go", `package config

import "os"

func probe() { _ = os.Getenv("SAMPLEBOOK_API_KEY") }
`)
		writeManifest(t, dir, CLIManifest{
			APIName:     "samplebook",
			MCPBinary:   "samplebook-pp-mcp",
			MCPReady:    "full",
			AuthType:    "api_key",
			AuthEnvVars: []string{"SAMPLEBOOK_API_KEY"},
		})
		require.NoError(t, os.WriteFile(filepath.Join(dir, MCPBManifestFilename), []byte("not-json"), 0o644))
		require.NoError(t, WriteMCPBManifest(dir))
		got := readMCPBManifest(t, dir)
		assert.True(t, got.UserConfig["samplebook_api_key"].Required)
		assert.True(t, got.UserConfig["samplebook_api_key"].Sensitive)
	})
}

func TestWriteManifestForGenerate_ExcludesPlatformEnvAndOptionalScrapes(t *testing.T) {
	apiSpec := &spec.APISpec{
		Name:      "samplebook",
		Version:   "0.1.0",
		BaseURL:   "https://api.samplebook.test/v1",
		Owner:     "test-owner",
		OwnerName: "Test Author",
		Auth: spec.AuthConfig{
			Type:    "api_key",
			Header:  "x-api-key",
			In:      "header",
			EnvVars: []string{"SAMPLEBOOK_API_KEY"},
		},
		Config: spec.ConfigSpec{
			Format: "toml",
			Path:   "~/.config/samplebook-pp-cli/config.toml",
		},
		Resources: map[string]spec.Resource{
			"notes": {
				Description: "Notes",
				Endpoints: map[string]spec.Endpoint{
					"list": {Method: "GET", Path: "/notes", Description: "List notes"},
				},
			},
		},
	}

	dir := filepath.Join(t.TempDir(), "samplebook-pp-cli")
	require.NoError(t, generator.New(apiSpec, dir).Generate())
	writeConfigFile(t, dir, "hooks.go", `package config

import "os"

func mcpbEnvProbe() {
	_ = os.Getenv("APPDATA")
	_ = os.Getenv("LOCALAPPDATA")
	_ = os.Getenv("PROGRAMFILES")
	_ = os.Getenv("PROGRAMFILES(X86)")
	_ = os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")
	_ = os.Getenv("SAMPLEBOOK_QUOTA_PROJECT")
	_ = os.Getenv("SAMPLEBOOK_DEBUG_HTTP")
	_ = os.Getenv("SAMPLEBOOK_API_KEY")
	_ = os.Getenv("SAMPLEBOOK_REFRESH_TOKEN")
}
`)

	var sawGeneratedAPIKey bool
	require.NoError(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "hooks.go") {
			return nil
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(body), "SAMPLEBOOK_API_KEY") {
			sawGeneratedAPIKey = true
		}
		return nil
	}))
	require.True(t, sawGeneratedAPIKey, "generated CLI must read the spec-declared API key")

	require.NoError(t, WriteManifestForGenerate(GenerateManifestParams{
		APIName:   "samplebook",
		OutputDir: dir,
		Spec:      apiSpec,
	}))

	raw, err := os.ReadFile(filepath.Join(dir, MCPBManifestFilename))
	require.NoError(t, err)
	for _, name := range []string{"APPDATA", "LOCALAPPDATA", "PROGRAMFILES", "PROGRAMFILES(X86)"} {
		assert.NotContains(t, string(raw), name)
	}

	got := readMCPBManifest(t, dir)
	apiKey, ok := got.UserConfig["samplebook_api_key"]
	require.True(t, ok)
	assert.True(t, apiKey.Required)
	assert.True(t, apiKey.Sensitive)
	assert.Equal(t, "${user_config.samplebook_api_key}", got.Server.MCPConfig.Env["SAMPLEBOOK_API_KEY"])

	for _, key := range []string{"google_application_credentials", "samplebook_quota_project", "samplebook_debug_http"} {
		entry, exists := got.UserConfig[key]
		require.Truef(t, exists, "%s", key)
		assert.Falsef(t, entry.Required, "%s", key)
		assert.Falsef(t, entry.Sensitive, "%s", key)
	}
	refresh, ok := got.UserConfig["samplebook_refresh_token"]
	require.True(t, ok)
	assert.False(t, refresh.Required)
	assert.True(t, refresh.Sensitive)
}
