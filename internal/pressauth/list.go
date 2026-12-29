package pressauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

// listEmptyMessage is what users see when no state files exist. Hoisted
// so tests can match on it without duplicating the string.
const listEmptyMessage = "no domains captured yet — run: press-auth login <domain> --login-url <url>"

const statusCorrupt statusState = "corrupt"

func newListCmd(gf *GlobalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List every captured domain with its capture time and JWT expiry",
		Long: `Lists saved sessions in ~/.press-auth/ without accessing Keychain.
The state estimate uses stored dates only. It cannot confirm that cookies
decrypt or that the site still accepts them. Use press-auth status <domain>
to check one saved session.

Use --json for machine-readable output suitable for piping into other
tools (e.g. a status dashboard).`,
		Example: `  press-auth list
  press-auth list --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runList(cmd.OutOrStdout(), cmd.ErrOrStderr(), gf, time.Now().UTC())
		},
	}
	return cmd
}

// runList is the testable body of `list`. It walks the state dir, classifies
// each entry, and emits text or JSON. Stderr carries warnings (corrupt
// files) so they don't poison stdout consumers like a piped --json.
func runList(out, errOut io.Writer, gf *GlobalFlags, now time.Time) error {
	domains, err := listStateFiles()
	if err != nil {
		return &ExitError{Code: ExitUnknownError, Err: err}
	}
	rows := make([]statusReport, 0, len(domains))
	for _, domain := range domains {
		wire, err := readStateFile(domain)
		if errors.Is(err, ErrStateNotFound) {
			// Removed since directory enumeration.
			continue
		}
		if err != nil {
			rows = append(rows, statusReport{
				Domain:   domain,
				State:    statusCorrupt,
				Recovery: "Check the saved session metadata for this entry.",
			})
			continue
		}
		dates := &State{CapturedAt: wire.CapturedAt, JWTExpiry: wire.JWTExpiry}
		rows = append(rows, classifyStatus(domain, dates, now))
	}

	if len(rows) == 0 {
		if gf != nil && gf.JSON {
			fmt.Fprintln(out, "[]")
			return nil
		}
		fmt.Fprintln(out, listEmptyMessage)
		return nil
	}

	if gf != nil && gf.JSON {
		emitListJSON(out, rows)
		return nil
	}
	emitListText(out, errOut, rows)
	return nil
}

func emitListText(out, errOut io.Writer, rows []statusReport) {
	// Surface corrupt entries up top so the user sees them before the
	// table scrolls them off-screen.
	for _, r := range rows {
		if r.State == statusCorrupt {
			fmt.Fprintf(errOut, "warning: cannot read session metadata for %q. %s\n", r.Domain, r.Recovery)
		}
	}

	tw := tabwriter.NewWriter(out, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "DOMAIN\tCAPTURED\tEXPIRY\tSTATE")
	for _, r := range rows {
		captured := formatListTime(r.CapturedAt)
		expiry := formatListTime(r.Expiry)
		state := formatListState(r)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Domain, captured, expiry, state)
	}
	_ = tw.Flush()
}

// formatListTime renders the timestamps in the documented compact form.
// Zero values render as "—" so the column stays width-stable.
func formatListTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.UTC().Format("2006-01-02 15:04Z")
}

// formatListState produces the "STATE" column value, mirroring status's
// text output but compact enough for a tabular row.
func formatListState(r statusReport) string {
	switch r.State {
	case statusValid:
		return fmt.Sprintf("valid (%s)", humanDuration(r.Expiry.Sub(r.Now)))
	case statusNearExpiry:
		return fmt.Sprintf("near-expiry (%s)", humanDuration(r.Expiry.Sub(r.Now)))
	case statusExpired:
		return fmt.Sprintf("expired (%s ago)", humanDuration(r.Now.Sub(r.Expiry)))
	case statusFreshNoExp:
		return "fresh (no expiry)"
	default:
		return string(r.State)
	}
}

func emitListJSON(out io.Writer, rows []statusReport) {
	jsonRows := make([]statusJSON, 0, len(rows))
	for _, r := range rows {
		jsonRows = append(jsonRows, reportToJSON(r))
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(jsonRows)
}

// listStateFiles returns the domain names of every *.json file in the
// state directory. Used by forget --all so it shares the same enumeration
// logic the list command uses. A missing directory returns (nil, nil).
func listStateFiles() ([]string, error) {
	dir, err := StateDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading state directory: %w", err)
	}
	var out []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		out = append(out, strings.TrimSuffix(name, ".json"))
	}
	sort.Strings(out)
	return out, nil
}
