package pressauth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// LoginFlags holds the login subcommand's flag values. Kept as a struct
// (rather than closure-captured locals) so the launch helper can take a
// pointer without reshuffling Cobra wiring.
type LoginFlags struct {
	LoginURL          string
	CompleteSelector  string
	CompleteCookie    string
	IncludeSubdomains bool
	RefreshEndpoint   string
	JWTCarrierCookie  string
	Force             bool
}

var captureLogin = Capture

func newLoginCmd(_ *GlobalFlags) *cobra.Command {
	lf := &LoginFlags{}

	cmd := &cobra.Command{
		Use:   "login <domain>",
		Short: "Open a controlled Chrome window and capture the cookie session for <domain>",
		Long: `One-time interactive login flow.

press-auth launches its own controlled Chrome window (separate from your
daily Chrome profile, so your everyday browsing is untouched) and
navigates to the login URL. After you complete the login in that window,
press-auth captures the resulting cookies for <domain>, writes them to
encrypted on-disk state, and closes the window.

The captured cookies are then served to any printed CLI that calls
"press-auth cookies <domain>".

Login finishes when any of these is true:

  - --complete-cookie NAME is set and that cookie is present in the capture browser
  - --complete-selector is set and that CSS selector is visible on any page tab
  - neither of those flags is set, and the sign-out heuristic matches any page tab:
    the tab's path differs from the login URL, no password field is visible,
    and a sign-out or log-out link or button is present

The heuristic and --complete-selector are checked on every page tab, not
only the first. Setting either completion flag replaces the heuristic. When
both are set, either signal finishes login and the heuristic does not run.
--complete-cookie does not replace --jwt-carrier-cookie; pass the same name
to both when that cookie should also drive refresh.

By default a cookie is kept only when it domain-matches <domain> under
RFC 6265, so a host-only cookie is kept only for that exact host. Pass
--include-subdomains to also keep host-only cookies set on subdomains of
<domain>. Domain cookies stay on the RFC 6265 rules. Leave the flag off
unless a required cookie is host-only on a subdomain; it widens the set
stored under <domain>.

Provide --refresh-endpoint and --jwt-carrier-cookie when the API issues a
JWT session you want press-auth to refresh lazily on expiry.`,
		Example: `  press-auth login example.com --login-url https://example.com/login
  press-auth login example.com --login-url https://example.com/login \
      --refresh-endpoint /account/token --jwt-carrier-cookie session
  press-auth login example.com --login-url https://example.com/login \
      --complete-selector "a[href*=signout]"
  press-auth login example.com --login-url https://example.com/login \
      --complete-cookie session
  press-auth login example.com --login-url https://example.com/login \
      --include-subdomains`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			domain := args[0]
			if domain == "" {
				return &ExitError{Code: ExitUsageError, Err: fmt.Errorf("domain argument cannot be empty")}
			}
			return runLogin(cmd.Context(), cmd.OutOrStdout(), domain, lf)
		},
	}

	cmd.Flags().StringVar(&lf.LoginURL, "login-url", "", "URL press-auth opens in the controlled Chrome window for you to log in")
	cmd.Flags().StringVar(&lf.CompleteSelector, "complete-selector", "", "CSS selector that signals login is complete; checked on every page tab and replaces the sign-out heuristic")
	cmd.Flags().StringVar(&lf.CompleteCookie, "complete-cookie", "", "Cookie name whose presence in the capture browser means login is complete; replaces the sign-out heuristic")
	cmd.Flags().BoolVar(&lf.IncludeSubdomains, "include-subdomains", false, "Also keep host-only cookies set on subdomains of <domain> (default is RFC 6265 exact-host matching)")
	cmd.Flags().StringVar(&lf.RefreshEndpoint, "refresh-endpoint", "", "API path press-auth GETs to refresh an expiring JWT (e.g. /account/token)")
	cmd.Flags().StringVar(&lf.JWTCarrierCookie, "jwt-carrier-cookie", "", "Name of the cookie that holds the JWT; its exp claim drives refresh timing")
	cmd.Flags().BoolVar(&lf.Force, "force", false, "Replace the capture without reading the old session. Saving still requires Keychain access")

	return cmd
}

