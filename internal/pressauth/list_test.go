package pressauth

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestListEmptyDir(t *testing.T) {
	useTempHome(t)

	var out, errOut bytes.Buffer
	gf := &GlobalFlags{}
	if err := runList(&out, &errOut, gf, time.Now().UTC()); err != nil {
		t.Fatalf("runList: %v", err)
	}
	if !strings.Contains(out.String(), "no domains captured yet") {
		t.Errorf("expected empty-state message, got: %q", out.String())
	}
}

func TestListDirMissing(t *testing.T) {
	// Point PRESSAUTH_HOME at a path that doesn't exist on disk.
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	t.Setenv(stateHomeEnv, missing)

	var out, errOut bytes.Buffer
	gf := &GlobalFlags{}
	if err := runList(&out, &errOut, gf, time.Now().UTC()); err != nil {
		t.Fatalf("runList: %v", err)
	}
	if !strings.Contains(out.String(), "no domains captured yet") {
		t.Errorf("expected empty-state message for missing dir, got: %q", out.String())
	}
}

func TestListWithoutKeychain(t *testing.T) {
	home := useTempHome(t)
	stubKeyReader(t, "", nil)
	now := time.Date(2026, 5, 12, 17, 54, 0, 0, time.UTC)
	for domain, expiry := range map[string]time.Time{
		"d.example": {},
		"b.example": now.Add(45 * time.Second),
		"c.example": now.Add(-5 * time.Minute),
		"a.example": now.Add(30 * time.Minute),
	} {
		data, err := json.Marshal(stateFile{Domain: domain, CapturedAt: now, JWTExpiry: expiry, CookiesEncrypted: "opaque-marker"})
		if err != nil {
			t.Fatal(err)
		}
		writeCaptureFile(t, home, domain, string(data))
	}
	for _, asJSON := range []bool{false, true} {
		var out, warnings bytes.Buffer
		if err := runList(&out, &warnings, &GlobalFlags{JSON: asJSON}, now); err != nil {
			t.Fatal(err)
		}
		if warnings.Len() != 0 || strings.Contains(out.String(), "opaque-marker") {
			t.Fatalf("unexpected output %q, warnings %q", out.String(), warnings.String())
		}
		if !asJSON {
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if len(lines) != 5 || strings.Join(strings.Fields(lines[0]), " ") != "DOMAIN CAPTURED EXPIRY STATE" {
				t.Fatal(out.String())
			}
			for i, want := range []string{"valid (30m)", "near-expiry (45s)", "expired (5m ago)", "fresh (no expiry)"} {
				if !strings.HasPrefix(lines[i+1], string(rune('a'+i))+".example ") || !strings.HasSuffix(lines[i+1], want) {
					t.Errorf("row %d: %q", i, lines[i+1])
				}
			}
			continue
		}
		var rows []statusJSON
		if err := json.Unmarshal(out.Bytes(), &rows); err != nil || len(rows) != 4 {
			t.Fatalf("list: %s (%v)", out.String(), err)
		}
		for i, want := range []string{"valid", "near-expiry", "expired", "fresh-no-expiry"} {
			row := rows[i]
			if row.Domain != string(rune('a'+i))+".example" || row.State != want || row.CapturedAt != "2026-05-12T17:54:00Z" {
				t.Errorf("row %d: %+v", i, row)
			}
			if i == 3 {
				if row.Expiry != "" || row.RemainingSeconds != nil {
					t.Errorf("unexpected expiry: %+v", row)
				}
			} else if row.RemainingSeconds == nil || *row.RemainingSeconds != []int64{1800, 45, -300}[i] {
				t.Errorf("wrong duration: %+v", row)
			}
		}
		if rows[2].Recovery != "press-auth refresh c.example" {
			t.Errorf("expired row: %+v", rows[2])
		}
	}
}

func TestListCorruptFileSurfacesWarning(t *testing.T) {
	home := useTempHome(t)
	stubKeyReader(t, "", nil)
	writeCaptureFile(t, home, "good.example", `{"domain":"good.example","cookies_encrypted":"opaque"}`)
	for domain, data := range map[string]string{
		"broken.example":  "{",
		"date.example":    `{"domain":"date.example","captured_at":"secret-marker","cookies_encrypted":"opaque"}`,
		"wrong.example":   `{"domain":"other.example","cookies_encrypted":"opaque"}`,
		"missing.example": `{"domain":"missing.example"}`,
		"empty.example":   `{"domain":"empty.example","cookies_encrypted":""}`,
		"":                `{"domain":"","cookies_encrypted":"opaque"}`,
		"..":              `{"domain":"..","cookies_encrypted":"opaque"}`,
	} {
		writeCaptureFile(t, home, domain, data)
	}
	const hint = "Check the saved session metadata for this entry."
	for _, args := range [][]string{{"list"}, {"list", "--json"}} {
		out, stderr, err := runCmd(args)
		if err != nil || strings.Contains(out+stderr, "secret-marker") || strings.Contains(out+stderr, "forget") {
			t.Fatalf("list: %q %q %v", out, stderr, err)
		}
		if len(args) == 1 {
			if strings.Count(out, "corrupt") != 7 || !strings.Contains(out, "fresh (no expiry)") || !strings.Contains(stderr, "broken.example") || strings.Count(stderr, hint) != 7 {
				t.Fatalf("table: %q warnings: %q", out, stderr)
			}
			continue
		}
		var rows []statusJSON
		if err := json.Unmarshal([]byte(out), &rows); err != nil || stderr != "" || len(rows) != 8 {
			t.Fatalf("JSON: %q %q %v", out, stderr, err)
		}
		for _, r := range rows {
			if r.Domain == "good.example" {
				if r.State != "fresh-no-expiry" {
					t.Errorf("good row: %+v", r)
				}
			} else if r.State != "corrupt" || r.Recovery != hint {
				t.Errorf("bad row: %+v", r)
			}
		}
	}
}

func TestListJSONEmpty(t *testing.T) {
	useTempHome(t)
	var out, errOut bytes.Buffer
	gf := &GlobalFlags{JSON: true}
	if err := runList(&out, &errOut, gf, time.Now().UTC()); err != nil {
		t.Fatalf("runList: %v", err)
	}
	got := strings.TrimSpace(out.String())
	if got != "[]" {
		t.Errorf("expected '[]', got %q", got)
	}
}
