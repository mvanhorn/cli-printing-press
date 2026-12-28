package sessionbridge

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mvanhorn/cli-printing-press/v4/internal/pressauth"
	"github.com/stretchr/testify/assert"
)

func TestIsMetaOrHelpArgs(t *testing.T) {
	assert.True(t, IsMetaOrHelpArgs(nil))
	assert.True(t, IsMetaOrHelpArgs([]string{"--help"}))
	assert.True(t, IsMetaOrHelpArgs([]string{"orders", "-h"}))
	assert.True(t, IsMetaOrHelpArgs([]string{"auth", "status"}))
	assert.True(t, IsMetaOrHelpArgs([]string{"doctor"}))
	assert.True(t, IsMetaOrHelpArgs([]string{"version"}))
	assert.False(t, IsMetaOrHelpArgs([]string{"orders", "list", "--json"}))
	assert.False(t, IsMetaOrHelpArgs([]string{"top"}))
}

func TestResolveCookieEnvVarsSkipsMetaAndCapsLiveTimeout(t *testing.T) {
	t.Setenv("TEST_APP_COOKIES", "")
	t.Setenv("PP_NO_ARDIA_COOKIES", "")

	liveCalled := 0
	liveFn := func(ctx context.Context, _ string) (string, map[string]string, error) {
		liveCalled++
		<-ctx.Done()
		return "", nil, ctx.Err()
	}

	// 1. --help must never trigger live browser cookie lookup.
	got := ResolveCookieEnvVars(context.Background(), CookieEnvOptions{
		Homepage:    "https://www.instacart.com",
		AuthType:    "cookie",
		EnvVarNames: []string{"TEST_APP_COOKIES"},
		ChildArgs:   []string{"--help"},
		Timeout:     25 * time.Millisecond,
		LoadState:   func(string) (*pressauth.State, error) { return nil, errors.New("miss") },
		SaveState:   func(*pressauth.State) error { return nil },
		ResolveLive: liveFn,
	})
	assert.Empty(t, got)
	assert.Equal(t, 0, liveCalled)

	// 2. Non-cookie auth type must never trigger live lookup.
	got = ResolveCookieEnvVars(context.Background(), CookieEnvOptions{
		Homepage:    "https://www.instacart.com",
		AuthType:    "",
		EnvVarNames: []string{"TEST_APP_COOKIES"},
		ChildArgs:   []string{"search", "milk"},
		Timeout:     25 * time.Millisecond,
		LoadState:   func(string) (*pressauth.State, error) { return nil, errors.New("miss") },
		SaveState:   func(*pressauth.State) error { return nil },
		ResolveLive: liveFn,
	})
	assert.Empty(t, got)
	assert.Equal(t, 0, liveCalled)

	// 3. Cookie-auth command respects short timeout and falls back to stale cache if present.
	start := time.Now()
	got = ResolveCookieEnvVars(context.Background(), CookieEnvOptions{
		Homepage:    "https://www.instacart.com",
		AuthType:    "cookie",
		EnvVarNames: []string{"TEST_APP_COOKIES"},
		ChildArgs:   []string{"search", "milk"},
		Timeout:     40 * time.Millisecond,
		LoadState: func(string) (*pressauth.State, error) {
			return &pressauth.State{
				Domain:     "instacart.com",
				CapturedAt: time.Now().UTC().Add(-48 * time.Hour),
				Cookies:    map[string]string{"sid": "stale123"},
			}, nil
		},
		SaveState:   func(*pressauth.State) error { return nil },
		ResolveLive: liveFn,
	})
	assert.Less(t, time.Since(start), time.Second)
	assert.Equal(t, 1, liveCalled)
	assert.Equal(t, []string{"TEST_APP_COOKIES=sid=stale123"}, got)
}

func TestResolveCookieEnvVarsAuthTypes(t *testing.T) {
	t.Setenv("TEST_APP_COOKIES", "")

	for authType, want := range map[string][]string{
		"cookie":         {"TEST_APP_COOKIES=sid=saved"},
		"browser_cookie": {"TEST_APP_COOKIES=sid=saved"},
		"session":        {"TEST_APP_COOKIES=sid=saved"},
		"composed":       {"TEST_APP_COOKIES=sid=saved"},
		" Composed ":     {"TEST_APP_COOKIES=sid=saved"},
		"api_key":        nil,
		"":               nil,
	} {
		t.Run(authType, func(t *testing.T) {
			got := ResolveCookieEnvVars(context.Background(), CookieEnvOptions{
				Homepage:    "https://www.example.com",
				AuthType:    authType,
				EnvVarNames: []string{"TEST_APP_COOKIES"},
				ChildArgs:   []string{"search", "milk"},
				LoadState: func(string) (*pressauth.State, error) {
					return &pressauth.State{
						Domain:     "example.com",
						CapturedAt: time.Now().UTC(),
						Cookies:    map[string]string{"sid": "saved"},
					}, nil
				},
				SaveState: func(*pressauth.State) error { return nil },
				ResolveLive: func(context.Context, string) (string, map[string]string, error) {
					t.Fatal("a fresh snapshot needs no live lookup")
					return "", nil, nil
				},
			})
			assert.Equal(t, want, got)
		})
	}
}

func TestIsDryRunArgs(t *testing.T) {
	assert.True(t, IsDryRunArgs([]string{"orders", "--dry-run"}))
	assert.True(t, IsDryRunArgs([]string{"orders", "--dry-run=true", "--limit", "3"}))
	assert.True(t, IsDryRunArgs([]string{"orders", "--dry-run=false", "--dry-run"}))
	assert.False(t, IsDryRunArgs([]string{"orders", "--dry-run=false"}))
	assert.False(t, IsDryRunArgs([]string{"search", "--", "--dry-run"}))
	assert.False(t, IsDryRunArgs([]string{"orders", "list"}))
}

func TestResolveCookieEnvVarsDryRunNeverSyncsOrSaves(t *testing.T) {
	t.Setenv("TEST_APP_COOKIES", "")
	t.Setenv("PP_NO_ARDIA_COOKIES", "")

	liveCalled, saveCalled := 0, 0
	resolve := func(args []string, state *pressauth.State) []string {
		return ResolveCookieEnvVars(context.Background(), CookieEnvOptions{
			Homepage:    "https://www.instacart.com",
			AuthType:    "cookie",
			EnvVarNames: []string{"TEST_APP_COOKIES"},
			ChildArgs:   args,
			LoadState: func(string) (*pressauth.State, error) {
				if state == nil {
					return nil, errors.New("miss")
				}
				return state, nil
			},
			SaveState: func(*pressauth.State) error { saveCalled++; return nil },
			ResolveLive: func(context.Context, string) (string, map[string]string, error) {
				liveCalled++
				return "sid=live", map[string]string{"sid": "live"}, nil
			},
		})
	}
	stale := &pressauth.State{
		Domain:     "instacart.com",
		CapturedAt: time.Now().UTC().Add(-48 * time.Hour),
		Cookies:    map[string]string{"sid": "stale123"},
	}

	assert.Empty(t, resolve([]string{"orders", "--dry-run"}, nil))
	assert.Equal(t, []string{"TEST_APP_COOKIES=sid=stale123"}, resolve([]string{"orders", "--dry-run"}, stale))
	assert.Zero(t, liveCalled)
	assert.Zero(t, saveCalled)

	assert.Equal(t, []string{"TEST_APP_COOKIES=sid=live"}, resolve([]string{"orders"}, stale))
	assert.Equal(t, 1, liveCalled)
	assert.Equal(t, 1, saveCalled)
}