// runLogin runs the body of `press-auth login`: flag validation, an
// existing-state precondition check, the chromedp capture, and the
// Save call. Success output goes to out (the command's stdout) so the
// body stays testable without capturing os.Stdout. The Cobra layer wraps
// any returned error in the standard exit-code envelope.
func runLogin(ctx context.Context, out io.Writer, domain string, lf *LoginFlags) error {
	if lf.LoginURL == "" {
		return &ExitError{Code: ExitUsageError, Err: fmt.Errorf("--login-url is required")}
	}
	if err := validateLoginURL(lf.LoginURL); err != nil {
		return &ExitError{Code: ExitUsageError, Err: err}
	}

	path, err := stateFilePath(domain)
	if err != nil {
		return &ExitError{Code: ExitUsageError, Err: err}
	}
	// Checking overwrite intent must not unlock the old session.
	if !lf.Force {
		if _, err := os.Lstat(path); err == nil {
			return &ExitError{
				Code: ExitUsageError,
				Err:  fmt.Errorf("state already exists for %s. To replace it, repeat the login command with --force", domain),
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return &ExitError{Code: ExitUnknownError, Err: fmt.Errorf("checking existing state: %w", err)}
		}
	}

	if ctx == nil {
		ctx = context.Background()
	}
	state, err := captureLogin(ctx, CaptureOptions{
		Domain:            domain,
		LoginURL:          lf.LoginURL,
		CompleteSelector:  lf.CompleteSelector,
		CompleteCookie:    strings.TrimSpace(lf.CompleteCookie),
		IncludeSubdomains: lf.IncludeSubdomains,
		RefreshEndpoint:   lf.RefreshEndpoint,
		JWTCarrierCookie:  lf.JWTCarrierCookie,
		Timeout:           defaultCaptureTimeout,
	})
	if err != nil {
		return &ExitError{Code: ExitUnknownError, Err: fmt.Errorf("capture failed: %w", err)}
	}
	if len(state.Cookies) == 0 {
		return noMatchedCookiesError(domain, lf.IncludeSubdomains)
	}
	// Defensive: never persist a state with a zero CapturedAt.
	if state.CapturedAt.IsZero() {
		state.CapturedAt = time.Now().UTC()
	}
	if err := Save(state); err != nil {
		return &ExitError{Code: ExitUnknownError, Err: fmt.Errorf("saving state: %w", err)}
	}

	carrier := lf.JWTCarrierCookie
	if carrier == "" {
		carrier = "(none configured)"
	}
	fmt.Fprintf(out, "captured %d cookies for %s; JWT carrier: %s (expiry will be set on first refresh)\n", len(state.Cookies), domain, carrier)
	return nil
}

// noMatchedCookiesError is the exit when the browser had no cookie that
// matched the capture domain. The subdomain hint is omitted once the
// operator already opted into that wider match.
func noMatchedCookiesError(domain string, includeSubdomains bool) error {
	msg := fmt.Sprintf("no cookies matched domain %s — check the login flow really set cookies for that host", domain)
	if !includeSubdomains {
		msg += "; if cookies are host-only on a subdomain, re-run with --include-subdomains"
	}
	return &ExitError{Code: ExitNoNewCookies, Err: errors.New(msg)}
}

// validateLoginURL rejects anything that is not http://localhost,
// http://127.0.0.1, or https://<host>. http:// elsewhere would silently
// leak any captured cookie to a network sniffer and the user is unlikely
// to intend it. We do not validate the path; that is the API's problem.
func validateLoginURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("--login-url is not a valid URL: %w", err)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if host == "localhost" || host == "127.0.0.1" {
			return nil
		}
		return fmt.Errorf("--login-url uses http://; only https:// is allowed (except for localhost/127.0.0.1)")
	default:
		return fmt.Errorf("--login-url must use http or https, got scheme %q", u.Scheme)
	}
}
