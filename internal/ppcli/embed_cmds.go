package ppcli

import (
	"fmt"
	"os"
	"strings"

	"github.com/mvanhorn/cli-printing-press/v4/internal/bench"
	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
	"github.com/mvanhorn/cli-printing-press/v4/internal/compiler"
	"github.com/mvanhorn/cli-printing-press/v4/internal/ppserve"
	"github.com/mvanhorn/cli-printing-press/v4/internal/registry"
	"github.com/spf13/cobra"
)

func newServeCmd() *cobra.Command {
	var (
		host        string
		port        int
		socketPath  string
		authToken   string
		allowRemote bool
	)
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the localhost HTTP/Unix-socket Cartridge engine (/v1/match, /v1/exec, /v1/compile, /v1/heal)",
		Annotations: map[string]string{
			"mcp:write-flags": "socket",
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			reg, err := registry.NewClient()
			if err != nil {
				return err
			}
			var journal *cartridge.Journal
			if jp, jerr := cartridge.DefaultJournalPath(); jerr == nil {
				if j, jerr := cartridge.OpenJournal(jp); jerr == nil {
					journal = j
					defer func() { _ = j.Close() }()
				}
			}
			tok := strings.TrimSpace(authToken)
			if tok == "" {
				tok = strings.TrimSpace(os.Getenv("PP_SERVE_TOKEN"))
			}
			srv := &ppserve.Server{
				Registry:  reg,
				Journal:   journal,
				AuthToken: tok,
			}
			finalTok, err := srv.EnsureAuthToken()
			if err != nil {
				return err
			}
			if socketPath != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "pp serve listening on unix://%s (Authorization: Bearer %s)\n", socketPath, finalTok)
			} else {
				fmt.Fprintf(cmd.ErrOrStderr(), "pp serve listening on http://%s:%d (Authorization: Bearer %s)\n", host, port, finalTok)
			}
			return srv.ListenAndServe(cmd.Context(), host, port, socketPath, allowRemote)
		},
	}
	cmd.Flags().StringVar(&host, "host", "127.0.0.1", "Bind host (loopback only unless --allow-remote)")
	cmd.Flags().IntVar(&port, "port", ppserve.DefaultPort, "TCP port to listen on")
	cmd.Flags().StringVar(&socketPath, "socket", "", "Unix domain socket path (overrides --host/--port)")
	cmd.Flags().StringVar(&authToken, "token", "", "Bearer token required on /v1/* requests (default: PP_SERVE_TOKEN or generated random token)")
	cmd.Flags().BoolVar(&allowRemote, "allow-remote", false, "Allow binding to non-loopback network interfaces")
	return cmd
}

func newConvertLibraryCmd() *cobra.Command {
	var (
		outDir string
		apps   []string
		limit  int
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "convert-library <library-dir>",
		Short: "Convert Printing Press Library specs into signed 2 KB pp-cartridge/v2 YAML files + cartridges.json manifest",
		Args:  cobra.ExactArgs(1),
		Annotations: map[string]string{
			"mcp:write-flags": "out",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			rep, err := compiler.ConvertLibrary(compiler.ConvertLibraryOptions{
				LibraryDir: args[0],
				OutDir:     outDir,
				Apps:       apps,
				Limit:      limit,
			})
			if err != nil {
				return err
			}
			if wantsJSON(cmd, asJSON) {
				return writeJSON(cmd.OutOrStdout(), rep)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Converted %d Cartridges (%d skipped, %d KB total, %dms)\n",
				rep.Converted, rep.SkippedCount, rep.TotalBytes/1024, rep.ElapsedMS)
			fmt.Fprintf(w, "  Output dir: %s\n", rep.OutDir)
			fmt.Fprintf(w, "  Manifest:   %s\n", rep.ManifestPath)
			return nil
		},
	}
	cmd.Flags().StringVarP(&outDir, "out", "o", "./cartridges-out", "Directory to write signed Cartridges and cartridges.json")
	cmd.Flags().StringSliceVar(&apps, "apps", nil, "Optional comma-separated subset of app names to convert")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of apps to convert (0 = all)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output as JSON")
	return cmd
}

func newBenchCmd() *cobra.Command {
	var (
		params []string
		runs   int
		limit  int
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "bench <app> <command>",
		Short: "Run a real head-to-head latency and token benchmark (Cartridge vs background browser capture) and save to ~/.pp/bench.json",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := cartridge.Resolve(args[0])
			if err != nil {
				return err
			}
			paramMap := make(map[string]string, len(params))
			for _, kv := range params {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || strings.TrimSpace(k) == "" {
					return fmt.Errorf("invalid --param %q (expected key=value)", kv)
				}
				paramMap[strings.TrimSpace(k)] = v
			}
			entry, err := bench.Run(cmd.Context(), c, args[1], bench.Options{
				Params: paramMap,
				Runs:   runs,
				Limit:  limit,
			})
			if err != nil {
				return err
			}
			if wantsJSON(cmd, asJSON) {
				return writeJSON(cmd.OutOrStdout(), entry)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Benchmark %s.%s (%d run(s), baseline=%s):\n", entry.App, entry.Command, entry.Runs, entry.BrowserSource)
			fmt.Fprintf(w, "  Cartridge: %dms | %d bytes (~%d tokens)\n", entry.CartridgeMS, entry.CartridgeBytes, entry.CartridgeToks)
			fmt.Fprintf(w, "  Browser:   %dms | %d bytes (~%d tokens)\n", entry.BrowserMS, entry.BrowserBytes, entry.BrowserToks)
			fmt.Fprintf(w, "  Savings:   %.1fx faster | %.1f%% fewer tokens (saved to ~/.pp/bench.json)\n", entry.SpeedupX, entry.TokenReduction)
			return nil
		},
	}
	cmd.Flags().StringArrayVarP(&params, "param", "p", nil, "Command parameter as key=value (repeatable)")
	cmd.Flags().IntVar(&runs, "runs", 1, "Number of runs to take median over")
	cmd.Flags().IntVar(&limit, "limit", 5, "Maximum rows to return in compact cartridge output")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output as JSON")
	return cmd
}
