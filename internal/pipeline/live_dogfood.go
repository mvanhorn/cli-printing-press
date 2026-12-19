package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mvanhorn/cli-printing-press/v4/internal/artifacts"
	openapiparser "github.com/mvanhorn/cli-printing-press/v4/internal/openapi"
	"github.com/mvanhorn/cli-printing-press/v4/internal/piiplaceholders"
	apispec "github.com/mvanhorn/cli-printing-press/v4/internal/spec"
)

type LiveDogfoodStatus string

const (
	LiveDogfoodStatusPass       LiveDogfoodStatus = "pass"
	LiveDogfoodStatusFail       LiveDogfoodStatus = "fail"
	LiveDogfoodStatusSkip       LiveDogfoodStatus = "skip"
	LiveDogfoodStatusUnverified LiveDogfoodStatus = "unverified"
)

type LiveDogfoodTestKind string

const (
	LiveDogfoodTestHelp       LiveDogfoodTestKind = "help"
	LiveDogfoodTestHappy      LiveDogfoodTestKind = "happy_path"
	LiveDogfoodTestJSON       LiveDogfoodTestKind = "json_fidelity"
	LiveDogfoodTestDryRunJSON LiveDogfoodTestKind = "dry_run_json"
	LiveDogfoodTestError      LiveDogfoodTestKind = "error_path"
	LiveDogfoodTestErrorReal  LiveDogfoodTestKind = "error_path_real"
	// LiveDogfoodTestWriteReadback re-fetches a resource after a live
	// create/update and checks that a submitted field persisted.
	LiveDogfoodTestWriteReadback LiveDogfoodTestKind = "write_readback"
)

// reasonDestructiveAtAuth is the Skip reason emitted for endpoints that
// can invalidate the credential used by the live-dogfood runner. Reused
// across the matrix builder, the flag help text, and the test fixtures.
const reasonDestructiveAtAuth = "destructive-at-auth"
const reasonMutatingDryRunOnly = "mutating command dry-run only"
const reasonMutatingErrorPath = "mutating command; error_path would call live API without --dry-run"
const reasonMutatingRequiresAllowDestructive = "mutating command requires --allow-destructive"
const reasonMutatingRunnableFixture = "blocked-fixture: mutating command requires runnable example"
const reasonSyncDryRunRequired = "sync command requires --dry-run"
const reasonUnclassifiedNoMethod = "unclassified: no pp:method"
const reasonNoLiveSignal = "no live happy/json pass; credential-unavailable skips cannot certify acceptance"
const reasonUnverifiedNeedsAccess = "unverified-needs-access"

// reasonCookieAuthNoHarnessSession is the Skip reason emitted when a
// cookie/composed/session_handshake CLI yields no live signal because the
// sandboxed dogfood HOME carries no captured browser session. The resulting
// 401s are a harness artifact, not a CLI defect: pass the captured session via
// the config-override env var to exercise the matrix for real. Mirrors the
// gate's phase5SkipReasonCookieAuthNoHarnessSession so the runner-written skip
// marker is accepted by `lock promote`.
const reasonCookieAuthNoHarnessSession = "cookie-auth-no-harness-session"

// reasonRefreshTokenRotationCascade is the Fail reason when live dogfood
// sees invalid_grant after an earlier live pass. Rotating identity
// providers revoke the previous refresh token on use; a static
// --auth-env value then poisons every later subprocess. Prefer the
// shared credential file; this abort is the safety net when rotation
// still leaked.
const reasonRefreshTokenRotationCascade = "invalid_grant cascade: a refresh token was rotated by an earlier command and later commands reused the revoked value. oauth2_refresh live dogfood persists rotation in a shared sandbox credential file and strips the rotating env var; the operator's stored refresh token may now be revoked. Re-authenticate before retrying."
const reasonCredentialSyncBackFailed = "credential sync-back failed: rotated refresh token was not persisted to the operator credential store"

// liveDogfoodVerdictCookieAuthNoSession is the report Verdict for a clean
// cookie-auth skip outcome. Distinct from PASS/FAIL so the CLI exits 0 (the
// 401s are not a defect) and writeLiveDogfoodAcceptance emits a skip marker
// instead of a fail acceptance marker.
const liveDogfoodVerdictCookieAuthNoSession = "skip-cookie-auth-no-session"
const reasonUnavailableRunnerCredentials = "unavailable for runner credentials"
const reasonFileFixtureRequired = "file fixture required"

// happyArgsFixtureHint is appended to positional-resolution skips so hollow
// coverage can tell the author which annotation supplies the missing value.
const happyArgsFixtureHint = "set pp:happy-args"

const reasonLiveHappyExplicitOutputMode = "live happy path uses an explicit non-JSON output mode"
const reasonRequiredParamFixture = "blocked-fixture: required API parameter"
const reasonFeatureAbsentFixture = "blocked-fixture: feature absent for runner credentials"
const reasonNoErrorPathProbeAnnotation = "no-error-path-probe annotation"
const reasonInteractiveCommand = "interactive command requires human input"
const reasonUnsynthesizableBody = "unsynthesizable-body"
const reasonNoStdinFixture = "no-stdin-fixture"
const reasonStrayCLIFiles = "new files left under the CLI directory"

// liveDogfoodStrayCLIFileListMax bounds the failure reason so a subprocess
// that drops a large tree still leaves a readable report.
const liveDogfoodStrayCLIFileListMax = 20

// dogfoodEnvVar is the env signal every live-dogfood subprocess
// inherits. Generated commands with a long-running happy path detect
// this via cliutil.IsDogfoodEnv() and curtail work (paginate once,
// honor a smaller --limit) so the matrix's per-command timeout
// doesn't kill an otherwise healthy run.
const dogfoodEnvVar = "PRINTING_PRESS_DOGFOOD"
const liveDogfoodAuthTierEnvVar = "PP_AUTH_TIER"
const liveDogfoodAuthRetryDelay = time.Second

type LiveDogfoodOptions struct {
	CLIDir              string
	BinaryName          string
	Level               string
	Timeout             time.Duration
	ResearchDir         string
	WriteAcceptancePath string
	AuthEnv             string
	AuthTier            string
	// AllowDestructive re-enables testing of endpoints classified as
	// destructive-at-auth, and live execution of mutating Example probes
	// that do not advertise --dry-run. Default skips both so the matrix
	// cannot rotate runner credentials or create leftover resources.
	AllowDestructive bool
	// ReuseLiveHappyPath names an earlier phase5 acceptance marker. Commands
	// annotated pp:live-happy-path that it records for this exact source are
	// not executed again. Mutually exclusive with AllowDestructive.
	ReuseLiveHappyPath string
}

type LiveDogfoodReport struct {
	Dir            string   `json:"dir"`
	Binary         string   `json:"binary"`
	Level          string   `json:"level"`
	Verdict        string   `json:"verdict"`
	MatrixSize     int      `json:"matrix_size"`
	Passed         int      `json:"passed"`
	Failed         int      `json:"failed"`
	Skipped        int      `json:"skipped"`
	Unverified     int      `json:"unverified"`
	PassRate       float64  `json:"pass_rate"`
	CoverageHollow bool     `json:"coverage_hollow,omitempty"`
	HollowFeatures []string `json:"hollow_features,omitempty"`
	// NovelFeaturesChecked is the number of novel features evaluated.
	// Nil means coverage did not run. Zero means research.json loaded and
	// listed no novel features.
	NovelFeaturesChecked *int `json:"novel_features_checked,omitempty"`
	// NovelFeatureCoverageSkipped is set when --research-dir was given but
	// research.json could not be loaded, so coverage was not evaluated.
	NovelFeatureCoverageSkipped bool `json:"novel_feature_coverage_skipped,omitempty"`
	// ResearchLoadError is the operator-facing reason coverage was skipped.
	ResearchLoadError string `json:"research_load_error,omitempty"`
	// HollowReasons explains each hollow feature, keyed by the feature
	// command string. A skipped happy path contributes its skip reason. A
	// happy path that passed only as a dry-run names the argv and whether
	// --dry-run came from the Example or from pp:happy-args. Empty when
	// the feature was not built.
	HollowReasons map[string]string `json:"hollow_reasons,omitempty"`
	// ProofCoveredFeatures are novel features with no live happy-path pass
	// that an operator-written proof file backs instead.
	ProofCoveredFeatures []ProofCoveredFeature `json:"proof_covered_features,omitempty"`
	// LiveHappyPathRuns lists pp:live-happy-path commands that really ran and
	// passed, including runs reused from an earlier marker for this source.
	LiveHappyPathRuns []LiveHappyPathRun      `json:"live_happy_path_runs,omitempty"`
	Commands          []string                `json:"commands"`
	Tests             []LiveDogfoodTestResult `json:"tests"`
	RanAt             time.Time               `json:"ran_at"`
}

type LiveDogfoodTestResult struct {
	Command       string              `json:"command"`
	Kind          LiveDogfoodTestKind `json:"kind"`
	Args          []string            `json:"args"`
	Status        LiveDogfoodStatus   `json:"status"`
	ExitCode      int                 `json:"exit_code,omitempty"`
	Reason        string              `json:"reason,omitempty"`
	FixtureSource string              `json:"fixture_source,omitempty"`
	OutputSample  string              `json:"output_sample,omitempty"`
	// Set by the runner after help-aware parsing. Coverage then ignores a
	// --dry-run token that is another flag's value or sits after "--".
	dryRunChecked      bool   `json:"-"`
	requestsDryRun     bool   `json:"-"`
	dryRunHollowReason string `json:"-"`
}

type liveDogfoodCommand struct {
	Path        []string
	Help        string
	Annotations map[string]string
}

const liveDogfoodParentGroupAnnotation = "pp:parent-group"

type liveDogfoodRun struct {
	stdout                  string
	stderr                  string
	stdoutTruncated         bool
	stdoutJSONValid         bool
	stdoutJSONCheck         bool
	stdoutStructuredOutcome bool
	exitCode                int
	err                     error
	// setupFailure is a scratch-directory or fixture-copy error. The
	// subprocess never started, so the reason is the setup error rather
	// than a command exit code.
	setupFailure bool
}

func RunLiveDogfood(opts LiveDogfoodOptions) (*LiveDogfoodReport, error) {
	if strings.TrimSpace(opts.CLIDir) == "" {
		return nil, fmt.Errorf("CLIDir is required")
	}
	if opts.AllowDestructive && strings.TrimSpace(opts.ReuseLiveHappyPath) != "" {
		return nil, errors.New("--reuse-live-happy-path cannot be combined with --allow-destructive")
	}
	source, err := CaptureSourceFingerprint(opts.CLIDir)
	if err != nil {
		return nil, fmt.Errorf("capturing phase5 source fingerprint: %w", err)
	}
	if isDeviceCLIDir(opts.CLIDir) {
		// Device (BLE) CLIs cannot be auto-driven by the generic live runner:
		// their actuating commands require an explicit --live flag, a physically
		// present/awake device, and domain-specific arguments the runner cannot
		// synthesize. Report a clean "unverified" outcome (manual --live testing
		// is the real Phase 5 gate for device CLIs) instead of crashing on the
		// missing agent-context command or failing a meaningless matrix.
		return &LiveDogfoodReport{
			Dir:        opts.CLIDir,
			Level:      opts.Level,
			Verdict:    "unverified-device",
			Skipped:    1,
			Unverified: 1,
			PassRate:   0,
			RanAt:      time.Now().UTC(),
			Tests: []LiveDogfoodTestResult{{
				Command: "(device CLI)",
				Status:  LiveDogfoodStatusSkip,
				Reason:  "device CLI: live dogfood requires manual --live testing against the physical device",
			}},
		}, nil
	}
	homeScope, err := scopeLiveDogfoodSubprocessHome(opts.CLIDir, opts.BinaryName, opts.AuthEnv)
	if err != nil {
		return nil, err
	}
	defer homeScope.release()

	level, err := normalizeLiveDogfoodLevel(opts.Level)
	if err != nil {
		return nil, err
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	binaryPath, cleanupBinary, err := liveDogfoodBinaryPath(opts.CLIDir, opts.BinaryName)
	if err != nil {
		return nil, err
	}
	defer cleanupBinary()

	commands, err := discoverLiveDogfoodCommands(binaryPath)
	if err != nil {
		return nil, err
	}
	if level == "quick" {
		commands = liveDogfoodQuickCommands(commands)
	}
	if len(commands) == 0 {
		return nil, fmt.Errorf("no live dogfood command leaves discovered")
	}
	report := &LiveDogfoodReport{
		Dir:     opts.CLIDir,
		Binary:  binaryPath,
		Level:   level,
		Verdict: "PASS",
		RanAt:   time.Now().UTC(),
	}

	reuseAPIName, reuseRunID, _ := resolveLiveDogfoodAcceptanceIdentity(opts.CLIDir)
	reuse, err := loadLiveHappyReuse(opts.ReuseLiveHappyPath, source, reuseAPIName, reuseRunID)
	if err != nil {
		return nil, err
	}

	parsedSpec := loadLiveDogfoodParsedSpec(opts.CLIDir)
	ctx := resolveCtx{
		binaryPath:       binaryPath,
		cliDir:           opts.CLIDir,
		authEnvValue:     os.Getenv(opts.AuthEnv),
		siblings:         buildSiblingMap(commands),
		cache:            newCompanionCache(),
		timeout:          timeout,
		authTier:         resolveLiveDogfoodAuthTier(opts.AuthTier),
		allowDestructive: opts.AllowDestructive,
		liveHappyReuse:   reuse,
		storeDBPath:      liveDogfoodDefaultDBPath(liveDogfoodCLINameForStore(binaryPath, opts.BinaryName)),
		bodyFixtures:     liveDogfoodBodyFixturesFromSpec(parsedSpec),
		specEndpoints:    liveDogfoodSpecEndpoints(parsedSpec),
	}
	// Snapshot before any matrix subprocess so a file created beside the
	// binary, or by any path other than the scratch cwd, is still reported.
	cliTreeBefore, cliTreeErr := snapshotLiveDogfoodCLITree(opts.CLIDir)
	runLiveDogfoodPreSync(commands, ctx)

	_, _, authType := resolveLiveDogfoodAcceptanceIdentity(opts.CLIDir)
	trackRefreshCascade := strings.EqualFold(strings.TrimSpace(authType), apispec.AuthTypeOAuth2Refresh)
	cascade := invalidGrantCascadeTracker{}
	abortedCascade := false
	for _, command := range commands {
		commandName := strings.Join(command.Path, " ")
		report.Commands = append(report.Commands, commandName)
		if abortedCascade {
			report.Tests = append(report.Tests, skippedLiveDogfoodCommandResults(commandName, reasonRefreshTokenRotationCascade)...)
			continue
		}
		results := runLiveDogfoodCommand(command, ctx)
		report.Tests = append(report.Tests, results...)
		if trackRefreshCascade && cascade.observe(results) {
			abortedCascade = true
			report.Tests = append(report.Tests, failedLiveDogfoodResult("live-dogfood", LiveDogfoodTestHappy, nil, reasonRefreshTokenRotationCascade))
		}
	}

	if cliTreeErr == nil {
		reportLiveDogfoodStrayCLIFiles(report, opts.CLIDir, cliTreeBefore)
	}
	finalizeLiveDogfoodReport(report, authType)
	recordLiveHappyPathRuns(report, commands, ctx, source)
	finalizeLiveDogfoodCoverage(report, opts.ResearchDir, liveDogfoodProofContext{
		commands:           commands,
		proofsDir:          liveDogfoodAcceptanceProofsDir(opts.WriteAcceptancePath),
		liveHappyRejection: reuse.rejection,
	})
	// Persist rotated credentials before the acceptance marker: a marker-write
	// failure must not discard the sandbox that holds the replacement token.
	syncErr := homeScope.syncBack()
	if syncErr == nil {
		homeScope.warnSeededEnv()
	} else {
		report.Tests = append(report.Tests, failedLiveDogfoodResult("live-dogfood", LiveDogfoodTestHappy, nil, reasonCredentialSyncBackFailed))
		refreshLiveDogfoodCoverageCounts(report)
		report.Verdict = "FAIL"
	}
	// The Phase 5.6 acceptance gate's contract is "marker from the runner on
	// every outcome": pass → promote, fail → hold-path, missing → "Phase 5
	// was skipped or not recorded." Writing only on PASS forced operators to
	// hand-author the FAIL marker, which the SKILL also forbids. Write on
	// every terminal verdict; phase5_gate.go already routes status:"fail"
	// to the hold path. A sync-back failure must write fail, not pass.
	if opts.WriteAcceptancePath != "" {
		if err := writeLiveDogfoodAcceptance(opts, report, source); err != nil {
			if syncErr != nil {
				return nil, errors.Join(syncErr, err)
			}
			return nil, err
		}
	}
	if syncErr != nil {
		return report, syncErr
	}
	return report, nil
}

type liveDogfoodHomeScope struct {
	release      func()
	syncBack     func() error
	seededEnvVar string
}

func (s *liveDogfoodHomeScope) warnSeededEnv() {
	if s == nil || strings.TrimSpace(s.seededEnvVar) == "" {
		return
	}
	fmt.Fprintf(os.Stderr, "live dogfood: oauth2_refresh rotated %s into the CLI credential store; unset %s (it now holds a revoked refresh token)\n", s.seededEnvVar, s.seededEnvVar)
}

func noopLiveDogfoodHomeScope() *liveDogfoodHomeScope {
	return &liveDogfoodHomeScope{
		release:  func() {},
		syncBack: func() error { return nil },
	}
}

func scopeLiveDogfoodSubprocessHome(cliDir, binaryName, authEnv string) (*liveDogfoodHomeScope, error) {
	manifest, err := ReadCLIManifest(cliDir)
	if err == nil && manifest.IsLocalDatastore() && strings.EqualFold(strings.TrimSpace(manifest.AuthType), "none") {
		return noopLiveDogfoodHomeScope(), nil
	}
	cliName := strings.TrimSpace(manifest.CLIName)
	if cliName == "" {
		cliName = strings.TrimSpace(binaryName)
	}
	if cliName == "" {
		cliName = findCLIName(cliDir)
	}
	syncConfigBack := strings.EqualFold(strings.TrimSpace(manifest.AuthType), "oauth2_refresh")
	// Scrub every cmd/ variant's relocation env vars, not just the resolved
	// canonical name: the scoped env strip is name-driven, so an operator's
	// <PREFIX>_HOME / <PREFIX>_<KIND>_DIR for any variant would otherwise
	// leak through the scoped home into the live-dogfood subprocesses.
	scrubNames := append([]string{cliName}, findCLINames(cliDir)...)
	return scopeSubprocessHomeWithCredentialMirror(cliName, syncConfigBack, scrubNames, manifest, authEnv)
}

func scopeSubprocessHomeWithCredentialMirror(cliName string, syncConfigBack bool, scrubCLINames []string, manifest CLIManifest, authEnv string) (*liveDogfoodHomeScope, error) {
	homeDir, removeHome, err := newScopedConfigHome()
	if err != nil {
		return nil, err
	}
	mirrors, err := mirrorLiveDogfoodCredentialFiles(homeDir, cliName, syncConfigBack)
	if err != nil {
		removeHome()
		return nil, err
	}
	seed, err := seedLiveDogfoodRotatingRefresh(homeDir, cliName, manifest, authEnv)
	if err != nil {
		removeHome()
		return nil, err
	}
	if seed.mirror != nil {
		mirrors = append(mirrors, *seed.mirror)
	}
	if len(scrubCLINames) == 0 {
		scrubCLINames = []string{cliName}
	}
	restoreHome := installScopedSubprocessHome(homeDir, scrubCLINames...)
	restoreStrip := installSubprocessEnvStrip(seed.stripEnv)
	return &liveDogfoodHomeScope{
		release: func() {
			restoreStrip()
			restoreHome()
			removeHome()
		},
		syncBack: func() error {
			return syncLiveDogfoodCredentialMirrors(mirrors)
		},
		seededEnvVar: seed.seededEnvVar,
	}, nil
}

type liveDogfoodCredentialMirror struct {
	src         string
	dst         string
	original    []byte
	mode        os.FileMode
	allowCreate bool
}

func mirrorLiveDogfoodCredentialFiles(scopedHome, cliName string, syncConfigBack bool) ([]liveDogfoodCredentialMirror, error) {
	cliName = strings.TrimSpace(cliName)
	if scopedHome == "" || cliName == "" {
		return nil, nil
	}
	type credPath struct {
		src      string
		dst      string
		syncBack bool
	}
	var paths []credPath
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths,
			credPath{
				src:      filepath.Join(home, ".config", cliName, "config.toml"),
				dst:      filepath.Join(scopedHome, ".config", cliName, "config.toml"),
				syncBack: syncConfigBack,
			},
			credPath{
				src:      filepath.Join(home, ".config", cliName, "config.json"),
				dst:      filepath.Join(scopedHome, ".config", cliName, "config.json"),
				syncBack: syncConfigBack,
			},
		)
	}
	if operatorDataDir := liveDogfoodOperatorDataDir(cliName); operatorDataDir != "" {
		sandboxDataDir := filepath.Join(scopedHome, ".local", "share", cliName)
		paths = append(paths,
			credPath{
				src:      filepath.Join(operatorDataDir, "credentials.toml"),
				dst:      filepath.Join(sandboxDataDir, "credentials.toml"),
				syncBack: syncConfigBack,
			},
			credPath{
				src: filepath.Join(operatorDataDir, "cookies.json"),
				dst: filepath.Join(sandboxDataDir, "cookies.json"),
			},
		)
	}
	var mirrors []liveDogfoodCredentialMirror
	for _, path := range paths {
		mirror, err := copyLiveDogfoodCredentialFile(path.src, path.dst)
		if err != nil {
			return nil, err
		}
		if path.syncBack && mirror != nil {
			mirrors = append(mirrors, *mirror)
		}
	}
	return mirrors, nil
}

func syncLiveDogfoodCredentialMirrors(mirrors []liveDogfoodCredentialMirror) error {
	for _, mirror := range mirrors {
		updated, err := os.ReadFile(mirror.dst)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading live dogfood credential mirror %s: %w", mirror.dst, err)
		}
		if bytes.Equal(updated, mirror.original) {
			continue
		}
		if err := writeLiveDogfoodCredentialFileIfUnchanged(mirror, updated); err != nil {
			return err
		}
	}
	return nil
}

func writeLiveDogfoodCredentialFileIfUnchanged(mirror liveDogfoodCredentialMirror, updated []byte) error {
	dir := filepath.Dir(mirror.src)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating live dogfood credential mirror directory for %s: %w", mirror.src, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(mirror.src)+".dogfood-sync-*")
	if err != nil {
		return fmt.Errorf("creating live dogfood credential sync temp file for %s: %w", mirror.src, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(updated); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing live dogfood credential sync temp file %s: %w", tmpName, err)
	}
	if err := tmp.Chmod(mirror.mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("setting live dogfood credential sync temp file mode %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing live dogfood credential sync temp file %s: %w", tmpName, err)
	}

	// Best-effort compare-and-swap: generated printed CLIs do not share a file
	// lock with live dogfood, so a non-cooperating writer can still race after
	// this final read. The temp-file rename keeps the sync-back atomic and this
	// last comparison catches operator edits made before live dogfood commits
	// the rotated credential.
	current, err := os.ReadFile(mirror.src)
	if os.IsNotExist(err) {
		if !mirror.allowCreate || len(mirror.original) != 0 {
			return fmt.Errorf("reading operator credential file before sync-back %s: %w", mirror.src, err)
		}
	} else if err != nil {
		return fmt.Errorf("reading operator credential file before sync-back %s: %w", mirror.src, err)
	} else if !bytes.Equal(current, mirror.original) {
		return fmt.Errorf("refusing to sync refreshed live dogfood credentials to %s: operator config changed during dogfood", mirror.src)
	}
	if err := os.Rename(tmpName, mirror.src); err != nil {
		return fmt.Errorf("writing live dogfood credential file %s: %w", mirror.src, err)
	}
	cleanup = false
	return nil
}

func writeLiveDogfoodCredentialMirrorFile(dst string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("creating live dogfood credential mirror directory for %s: %w", dst, err)
	}
	if err := os.WriteFile(dst, data, mode); err != nil {
		return fmt.Errorf("writing live dogfood credential file %s: %w", dst, err)
	}
	return nil
}

func copyLiveDogfoodCredentialFile(src, dst string) (*liveDogfoodCredentialMirror, error) {
	in, err := os.Open(src)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("opening live dogfood credential file %s: %w", src, err)
	}
	defer func() { _ = in.Close() }()

	info, err := in.Stat()
	if err != nil {
		return nil, fmt.Errorf("checking live dogfood credential file %s: %w", src, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("live dogfood credential file %s is not a regular file", src)
	}

	data, err := io.ReadAll(in)
	if err != nil {
		return nil, fmt.Errorf("reading live dogfood credential file %s: %w", src, err)
	}
	mode := info.Mode().Perm()
	if err := writeLiveDogfoodCredentialMirrorFile(dst, data, mode); err != nil {
		return nil, err
	}
	return &liveDogfoodCredentialMirror{
		src:      src,
		dst:      dst,
		original: data,
		mode:     mode,
	}, nil
}

func liveDogfoodBinaryPath(dir, name string) (string, func(), error) {
	if refresh, err := refreshLiveCheckStageBinary(dir, name); err != nil {
		return "", func() {}, fmt.Errorf("rebuilding staged binary: %w", err)
	} else if refresh.Action == "failed" {
		return "", func() {}, fmt.Errorf("rebuilding staged binary: %s", refresh.Reason)
	}
	if path, err := resolveBinaryPath(dir, name); err == nil {
		if err := refreshLiveDogfoodBinary(dir, path); err != nil {
			return "", func() {}, fmt.Errorf("rebuilding stale live dogfood binary: %w", err)
		}
		return path, func() {}, nil
	} else if strings.TrimSpace(name) != "" {
		return "", func() {}, err
	}

	cliName := findCLIName(dir)
	if cliName == "" {
		return "", func() {}, fmt.Errorf("no runnable binary found in %q and no cmd/<cli-name> package to build", dir)
	}
	path, err := buildDogfoodBinary(dir, cliName)
	if err != nil {
		return "", func() {}, err
	}
	return path, func() { _ = os.Remove(path) }, nil
}

func refreshLiveDogfoodBinary(cliDir, binaryPath string) error {
	binaryInfo, err := os.Stat(binaryPath)
	if err != nil {
		return err
	}
	cmdDir, err := findCLICommandDir(cliDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	newestSource, ok, err := newestLiveCheckSourceModTime(cliDir, cmdDir)
	if err != nil {
		return err
	}
	if !ok || !binaryInfo.ModTime().Before(newestSource) {
		return nil
	}
	return rebuildLiveCheckBinary(cliDir, binaryPath)
}

func discoverLiveDogfoodCommands(binaryPath string) ([]liveDogfoodCommand, error) {
	out, err := runStdoutOnly(binaryPath, 15*time.Second, "agent-context")
	if err != nil {
		return nil, fmt.Errorf("agent-context failed: %w", err)
	}

	var ctx dogfoodAgentContext
	if err := json.Unmarshal(out, &ctx); err != nil {
		return nil, fmt.Errorf("parsing agent-context: %w", err)
	}

	var commands []liveDogfoodCommand
	for _, command := range ctx.Commands {
		collectLiveDogfoodCommands(nil, command, &commands)
	}
	sort.Slice(commands, func(i, j int) bool {
		return strings.Join(commands[i].Path, " ") < strings.Join(commands[j].Path, " ")
	})
	return commands, nil
}

// liveDogfoodFrameworkSkip names top-level commands that are framework
// scaffolding rather than API surface, so live dogfood does not probe them.
// "login" and "logout" are top-level aliases for interactive auth lifecycle
// flows: they launch or tear down browser-backed auth state and never make a
// probeable API call, so they belong here
// alongside the other framework commands.
var liveDogfoodFrameworkSkip = map[string]bool{
	"agent-context": true,
	"auth":          true,
	"completion":    true,
	"help":          true,
	"login":         true,
	"logout":        true,
	"version":       true,
}

// liveDogfoodHollowExemptPaths are generator commands on every printed CLI.
// Their examples need a saved profile, a learning id, or a placeholder the
// sandbox cannot satisfy, so the matrix skips them. They are not novel
// coverage. Match the full path: a leaf named "save" is not profile save.
var liveDogfoodHollowExemptPaths = map[string]bool{
	"which":             true,
	"tail":              true,
	"api":               true,
	"import":            true,
	"profile save":      true,
	"profile show":      true,
	"profile use":       true,
	"profile delete":    true,
	"learnings forget":  true,
	"learnings confirm": true,
	"learnings reject":  true,
}

// crossAPIListVerbs are leaf names a modern API CLI may expose as a
// list-shape companion to a get-shape command.
var crossAPIListVerbs = map[string]bool{
	"list": true, "all": true, "index": true,
	"query": true, "find": true, "search": true,
	"discover": true, "browse": true, "recent": true, "feed": true,
}

// cinemaListVerbs are domain-specific list verbs for media/cinema-class APIs
// that expose `popular`/`trending`/etc. as the canonical list shape rather
// than a plain `list` leaf. Keep cross-API generic verbs in
// crossAPIListVerbs; route new media-class verbs here.
var cinemaListVerbs = map[string]bool{
	"popular": true, "trending": true, "top_rated": true,
	"latest": true, "now_playing": true, "upcoming": true,
	"airing_today": true, "on_the_air": true,
}

func isCompanionLeaf(name string) bool {
	return crossAPIListVerbs[name] || cinemaListVerbs[name]
}

// mutatingVerbs name leaves whose semantics include writes/deletes against
// the API. Used as a deny-list overlay on the search-shape heuristic so a
// command like `delete --query=...` (mass delete by filter) is not probed
// with __printing_press_invalid__ against the live API.
var mutatingVerbs = map[string]bool{
	"delete": true, "destroy": true, "remove": true,
	"create": true, "add": true, "new": true,
	"update": true, "patch": true, "edit": true,
	"set": true, "modify": true, "replace": true,
	"post": true, "put": true, "send": true, "submit": true,
	"transfer": true, "cancel": true, "freeze": true, "unfreeze": true,
	"sync": true, "rename": true, "move": true, "copy": true,
	"mkdir": true, "rmdir": true, "upload": true,
}

var readVerbs = map[string]bool{
	"get": true, "list": true, "show": true, "read": true,
	"describe": true, "view": true, "info": true, "lookup": true,
	"fetch": true, "retrieve": true, "query": true, "find": true,
	"search": true, "status": true, "stats": true, "history": true,
	"recent": true, "feed": true,
}

func isMutatingLeaf(name string) bool {
	for _, token := range commandNameTokens(name) {
		if mutatingVerbs[token] {
			return true
		}
	}
	return false
}

func isReadLeaf(name string) bool {
	for _, token := range commandNameTokens(name) {
		if readVerbs[token] {
			return true
		}
	}
	return isCompanionLeaf(name)
}

func isSyncLeaf(name string) bool {
	return slices.Contains(commandNameTokens(name), "sync")
}

func liveDogfoodCommandMutates(command liveDogfoodCommand) bool {
	return commandMutates(command.Annotations, command.Path)
}

func commandMutates(annotations map[string]string, commandPath []string) bool {
	return commandMutation(annotations, commandPath).mutating
}

type commandMutationClassification struct {
	mutating     bool
	unclassified bool
}

func liveDogfoodCommandMutation(command liveDogfoodCommand) commandMutationClassification {
	return commandMutation(command.Annotations, command.Path)
}

func commandMutation(annotations map[string]string, commandPath []string) commandMutationClassification {
	if annotationIsTrueValue(annotations[mcpReadOnlyAnnotation]) {
		return commandMutationClassification{}
	}
	if annotationIsTrueValue(annotations[mcpLocalWriteAnnotation]) {
		return commandMutationClassification{mutating: true}
	}
	if method := strings.ToUpper(strings.TrimSpace(annotations[endpointMethodAnnotation])); method != "" {
		return commandMutationClassification{
			mutating: method == "POST" || method == "PUT" || method == "PATCH" || method == "DELETE",
		}
	}
	if len(commandPath) == 0 {
		return commandMutationClassification{}
	}
	if isMutatingLeaf(commandPath[len(commandPath)-1]) {
		return commandMutationClassification{mutating: true}
	}
	if isReadLeaf(commandPath[len(commandPath)-1]) {
		return commandMutationClassification{}
	}
	return commandMutationClassification{mutating: true, unclassified: true}
}

func commandNameTokens(name string) []string {
	return strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return r < 'a' || r > 'z'
	})
}

// companionCache is run-scoped: per-RunLiveDogfood maps keyed by the full
// companion argv (NUL-joined to avoid path/id collisions).
type companionCache struct {
	// results: NUL-joined argv → extracted id.
	results map[string]string
	// helps: companion path → cached --help output, so `--limit` detection
	// runs at most once per companion.
	helps map[string]string
}

// resolveCtx threads run-scoped state into the chained companion walk so
// individual helpers don't need to take the same five parameters.
type resolveCtx struct {
	binaryPath       string
	cliDir           string
	authEnvValue     string
	siblings         map[string][]liveDogfoodCommand
	cache            *companionCache
	timeout          time.Duration
	authTier         string
	allowDestructive bool
	liveHappyReuse   liveHappyReuse
	storeDBPath      string
	bodyFixtures     []liveDogfoodBodyFixture
	specEndpoints    []liveDogfoodSpecEndpoint
}

type liveDogfoodBodyFixture struct {
	names  []string
	method string
	path   string
}

func newCompanionCache() *companionCache {
	return &companionCache{
		results: map[string]string{},
		helps:   map[string]string{},
	}
}

func liveDogfoodCLINameForStore(binaryPath, requestedName string) string {
	name := strings.TrimSpace(requestedName)
	if name == "" {
		name = filepath.Base(binaryPath)
	}
	name = strings.TrimSuffix(name, ".exe")
	name = strings.TrimSuffix(name, "-dogfood")
	return name
}

func liveDogfoodDefaultDBPath(cliName string) string {
	if cliName == "" {
		return ""
	}
	home := currentSubprocessHome()
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return ""
		}
	}
	return filepath.Join(home, ".local", "share", cliName, "data.db")
}

func runLiveDogfoodPreSync(commands []liveDogfoodCommand, ctx resolveCtx) {
	if ctx.binaryPath == "" {
		return
	}
	for _, command := range commands {
		if len(command.Path) == 1 && command.Path[0] == "sync" {
			if _, heldBack := ctx.holdsBackLiveHappyPath(command); heldBack {
				return
			}
			_ = runLiveDogfoodMatrixProcess(ctx.binaryPath, ctx.cliDir, []string{"sync"}, 1, liveDogfoodPreSyncTimeout(ctx.timeout), nil)
			return
		}
	}
}

func liveDogfoodPreSyncTimeout(timeout time.Duration) time.Duration {
	const maxPreSyncTimeout = 5 * time.Second
	if timeout <= 0 || timeout > maxPreSyncTimeout {
		return maxPreSyncTimeout
	}
	return timeout
}

// buildSiblingMap groups commands by their joined parent path so the chain
// walker can look up sibling list-shape companions in O(1).
func buildSiblingMap(commands []liveDogfoodCommand) map[string][]liveDogfoodCommand {
	siblings := map[string][]liveDogfoodCommand{}
	for _, c := range commands {
		if len(c.Path) == 0 {
			continue
		}
		key := strings.Join(c.Path[:len(c.Path)-1], " ")
		siblings[key] = append(siblings[key], c)
	}
	return siblings
}

// findListCompanion picks the first sibling whose leaf name is in the
// companion-leaf allowlist (cross-API or cinema). Returns nil when no
// allowlisted sibling is present.
func findListCompanion(candidates []liveDogfoodCommand) *liveDogfoodCommand {
	for i := range candidates {
		path := candidates[i].Path
		if len(path) == 0 {
			continue
		}
		if isCompanionLeaf(path[len(path)-1]) {
			return &candidates[i]
		}
	}
	return nil
}

// resolveCommandPositionals walks the sibling list-shape chain to source a
// real id for each id-shape positional in command.Help's Usage line. Earlier-
// resolved ids are threaded into later list calls as positional context, so
// nested resources (projects/tasks/update <pid> <tid>) work end-to-end.
//
// Returns:
//   - (newArgs, false, "", source)   - placeholders substituted; run happy_path with newArgs
//   - (nil, true, reason, "")        - chain broke before an ID fixture source was available
//   - (happyArgs, false, "", "")     - no positionals at all; pass-through unchanged
func resolveCommandPositionals(command liveDogfoodCommand, happyArgs []string, annotatedPositionals int, ctx resolveCtx) ([]string, bool, string, string) {
	// Explicit pp:happy-args positionals are authoritative — skip placeholder
	// re-resolution, which would otherwise overwrite them via a list companion.
	// Flag-only pp:happy-args are the invocation: drop optional example
	// positionals, and still resolve required ones.
	if annotatedPositionals > 0 {
		return happyArgs, false, "", ""
	}
	if happyArgsAreFlagOnly(command) {
		happyArgs = omitOptionalPositionals(command, happyArgs)
	}
	placeholders, usageDepth := liveDogfoodPlaceholdersToResolve(command, happyArgs)
	if len(placeholders) == 0 {
		return happyArgs, false, "", ""
	}

	pathLen := len(command.Path)
	nPlaceholders := len(placeholders)
	// usageDepth counts every Usage positional, including an optional tail
	// that is not resolved, so each resolved placeholder keeps the parent
	// path its position in Usage implies.
	if pathLen < usageDepth {
		// More placeholders than path segments before the verb. Unusual
		// shape (top-level command with multiple positionals); skip.
		return nil, true, positionalFixtureSkipReason(fmt.Sprintf(
			"command path %v has fewer segments than placeholders (%d)", command.Path, usageDepth)), ""
	}

	resolved := make([]string, 0, nPlaceholders)
	storeResolved := 0
	for i, name := range placeholders {
		nameLower := strings.ToLower(name)
		// id-shape covers: bare "id", snake_case "*_id", or camelCase "*id"
		// where the prefix has at least one character (len > 2). Broader than
		// generator.go exampleValue's predicate — no spec type info is available
		// from CLI help text, so the string-type fence applied there is omitted.
		if !isIDShapePlaceholderName(nameLower) {
			return nil, true, positionalFixtureSkipReason(fmt.Sprintf("non-id positional %q at depth %d", name, i)), ""
		}

		// parent path of the verb that expects this placeholder.
		parentPath := command.Path[:pathLen-usageDepth+i]
		siblingKey := strings.Join(parentPath, " ")
		listCmd := findListCompanion(ctx.siblings[siblingKey])
		if listCmd == nil {
			if id, ok, storeAvailable := resolveStoreFixtureID(name, parentPath, ctx); ok {
				storeResolved++
				resolved = append(resolved, id)
				continue
			} else if storeAvailable {
				return nil, true, reasonRequiredParamFixture, ""
			}
			if liveDogfoodSyntheticPositionalValue(happyArgs, command.Path, i, usageDepth) {
				return nil, true, reasonRequiredParamFixture, ""
			}
			return nil, true, positionalFixtureSkipReason(fmt.Sprintf("no list companion at depth %d for %q", i, name)), ""
		}

		// A held-back companion is a real call like any other, so resolving
		// an ID through it would repeat the paid run this flag exists to
		// avoid. Fall back the way a failed companion does.
		if _, heldBack := ctx.holdsBackLiveHappyPath(*listCmd); heldBack {
			if id, ok, storeAvailable := resolveStoreFixtureID(name, parentPath, ctx); ok {
				storeResolved++
				resolved = append(resolved, id)
				continue
			} else if storeAvailable {
				return nil, true, reasonRequiredParamFixture, ""
			}
			return nil, true, positionalFixtureSkipReason(fmt.Sprintf(
				"list companion %q is a held-back live happy path at depth %d", strings.Join(listCmd.Path, " "), i)), ""
		}

		listArgs := append([]string{}, listCmd.Path...)
		listArgs = append(listArgs, resolved...)
		listArgs = append(listArgs, "--json")
		if companionSupportsLimit(*listCmd, ctx) {
			listArgs = append(listArgs, "--limit", "1")
		}

		cacheKey := strings.Join(listArgs, "\x00") // NUL avoids path/id collisions.
		if id, ok := ctx.cache.results[cacheKey]; ok {
			if id == "" {
				// Negative-cache sentinel: this companion already failed in this
				// run. Skip immediately so sibling get-shape commands sharing
				// the same companion don't each block on the same 30s timeout.
				if id, ok, storeAvailable := resolveStoreFixtureID(name, parentPath, ctx); ok {
					storeResolved++
					resolved = append(resolved, id)
					continue
				} else if storeAvailable {
					return nil, true, reasonRequiredParamFixture, ""
				}
				return nil, true, positionalFixtureSkipReason(fmt.Sprintf(
					"list companion previously failed at depth %d for %q", i, name)), ""
			}
			resolved = append(resolved, id)
			continue
		}

		run := runLiveDogfoodMatrixProcess(ctx.binaryPath, ctx.cliDir, listArgs, len(listCmd.Path), ctx.timeout, nil)
		if run.exitCode != 0 {
			ctx.cache.results[cacheKey] = "" // negative-cache sentinel
			if id, ok, storeAvailable := resolveStoreFixtureID(name, parentPath, ctx); ok {
				storeResolved++
				resolved = append(resolved, id)
				continue
			} else if storeAvailable {
				return nil, true, reasonRequiredParamFixture, ""
			}
			return nil, true, positionalFixtureSkipReason(fmt.Sprintf(
				"list companion failed at depth %d: exit %d", i, run.exitCode)), ""
		}

		id, ok := extractFirstIDFromJSON(run.stdout)
		if !ok {
			ctx.cache.results[cacheKey] = "" // negative-cache sentinel
			if id, ok, storeAvailable := resolveStoreFixtureID(name, parentPath, ctx); ok {
				storeResolved++
				resolved = append(resolved, id)
				continue
			} else if storeAvailable {
				return nil, true, reasonRequiredParamFixture, ""
			}
			return nil, true, positionalFixtureSkipReason(fmt.Sprintf(
				"no id parseable from companion at depth %d", i)), ""
		}

		ctx.cache.results[cacheKey] = id
		resolved = append(resolved, id)
	}

	fixtureSource := ""
	if storeResolved == nPlaceholders {
		fixtureSource = "store"
	}
	return substitutePositionals(happyArgs, command.Path, resolved), false, "", fixtureSource
}

func positionalFixtureSkipReason(detail string) string {
	if detail == "" || detail == reasonRequiredParamFixture || strings.Contains(detail, happyArgsFixtureHint) {
		return detail
	}
	return detail + "; " + happyArgsFixtureHint
}

// happyArgsAreFlagOnly reports a pp:happy-args value that sets flags and no
// positionals. An annotation that parses to nothing is not flag-only: it
// must not discard the Example's positionals.
func happyArgsAreFlagOnly(command liveDogfoodCommand) bool {
	raw := strings.TrimSpace(command.Annotations[happyArgsAnnotation])
	if raw == "" {
		return false
	}
	parsed := parseHappyArgsAnnotation(raw)
	return len(parsed.positionals) == 0 && len(parsed.flags) > 0
}

// omitOptionalPositionals drops optional Usage positionals from happy args.
// Flag values follow the same consumption rules as
// liveDogfoodSuppliedPositionalCount so `--limit 5` and `-l 5` stay flags.
func omitOptionalPositionals(command liveDogfoodCommand, happyArgs []string) []string {
	specs := extractPositionalPlaceholderSpecs(liveDogfoodUsageSuffix(command.Help))
	anyOptional := false
	for _, spec := range specs {
		if spec.optional {
			anyOptional = true
			break
		}
	}
	if !anyOptional {
		return happyArgs
	}

	valueFlags := liveDogfoodFlagValueNames(command.Help)
	shorthands := liveDogfoodShorthandTypes(command.Help)
	positionalCount := len(specs)
	start := min(len(command.Path), len(happyArgs))
	out := append([]string{}, happyArgs[:start]...)
	pos := 0
	afterTerminator := false
	for i := start; i < len(happyArgs); i++ {
		arg := happyArgs[i]
		if arg == "--" && !afterTerminator {
			afterTerminator = true
			out = append(out, arg)
			continue
		}
		if !afterTerminator && isLiveDogfoodFlagToken(arg) {
			out = append(out, arg)
			if cluster, short := strings.CutPrefix(arg, "-"); short && !strings.HasPrefix(cluster, "-") {
				consumesNext, known := liveDogfoodShorthandClusterValue(cluster, shorthands)
				if known {
					if consumesNext && i+1 < len(happyArgs) && !isLiveDogfoodFlagToken(happyArgs[i+1]) {
						i++
						out = append(out, happyArgs[i])
					}
					continue
				}
			}
			if !strings.Contains(arg, "=") && liveDogfoodFlagHasSeparateValueWithTypes(happyArgs, start, i, positionalCount, valueFlags) {
				i++
				out = append(out, happyArgs[i])
			}
			continue
		}
		if pos < len(specs) && specs[pos].optional {
			pos++
			continue
		}
		out = append(out, arg)
		pos++
	}
	return out
}

// resolveLiveDogfoodHappyArgs resolves positional fixtures, then substitutes
// a no-arg framework invocation when the command documents one. A
// blocked-fixture skip stays: the author already said no portable value exists.
func resolveLiveDogfoodHappyArgs(command liveDogfoodCommand, happyArgs []string, annotatedPositionals int, ctx resolveCtx) ([]string, bool, string, string) {
	args, skipped, reason, source := resolveCommandPositionals(command, happyArgs, annotatedPositionals, ctx)
	if !skipped || reason == reasonRequiredParamFixture {
		return args, skipped, reason, source
	}
	if pressArgs, ok := pressFrameworkHappyArgs(command); ok {
		return pressArgs, false, "", ""
	}
	return nil, true, reason, ""
}

// pressFrameworkHappyArgs is the no-fixture read for generator commands whose
// empty form exits 0. which lists its index with the query omitted. tail
// lists known resources when every positional is optional and --json is
// supported. A required positional is not invented: older tails reject a bare
// call, and that must stay a skip rather than a matrix failure. A non-empty
// pp:happy-args on tail is the author's fixture.
func pressFrameworkHappyArgs(command liveDogfoodCommand) ([]string, bool) {
	switch strings.Join(command.Path, " ") {
	case "which":
		if !liveDogfoodPositionalsAllOptional(command) {
			return nil, false
		}
		return append([]string{}, command.Path...), true
	case "tail":
		if strings.TrimSpace(command.Annotations[happyArgsAnnotation]) != "" {
			return nil, false
		}
		if !commandSupportsJSON(command.Help) || !liveDogfoodPositionalsAllOptional(command) {
			return nil, false
		}
		return append(append([]string{}, command.Path...), "--json"), true
	default:
		return nil, false
	}
}

func liveDogfoodPositionalsAllOptional(command liveDogfoodCommand) bool {
	specs := extractPositionalPlaceholderSpecs(liveDogfoodUsageSuffix(command.Help))
	if len(specs) == 0 {
		return false
	}
	for _, spec := range specs {
		if !spec.optional {
			return false
		}
	}
	return true
}

func liveDogfoodHollowExempt(feature NovelFeature, paths map[string]bool) bool {
	plan := commandPath(feature.Command)
	return plan != "" && paths[plan] && liveDogfoodHollowExemptPaths[plan]
}

func liveDogfoodHappySkipReason(feature NovelFeature, tests []LiveDogfoodTestResult) string {
	for _, result := range tests {
		if result.Kind != LiveDogfoodTestHappy || result.Status != LiveDogfoodStatusSkip {
			continue
		}
		if matchNovelFeature(feature, map[string]bool{commandPath(result.Command): true}, nil) {
			return result.Reason
		}
	}
	return ""
}

func addHollowFeature(report *LiveDogfoodReport, feature, reason string) {
	report.HollowFeatures = append(report.HollowFeatures, feature)
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return
	}
	if report.HollowReasons == nil {
		report.HollowReasons = make(map[string]string)
	}
	if _, exists := report.HollowReasons[feature]; !exists {
		report.HollowReasons[feature] = reason
	}
}

// liveDogfoodPlaceholdersToResolve returns the Usage positionals that need a
// fixture id, plus the full Usage positional count. An optional positional
// (`[name]`) that the happy args leave empty is dropped along with every
// later one, so the command runs as its Example wrote it instead of
// requiring a list-companion lookup it never asked for. Required positionals
// (`<name>`) always resolve.
func liveDogfoodPlaceholdersToResolve(command liveDogfoodCommand, happyArgs []string) ([]string, int) {
	specs := extractPositionalPlaceholderSpecs(liveDogfoodUsageSuffix(command.Help))
	if len(specs) == 0 {
		return nil, 0
	}
	supplied := -1
	names := make([]string, 0, len(specs))
	for i, spec := range specs {
		if spec.optional {
			if supplied < 0 {
				supplied = liveDogfoodSuppliedPositionalCount(happyArgs, command.Path, len(specs), liveDogfoodFlagValueNames(command.Help), liveDogfoodShorthandTypes(command.Help))
			}
			if i >= supplied {
				break
			}
		}
		names = append(names, spec.name)
	}
	return names, len(specs)
}

// liveDogfoodShorthandTypes maps each shorthand letter in help to whether it
// takes a value (`-l, --limit int` or `-l int`) or is boolean
// (`-v, --verbose`). Shorthands are case-sensitive, as in pflag, so `-v` and
// `-V` stay distinct.
func liveDogfoodShorthandTypes(help string) map[byte]bool {
	types := make(map[byte]bool)
	for line := range strings.SplitSeq(extractFlagsSection(help), "\n") {
		if decl, ok := parseLiveDogfoodFlagDecl(line); ok && decl.shorthand != 0 {
			types[decl.shorthand] = decl.takesValue
		}
	}
	return types
}

// liveDogfoodShorthandClusterValue reads a single-dash cluster the way pflag
// does and reports whether its last value-taking shorthand reads the next
// argument as its value. known is false when no letter appears in help.
func liveDogfoodShorthandClusterValue(cluster string, shorthands map[byte]bool) (consumesNext, known bool) {
	for i := 0; i < len(cluster); i++ {
		c := cluster[i]
		if c == '=' {
			return false, known
		}
		takesValue, ok := shorthands[c]
		if !ok {
			continue
		}
		known = true
		if takesValue {
			// The rest of the token, if any, is the value.
			return i == len(cluster)-1, true
		}
	}
	return false, known
}

// liveDogfoodSuppliedPositionalCount counts the positional values present in
// happy args after the command path. Typed value flags consume their
// separate value so `--limit 5` and `-l 5` are not mistaken for positionals,
// while a boolean shorthand such as `-V` leaves the next argument alone.
func liveDogfoodSuppliedPositionalCount(happyArgs, commandPath []string, positionalCount int, valueFlags map[string]struct{}, shorthands map[byte]bool) int {
	start := min(len(commandPath), len(happyArgs))
	count := 0
	afterTerminator := false
	for i := start; i < len(happyArgs); i++ {
		arg := happyArgs[i]
		if arg == "--" && !afterTerminator {
			afterTerminator = true
			continue
		}
		if !afterTerminator && isLiveDogfoodFlagToken(arg) {
			if cluster, short := strings.CutPrefix(arg, "-"); short && !strings.HasPrefix(cluster, "-") {
				consumesNext, known := liveDogfoodShorthandClusterValue(cluster, shorthands)
				if known {
					if consumesNext && i+1 < len(happyArgs) && !isLiveDogfoodFlagToken(happyArgs[i+1]) {
						i++
					}
					continue
				}
			}
			if !strings.Contains(arg, "=") && liveDogfoodFlagHasSeparateValueWithTypes(happyArgs, start, i, positionalCount, valueFlags) {
				i++
			}
			continue
		}
		count++
	}
	return count
}

// runsReal marks a mutating command whose happy path skips --dry-run, so a
// placeholder would reach the API exactly as it would for a read.
func happyPathSyntheticParamFixtureSkip(command liveDogfoodCommand, args []string, declared happyArgs, runsReal bool) string {
	if liveDogfoodCommandMutates(command) && !runsReal {
		return ""
	}
	if !happyArgsContainSyntheticFlagPlaceholder(args, command.Path) &&
		!happyArgsContainSyntheticPositionalPlaceholder(args, command.Path) &&
		!happyArgsDeclareFixtureBlockedFlag(declared) {
		return ""
	}
	return reasonRequiredParamFixture
}

// happyArgsDeclareFixtureBlockedFlag reports whether an explicit pp:happy-args
// flag carries a placeholder literal. Example-derived placeholders only count
// on id/token/key-shaped flags because an ordinary Example value such as
// `--query example-value` can still pass; an author-declared placeholder is a
// deliberate "no portable fixture exists" statement (continuation cursors,
// account-specific paths, resource URLs), so it counts on any flag.
func happyArgsDeclareFixtureBlockedFlag(declared happyArgs) bool {
	for i := 0; i+1 < len(declared.flags); i += 2 {
		if liveDogfoodSyntheticExampleValue(declared.flags[i+1]) {
			return true
		}
	}
	return false
}

func liveDogfoodSyntheticPositionalValue(happyArgs, commandPath []string, position, positionalCount int) bool {
	start := min(len(commandPath), len(happyArgs))
	seen := 0
	afterTerminator := false
	for i := start; i < len(happyArgs); i++ {
		arg := happyArgs[i]
		if arg == "--" {
			afterTerminator = true
			continue
		}
		if !afterTerminator && isLiveDogfoodFlagToken(arg) {
			if !strings.Contains(arg, "=") && liveDogfoodFlagHasSeparateValue(happyArgs, start, i, positionalCount) {
				i++
			}
			continue
		}
		if seen == position {
			return liveDogfoodSyntheticExampleValue(arg)
		}
		seen++
	}
	return false
}

func happyArgsContainSyntheticFlagPlaceholder(happyArgs, commandPath []string) bool {
	start := min(len(commandPath), len(happyArgs))
	for i := start; i < len(happyArgs); i++ {
		arg := happyArgs[i]
		if arg == "--" {
			return false
		}
		if !isLiveDogfoodFlagToken(arg) {
			continue
		}
		if flag, value, ok := strings.Cut(arg, "="); ok {
			if liveDogfoodSyntheticFixtureFlagValue(flag, value) {
				return true
			}
			continue
		}
		if i+1 < len(happyArgs) && !isLiveDogfoodFlagToken(happyArgs[i+1]) && liveDogfoodSyntheticFixtureFlagValue(arg, happyArgs[i+1]) {
			return true
		}
	}
	return false
}

func happyArgsContainSyntheticPositionalPlaceholder(happyArgs, commandPath []string) bool {
	start := min(len(commandPath), len(happyArgs))
	afterTerminator := false
	for i := start; i < len(happyArgs); i++ {
		arg := happyArgs[i]
		if arg == "--" {
			afterTerminator = true
			continue
		}
		if !afterTerminator && isLiveDogfoodFlagToken(arg) {
			if !strings.Contains(arg, "=") && liveDogfoodFlagHasSeparateValue(happyArgs, start, i, 0) {
				i++
			}
			continue
		}
		if liveDogfoodSyntheticExampleValue(arg) {
			return true
		}
	}
	return false
}

func liveDogfoodSyntheticFixtureFlagValue(flag, value string) bool {
	if !liveDogfoodSyntheticExampleValue(value) {
		return false
	}
	flag = strings.TrimLeft(strings.TrimSpace(flag), "-")
	if flag == "" {
		return false
	}
	name := strings.ToLower(strings.ReplaceAll(flag, "_", "-"))
	if name == "id" || name == "ids" || strings.HasSuffix(name, "-id") || strings.HasSuffix(name, "-ids") {
		return true
	}
	if strings.HasSuffix(name, "id") && len(name) > 2 {
		return true
	}
	return strings.Contains(name, "token") || strings.Contains(name, "key")
}

func liveDogfoodSyntheticExampleValue(value string) bool {
	value = strings.Trim(strings.TrimSpace(value), `"'`)
	switch value {
	case "example-value", piiplaceholders.SyntheticUUID, "your-token-here":
		return true
	default:
		return false
	}
}

func resolveStoreFixtureID(placeholder string, parentPath []string, ctx resolveCtx) (string, bool, bool) {
	return liveDogfoodStoreFixtureID(ctx.storeDBPath, storeResourceCandidates(placeholder, parentPath), ctx.timeout)
}

func liveDogfoodStoreFixtureID(dbPath string, candidates []string, timeout time.Duration) (string, bool, bool) {
	if dbPath == "" || len(candidates) == 0 {
		return "", false, false
	}
	if _, err := os.Stat(dbPath); err != nil {
		return "", false, false
	}
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		return "", false, false
	}
	table, err := runSQLiteScalar(sqlite, dbPath, `SELECT name FROM sqlite_master WHERE type='table' AND name='resources'`, timeout)
	if err != nil {
		return "", false, false
	}
	if strings.TrimSpace(table) == "" {
		return "", false, true
	}
	query := fmt.Sprintf(
		"SELECT id FROM resources WHERE resource_type IN (%s) ORDER BY updated_at DESC LIMIT 1",
		sqlLiteralList(candidates),
	)
	id, err := runSQLiteScalar(sqlite, dbPath, query, timeout)
	if err != nil {
		return "", false, true
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", false, true
	}
	if line, _, ok := strings.Cut(id, "\n"); ok {
		id = strings.TrimSpace(line)
	}
	return id, true, true
}

func runSQLiteScalar(sqlite, dbPath, query string, timeout time.Duration) (string, error) {
	if timeout <= 0 || timeout > 2*time.Second {
		timeout = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, sqlite, "-batch", "-noheader", dbPath, query)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func storeResourceCandidates(placeholder string, parentPath []string) []string {
	var out []string
	add := func(v string) {
		v = strings.Trim(strings.ToLower(v), " <>{}[]()")
		v = strings.TrimSuffix(v, "_id")
		v = strings.TrimSuffix(v, "-id")
		if strings.HasSuffix(v, "id") && len(v) > 2 {
			v = strings.TrimSuffix(v, "id")
			v = strings.TrimRight(v, "-_")
		}
		v = strings.Trim(v, "-_ ")
		if v == "" {
			return
		}
		variants := []string{v, strings.ReplaceAll(v, "_", "-"), strings.ReplaceAll(v, "-", "_")}
		for _, variant := range variants {
			if variant == "" || slices.Contains(out, variant) {
				continue
			}
			out = append(out, variant)
			if !strings.HasSuffix(variant, "s") {
				plural := variant + "s"
				if !slices.Contains(out, plural) {
					out = append(out, plural)
				}
			}
		}
	}
	if len(parentPath) > 0 {
		add(parentPath[len(parentPath)-1])
	}
	add(placeholder)
	return out
}

func sqlLiteralList(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, "'"+strings.ReplaceAll(value, "'", "''")+"'")
	}
	return strings.Join(quoted, ", ")
}

// substitutePositionals replaces the first len(resolved) non-flag args in
// happyArgs (after command.Path) with the resolved ids. The walk preserves
// flags interleaved with positionals so an example like
// `--limit 5 widgets get <id>` stays intact when the placeholder is
// substituted in. Args before command.Path are preserved untouched.
func substitutePositionals(happyArgs, commandPath []string, resolved []string) []string {
	out := make([]string, 0, len(happyArgs))
	out = append(out, happyArgs[:min(len(commandPath), len(happyArgs))]...)
	idx := 0
	for j := len(commandPath); j < len(happyArgs); j++ {
		arg := happyArgs[j]
		if !strings.HasPrefix(arg, "-") && idx < len(resolved) {
			out = append(out, resolved[idx])
			idx++
		} else {
			out = append(out, arg)
		}
	}
	return out
}

// companionSupportsLimit checks the companion's --help for a --limit flag,
// caching the result. Lazy: only invoked once per companion path because
// the chain walker calls findListCompanion before each invocation and we
// only consult --help when a companion was actually selected.
func companionSupportsLimit(companion liveDogfoodCommand, ctx resolveCtx) bool {
	pathKey := strings.Join(companion.Path, " ")
	help, cached := ctx.cache.helps[pathKey]
	if !cached {
		helpArgs := append(append([]string{}, companion.Path...), "--help")
		run := runLiveDogfoodMatrixProcess(ctx.binaryPath, ctx.cliDir, helpArgs, len(companion.Path), ctx.timeout, nil)
		if run.exitCode != 0 {
			ctx.cache.helps[pathKey] = ""
			return false
		}
		help = run.stdout + run.stderr
		ctx.cache.helps[pathKey] = help
	}
	return slices.Contains(extractFlagNames(help), "limit")
}

// extractFirstIDFromJSON tries canonical REST and GraphQL response shapes
// in order; see inline `// Path N:` comments for the priority list.
// UseNumber() preserves large numeric ids (e.g., snowflake > 2^53) through
// fmt.Sprint without scientific notation.
func extractFirstIDFromJSON(stdout string) (string, bool) {
	dec := json.NewDecoder(strings.NewReader(stdout))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return "", false
	}

	// Path 1: .results[0].id
	if id, ok := pickIDFromArrayKey(root, "results"); ok {
		return id, true
	}
	// Path 2: .results.items[0].id / .results.items[0].<resource>_id
	if id, ok := pickIDFromNestedArrayKey(root, "results", "items"); ok {
		return id, true
	}
	// Path 3: top-level array .[0].id
	if id, ok := pickIDFromTopArray(root); ok {
		return id, true
	}
	// Path 4: .items[0].id
	if id, ok := pickIDFromArrayKey(root, "items"); ok {
		return id, true
	}
	// Path 5: .data[0].id (only when .data is an ARRAY — GraphQL data is an object)
	if obj, ok := root.(map[string]any); ok {
		if dataArr, ok := obj["data"].([]any); ok {
			if id, ok := firstIDFromArray(dataArr); ok {
				return id, true
			}
		}
	}
	// Path 6: .list[0].id
	if id, ok := pickIDFromArrayKey(root, "list"); ok {
		return id, true
	}
	// Path 7: .data.<any>.nodes[0].id
	if id, ok := pickIDFromGraphQLConnection(root, "nodes", false); ok {
		return id, true
	}
	// Path 8: .data.<any>.edges[0].node.id
	if id, ok := pickIDFromGraphQLConnection(root, "edges", true); ok {
		return id, true
	}
	return "", false
}

func pickIDFromArrayKey(root any, key string) (string, bool) {
	obj, ok := root.(map[string]any)
	if !ok {
		return "", false
	}
	arr, ok := obj[key].([]any)
	if !ok {
		return "", false
	}
	return firstIDFromArray(arr)
}

func pickIDFromNestedArrayKey(root any, outerKey, innerKey string) (string, bool) {
	obj, ok := root.(map[string]any)
	if !ok {
		return "", false
	}
	outer, ok := obj[outerKey].(map[string]any)
	if !ok {
		return "", false
	}
	arr, ok := outer[innerKey].([]any)
	if !ok {
		return "", false
	}
	return firstIDFromArray(arr)
}

func pickIDFromTopArray(root any) (string, bool) {
	arr, ok := root.([]any)
	if !ok {
		return "", false
	}
	return firstIDFromArray(arr)
}

func firstIDFromArray(arr []any) (string, bool) {
	if len(arr) == 0 {
		return "", false
	}
	first, ok := arr[0].(map[string]any)
	if !ok {
		return "", false
	}
	if id, ok := idValueAsString(first["id"]); ok {
		return id, true
	}
	return "", false
}

// pickIDFromGraphQLConnection walks .data... looking for a `connectionKey`
// (`nodes` or `edges`) array within a bounded subtree. Handles two shapes:
//
//	Shape A — depth 1 under .data (Shopify, Linear, Notion):
//	  .data.<resource>.<connectionKey>[0]...
//
//	Shape B — depth 2 under .data (GitHub Relay viewer.repos.edges):
//	  .data.<wrapper>.<resource>.<connectionKey>[0]...
//
// edgeShape=true reads id from .node.id under each entry (Relay edges);
// edgeShape=false reads id directly from each entry (nodes). The walk is
// bounded to depth 2 to avoid pathological recursion on deeply nested
// responses that don't carry an id-shaped first element.
func pickIDFromGraphQLConnection(root any, connectionKey string, edgeShape bool) (string, bool) {
	obj, ok := root.(map[string]any)
	if !ok {
		return "", false
	}
	data, ok := obj["data"].(map[string]any)
	if !ok {
		return "", false
	}
	// Try depth 1 then depth 2.
	for depth := 1; depth <= 2; depth++ {
		if id, ok := walkForConnection(data, connectionKey, edgeShape, depth); ok {
			return id, true
		}
	}
	return "", false
}

// walkForConnection descends `depth` levels into nested map[string]any
// values, returning the first matching connection's id.
func walkForConnection(node map[string]any, connectionKey string, edgeShape bool, depth int) (string, bool) {
	if depth == 0 {
		arr, ok := node[connectionKey].([]any)
		if !ok || len(arr) == 0 {
			return "", false
		}
		first, ok := arr[0].(map[string]any)
		if !ok {
			return "", false
		}
		if edgeShape {
			n, ok := first["node"].(map[string]any)
			if !ok {
				return "", false
			}
			return idValueAsString(n["id"])
		}
		return idValueAsString(first["id"])
	}
	for _, child := range node {
		childObj, ok := child.(map[string]any)
		if !ok {
			continue
		}
		if id, ok := walkForConnection(childObj, connectionKey, edgeShape, depth-1); ok {
			return id, true
		}
	}
	return "", false
}

func idValueAsString(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	switch t := v.(type) {
	case string:
		if t == "" {
			return "", false
		}
		return t, true
	case json.Number:
		return t.String(), true
	case bool:
		return "", false
	default:
		return fmt.Sprint(v), true
	}
}

func collectLiveDogfoodCommands(prefix []string, command dogfoodAgentCommand, cmds *[]liveDogfoodCommand) {
	if command.Name == "" || liveDogfoodFrameworkSkip[command.Name] {
		return
	}

	next := append(append([]string{}, prefix...), command.Name)
	if len(command.Subcommands) == 0 {
		*cmds = append(*cmds, liveDogfoodCommand{Path: next, Annotations: command.Annotations})
		return
	}
	if command.Runnable && !annotationIsTrueValue(command.Annotations[liveDogfoodParentGroupAnnotation]) {
		*cmds = append(*cmds, liveDogfoodCommand{Path: next, Annotations: command.Annotations})
	}
	for _, sub := range command.Subcommands {
		collectLiveDogfoodCommands(next, sub, cmds)
	}
}

func loadLiveDogfoodParsedSpec(cliDir string) *apispec.APISpec {
	for _, specPath := range liveDogfoodBundledSpecPaths(cliDir) {
		data, err := openapiparser.LoadSpecBytes(specPath, false, false)
		if err != nil {
			continue
		}

		parsed, err := apispec.ParseBytes(data)
		if err != nil {
			parsed, err = openapiparser.ParseWithOptions(data, openapiparser.ParseOptions{
				Path:    specPath,
				Lenient: true,
			})
		}
		if err != nil || parsed == nil {
			continue
		}
		return parsed
	}
	return nil
}

func loadLiveDogfoodBodyFixtures(cliDir string) []liveDogfoodBodyFixture {
	return liveDogfoodBodyFixturesFromSpec(loadLiveDogfoodParsedSpec(cliDir))
}

func liveDogfoodBodyFixturesFromSpec(parsed *apispec.APISpec) []liveDogfoodBodyFixture {
	if parsed == nil {
		return nil
	}
	var fixtures []liveDogfoodBodyFixture
	for resourceName, resource := range parsed.Resources {
		fixtures = appendLiveDogfoodBodyFixtures(fixtures, []string{resourceName}, resource, "")
	}
	return fixtures
}

func liveDogfoodBundledSpecPaths(cliDir string) []string {
	paths := make([]string, 0, 3)
	for _, name := range []string{"spec.json", "spec.yaml", "spec.yml"} {
		path := filepath.Join(cliDir, name)
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			paths = append(paths, path)
		}
	}
	return paths
}

func appendLiveDogfoodBodyFixtures(fixtures []liveDogfoodBodyFixture, prefix []string, resource apispec.Resource, inheritedBaseURL string) []liveDogfoodBodyFixture {
	for endpointName, endpoint := range resource.Endpoints {
		if !liveDogfoodEndpointHasUnsynthesizableBody(endpoint) {
			continue
		}
		fullName := append(append([]string{}, prefix...), endpointName)
		names := []string{strings.Join(fullName, ".")}
		for start := 1; start < len(fullName)-1; start++ {
			names = append(names, strings.Join(fullName[start:], "."))
		}
		baseURL := strings.TrimSpace(endpoint.BaseURL)
		if baseURL == "" {
			baseURL = strings.TrimSpace(resource.BaseURL)
		}
		if baseURL == "" {
			baseURL = inheritedBaseURL
		}
		fixtures = append(fixtures, liveDogfoodBodyFixture{
			names:  names,
			method: strings.ToUpper(strings.TrimSpace(endpoint.Method)),
			path:   normalizeLiveDogfoodPathWithBase(baseURL, endpoint.Path),
		})
	}
	for subName, subResource := range resource.SubResources {
		childPrefix := append(append([]string{}, prefix...), subName)
		fixtures = appendLiveDogfoodBodyFixtures(fixtures, childPrefix, subResource, inheritedBaseURL)
	}
	return fixtures
}

func normalizeLiveDogfoodPathWithBase(baseURL, path string) string {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	path = strings.TrimSpace(path)
	if baseURL != "" && !strings.HasPrefix(path, "https://") && !strings.HasPrefix(path, "http://") {
		path = baseURL + path
	}
	return normalizeLiveDogfoodPath(path)
}

func liveDogfoodEndpointHasUnsynthesizableBody(endpoint apispec.Endpoint) bool {
	if endpoint.BodyJSONFallback {
		return endpoint.BodyRequired
	}
	for _, param := range endpoint.Body {
		if param.Required && liveDogfoodAggregateBodyParam(param) && !liveDogfoodBodyParamHasScalarLeaf(param) {
			return true
		}
	}
	return false
}

func liveDogfoodAggregateBodyParam(param apispec.Param) bool {
	typ := strings.ToLower(strings.TrimSpace(param.Type))
	return typ == "object" || typ == "array"
}

func liveDogfoodBodyParamHasScalarLeaf(param apispec.Param) bool {
	typ := strings.ToLower(strings.TrimSpace(param.Type))
	if typ == "array" && strings.TrimSpace(param.ItemType) != "" {
		itemType := strings.ToLower(strings.TrimSpace(param.ItemType))
		if itemType != "object" && itemType != "array" {
			return true
		}
	}
	for _, field := range param.Fields {
		if !liveDogfoodAggregateBodyParam(field) || liveDogfoodBodyParamHasScalarLeaf(field) {
			return true
		}
	}
	return false
}

func normalizeLiveDogfoodPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	path = strings.TrimRight(path, "/")
	if path == "" {
		return "/"
	}
	return path
}

func liveDogfoodUnsynthesizableBodyFixtureSkip(command liveDogfoodCommand, fixtures []liveDogfoodBodyFixture) string {
	if strings.TrimSpace(command.Annotations[happyArgsAnnotation]) == "" && strings.TrimSpace(command.Annotations[happyStdinAnnotation]) == "" {
		endpointName := strings.TrimSpace(command.Annotations[endpointAnnotation])
		if endpointName == "" {
			return ""
		}

		method := strings.ToUpper(strings.TrimSpace(command.Annotations[endpointMethodAnnotation]))
		path := normalizeLiveDogfoodPath(command.Annotations[endpointPathAnnotation])
		var matches []liveDogfoodBodyFixture
		for _, fixture := range fixtures {
			nameMatch := slices.ContainsFunc(fixture.names, func(name string) bool {
				return strings.EqualFold(name, endpointName)
			})
			pathMatch := method != "" && path != "" && method == fixture.method && path == fixture.path
			if nameMatch || pathMatch {
				matches = append(matches, fixture)
			}
		}
		if len(matches) == 1 {
			return reasonUnsynthesizableBody
		}
		if len(matches) > 1 && path != "" {
			pathMatches := 0
			for _, match := range matches {
				if method == match.method && path == match.path {
					pathMatches++
				}
			}
			if pathMatches == 1 {
				return reasonUnsynthesizableBody
			}
		}
	}
	return ""
}

func runLiveDogfoodCommand(command liveDogfoodCommand, ctx resolveCtx) []LiveDogfoodTestResult {
	commandName := strings.Join(command.Path, " ")

	// Destructive-at-auth short-circuit: commands that rotate or revoke
	// the runner's bearer would 401-cascade every subsequent test. Skips
	// don't count toward MatrixSize (see finalizeLiveDogfoodReport).
	if !ctx.allowDestructive && isDestructiveAtAuth(command.Annotations, command.Path) {
		return []LiveDogfoodTestResult{
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHelp, reasonDestructiveAtAuth),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, reasonDestructiveAtAuth),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, reasonDestructiveAtAuth),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestDryRunJSON, reasonDestructiveAtAuth),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, reasonDestructiveAtAuth),
		}
	}

	helpArgs := append(append([]string{}, command.Path...), "--help")
	helpRun := runLiveDogfoodMatrixProcess(ctx.binaryPath, ctx.cliDir, helpArgs, len(command.Path), ctx.timeout, nil)
	helpResult := liveDogfoodResult(commandName, LiveDogfoodTestHelp, helpArgs, helpRun, ctx.authEnvValue)
	helpPassed := helpRun.exitCode == 0
	help := helpRun.stdout + helpRun.stderr
	if helpPassed && extractExamplesSection(help) == "" {
		if reason := liveDogfoodOmittedExampleSkipReason(command, ctx.specEndpoints); reason != "" {
			helpResult.Status = LiveDogfoodStatusSkip
			helpResult.Reason = reason
			// No declared fixture means the rest of the matrix cannot run.
			// Continuing would fail reads with "missing runnable example"
			// and still block promotion. A pp:happy-args or pp:happy-stdin
			// fixture stays probed; only the help row is non-blocking.
			if !liveDogfoodCommandHasDeclaredFixture(command) {
				return []LiveDogfoodTestResult{
					helpResult,
					skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, reason),
					skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, reason),
					skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, reason),
				}
			}
		} else {
			helpPassed = false
			helpResult.Status = LiveDogfoodStatusFail
			helpResult.Reason = "missing Examples section"
		}
	}
	if helpPassed && helpResult.Status != LiveDogfoodStatusSkip {
		helpResult.Status = LiveDogfoodStatusPass
		helpResult.Reason = ""
	}

	results := []LiveDogfoodTestResult{helpResult}
	if !helpPassed {
		results = append(results,
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, "help check failed"),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, "help check failed"),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, "help check failed"),
		)
		return results
	}

	command.Help = help
	// Success is exit 0 plus any code the command declares via
	// pp:typed-exit-codes (or a command-level "Exit codes:" help block) — the
	// same contract `verify` honors. Commands with no declaration keep the
	// default {0}, so their happy/json verdicts are unchanged.
	successCodes := liveDogfoodSuccessExitCodes(command)
	mutation := liveDogfoodCommandMutation(command)
	mutating := mutation.mutating
	useDryRun := mutating && commandSupportsDryRun(command.Help)
	// Live happy path needs two keys: the command opts in by annotation and
	// the operator opts in per run with --allow-destructive. Either alone
	// keeps the default dry-run behavior.
	liveHappy := mutating && ctx.allowDestructive && annotationIsTrueValue(command.Annotations[liveHappyPathAnnotation])
	// A preview happy path writes nothing without its confirm flag, so it
	// runs for real without the matrix-wide --allow-destructive. The
	// destructive-at-auth short-circuit above still applies.
	previewHappy := mutating && !liveHappy && annotationIsTrueValue(command.Annotations[previewHappyPathAnnotation])
	if liveHappy || previewHappy {
		useDryRun = false
	}
	if reason, heldBack := ctx.holdsBackLiveHappyPath(command); heldBack && !useDryRun && !previewHappy {
		// Return before anything can execute it: this command opted in to a
		// real run, so even an error probe could reach the paid upstream.
		return append(results,
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, reason),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, reason),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, reason),
		)
	}
	appendDryRunJSON := func(args []string, argsOK bool, stdin []byte, skipReason string) {
		if dryRunJSON := probeLiveDogfoodDryRunJSON(command, ctx, mutation, args, stdin, argsOK, skipReason); dryRunJSON != nil {
			results = append(results, *dryRunJSON)
		}
	}

	if annotationIsTrueValue(command.Annotations[interactiveAnnotation]) {
		results = append(results,
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, reasonInteractiveCommand),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, reasonInteractiveCommand),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, reasonInteractiveCommand),
		)
		if useDryRun {
			results = append(results, skippedLiveDogfoodResult(commandName, LiveDogfoodTestErrorReal, reasonInteractiveCommand))
		}
		appendDryRunJSON(nil, false, nil, reasonInteractiveCommand)
		return results
	}

	tierSkip := liveDogfoodRequiresTierSkipReason(command.Annotations, ctx.authTier)
	if tierSkip != "" {
		results = append(results,
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, tierSkip),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, tierSkip),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, tierSkip),
		)
		if useDryRun {
			results = append(results, skippedLiveDogfoodResult(commandName, LiveDogfoodTestErrorReal, tierSkip))
		}
		appendDryRunJSON(nil, false, nil, tierSkip)
		return results
	}

	if mutating && len(command.Path) > 0 && isSyncLeaf(command.Path[len(command.Path)-1]) && !useDryRun {
		results = append(results,
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, reasonSyncDryRunRequired),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, reasonSyncDryRunRequired),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, reasonSyncDryRunRequired),
		)
		appendDryRunJSON(nil, false, nil, reasonSyncDryRunRequired)
		return results
	}

	bodyFixtureSkip := liveDogfoodUnsynthesizableBodyFixtureSkip(command, ctx.bodyFixtures)
	stdinFixture := strings.TrimSpace(command.Annotations[happyStdinAnnotation])
	stdinOnly := liveDogfoodCommandStdinOnly(command)
	if stdinOnly && stdinFixture == "" {
		results = append(results,
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, reasonNoStdinFixture),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, reasonNoStdinFixture),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, reasonNoStdinFixture),
		)
		appendDryRunJSON(nil, false, nil, reasonNoStdinFixture)
		return results
	}
	var stdinPayload []byte
	if stdinFixture != "" {
		stdinPayload = []byte(stdinFixture)
		if !json.Valid(stdinPayload) {
			results = append(results,
				failedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, nil, "invalid pp:happy-stdin fixture"),
				failedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, nil, "invalid pp:happy-stdin fixture"),
			)
			appendDryRunJSON(nil, false, nil, "invalid pp:happy-stdin fixture")
			return results
		}
	}
	happyArgs, ok, parsedHappyArgs := liveDogfoodHappyArgsParsed(command)
	if stdinFixture != "" {
		happyArgs = liveDogfoodAppendStdinArg(happyArgs)
		ok = true
	}
	if !ok {
		if bodyFixtureSkip != "" {
			results = append(results,
				skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, bodyFixtureSkip),
				skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, bodyFixtureSkip),
				skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, bodyFixtureSkip),
			)
			appendDryRunJSON(nil, false, stdinPayload, bodyFixtureSkip)
			return results
		}
		if mutating {
			results = append(results,
				skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, reasonMutatingRunnableFixture),
				skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, reasonMutatingRunnableFixture),
				skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, reasonMutatingRunnableFixture),
			)
			appendDryRunJSON(nil, false, stdinPayload, reasonMutatingRunnableFixture)
			return results
		}
		results = append(results,
			failedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, command.Path, "missing runnable example"),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, "missing runnable example"),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, "missing runnable example"),
		)
		appendDryRunJSON(nil, false, stdinPayload, "missing runnable example")
		return results
	}

	fixtureSkip := happyPathFileFixtureSkipForCommand(command, happyArgs, ctx.cliDir)
	resolvedArgs, resolveSkipped, resolveReason, fixtureSource := resolveLiveDogfoodHappyArgs(command, happyArgs, len(parsedHappyArgs.positionals), ctx)
	syntheticParamSkip := ""
	if fixtureSkip == "" && !resolveSkipped {
		syntheticParamSkip = happyPathSyntheticParamFixtureSkip(command, resolvedArgs, parsedHappyArgs, previewHappy)
	}
	switch {
	case bodyFixtureSkip != "":
		results = append(results,
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, bodyFixtureSkip),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, bodyFixtureSkip),
		)
	case fixtureSkip != "":
		results = append(results,
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, fixtureSkip),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, fixtureSkip),
		)
	case resolveSkipped:
		results = append(results,
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, resolveReason),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, resolveReason),
		)
	case syntheticParamSkip != "":
		results = append(results,
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, syntheticParamSkip),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, syntheticParamSkip),
		)
	case mutation.unclassified && !useDryRun && !liveHappy && !previewHappy:
		results = append(results,
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, reasonUnclassifiedNoMethod),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, reasonUnclassifiedNoMethod),
			skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, reasonUnclassifiedNoMethod),
		)
		appendDryRunJSON(happyArgs, true, stdinPayload, reasonUnclassifiedNoMethod)
		return results
	default:
		happyArgs = resolvedArgs

		// Skip live Example execution for classified mutators that cannot
		// preview. Stdin fixtures are curated request bodies, so they still
		// run; missing-example / no-stdin / resolve skips above stay more
		// specific. error_path keeps its own mutating skip after the switch.
		if mutating && !useDryRun && !ctx.allowDestructive && !previewHappy && !mutation.unclassified && len(stdinPayload) == 0 {
			results = append(results,
				skippedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, reasonMutatingRequiresAllowDestructive),
				skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, reasonMutatingRequiresAllowDestructive),
			)
			break
		}
		if previewHappy {
			if flag := liveDogfoodConfirmFlag(happyArgs, liveDogfoodShorthandTypes(command.Help)); flag != "" {
				results = append(results,
					failedLiveDogfoodResult(commandName, LiveDogfoodTestHappy, happyArgs, fmt.Sprintf("%s: %s", reasonPreviewHappyConfirmFlag, flag)),
					skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, reasonPreviewHappyConfirmFlag),
				)
				break
			}
		}

		runArgs := happyArgs
		realOptIn := (annotationIsTrueValue(command.Annotations[liveHappyPathAnnotation]) && !useDryRun) || previewHappy
		declaredHappyArgs := strings.TrimSpace(command.Annotations[happyArgsAnnotation]) != ""
		// pp:happy-args is the author's happy path. A --dry-run copied from
		// the Example is not part of that path, so a read and an approved
		// live run must not inherit it. Putting --dry-run in pp:happy-args
		// keeps the preview. The mutating dry-run path forces an enabled
		// flag so --dry-run=false or an unrecognized value cannot run it.
		if useDryRun {
			runArgs = ensureLiveDogfoodDryRunArg(happyArgs, command.Help)
		} else if !happyArgsMentionDryRun(parsedHappyArgs) && (realOptIn || declaredHappyArgs) {
			runArgs = stripLiveDogfoodDryRunFlags(happyArgs, command.Help)
		}
		// Ask for JSON on the one live run so json_fidelity can be judged
		// from it instead of from a second paid run. The approved args
		// are never stripped: --output can be a file destination, so an
		// explicit output mode leaves json_fidelity skipped instead.
		// An author-requested --dry-run is not that live run.
		liveOnce := realOptIn && !liveDogfoodEffectiveDryRun(runArgs, command.Help)
		if liveOnce && commandSupportsJSON(command.Help) && !hasExplicitNonJSONOutputMode(runArgs) {
			runArgs = appendJSONArg(runArgs)
		}
		runArgs = protectLiveDogfoodNegativeNumericPositionals(runArgs, command.Path,
			len(extractPositionalPlaceholders(liveDogfoodUsageSuffix(command.Help))), liveDogfoodFlagValueNames(command.Help), liveDogfoodFlagNames(command.Help))

		// Capture the baseline before the write. A read after the call cannot
		// tell a silent no-op from a server that stored a different value.
		readback := startLiveDogfoodWriteReadback(command, ctx, runArgs, stdinPayload, previewHappy)
		happyRun := runLiveDogfoodMatrixProcess(ctx.binaryPath, ctx.cliDir, runArgs, len(command.Path), ctx.timeout, stdinPayload)
		happyResult := liveDogfoodResult(commandName, LiveDogfoodTestHappy, runArgs, happyRun, ctx.authEnvValue)
		happyResult.FixtureSource = fixtureSource
		happyResult = annotateLiveDogfoodDryRun(happyResult, command.Help)
		if happyResult.requestsDryRun {
			happyResult.dryRunHollowReason = formatDryRunHollowReason(happyResult.Args, liveDogfoodDryRunTokenSource(command, parsedHappyArgs, useDryRun))
		}
		if happyRun.exitCode == 0 {
			happyResult.Status = LiveDogfoodStatusPass
			happyResult.Reason = ""
		} else if successCodes[happyRun.exitCode] {
			happyResult.Status = LiveDogfoodStatusSkip
			happyResult.Reason = liveDogfoodDeclaredNonzeroExitReason(happyRun.exitCode)
			if liveDogfoodStructuredOutcome(happyRun) {
				happyResult.Status = LiveDogfoodStatusPass
			}
		} else if featureAbsentReason := liveDogfoodFeatureAbsentFixtureReason(happyRun); featureAbsentReason != "" {
			happyResult.Status = LiveDogfoodStatusSkip
			happyResult.Reason = featureAbsentReason
		} else if liveDogfoodUnverifiedNeedsAccess(happyRun) {
			happyResult.Status = LiveDogfoodStatusUnverified
			happyResult.Reason = reasonUnverifiedNeedsAccess
		} else if liveDogfoodUnavailableForRunner(happyRun) {
			happyResult.Status = LiveDogfoodStatusSkip
			happyResult.Reason = reasonUnavailableRunnerCredentials
		} else if requiredParamReason := liveDogfoodRequiredParamFixtureReason(happyRun); requiredParamReason != "" {
			happyResult.Status = LiveDogfoodStatusSkip
			happyResult.Reason = requiredParamReason
		}
		results = append(results, happyResult)
		if readback != nil {
			if extra := readback.finish(happyResult, happyRun, ctx.authEnvValue); extra != nil {
				results = append(results, *extra)
			}
		}

		if (happyResult.Status == LiveDogfoodStatusSkip || happyResult.Status == LiveDogfoodStatusUnverified) &&
			(happyResult.Reason == reasonUnavailableRunnerCredentials ||
				happyResult.Reason == reasonUnverifiedNeedsAccess ||
				happyResult.Reason == reasonRequiredParamFixture ||
				happyResult.Reason == reasonFeatureAbsentFixture) {
			jsonResult := skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, happyResult.Reason)
			if happyResult.Status == LiveDogfoodStatusUnverified {
				jsonResult.Status = LiveDogfoodStatusUnverified
			}
			jsonResult.FixtureSource = fixtureSource
			jsonResult.OutputSample = happyResult.OutputSample
			jsonResult.ExitCode = happyResult.ExitCode
			results = append(results, jsonResult)
		} else if liveOnce && commandSupportsJSON(command.Help) && hasExplicitNonJSONOutputMode(runArgs) {
			// The approved args chose a non-JSON output mode and are never
			// rewritten, and the side effect never runs twice, so there is no
			// JSON run to judge.
			results = append(results, skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, reasonLiveHappyExplicitOutputMode))
		} else if commandSupportsJSON(command.Help) {
			jsonArgs := runArgs
			if hasExplicitNonJSONOutputMode(jsonArgs) {
				jsonArgs = removeNonJSONOutputModes(jsonArgs)
			}
			jsonArgs = appendJSONArg(jsonArgs)
			var jsonRun liveDogfoodRun
			if liveOnce {
				// Never repeat an opted-in real run: a second paid generation
				// would bill twice. Judge JSON fidelity from the happy run,
				// which already requested --json when supported.
				jsonArgs = runArgs
				jsonRun = happyRun
			} else {
				jsonRun = runLiveDogfoodMatrixProcess(ctx.binaryPath, ctx.cliDir, jsonArgs, len(command.Path), ctx.timeout, stdinPayload)
			}
			jsonResult := liveDogfoodResult(commandName, LiveDogfoodTestJSON, jsonArgs, jsonRun, ctx.authEnvValue)
			jsonResult.FixtureSource = fixtureSource
			jsonResult = annotateLiveDogfoodDryRun(jsonResult, command.Help)
			if jsonRun.exitCode == 0 {
				if jsonResult.requestsDryRun {
					status, reason := liveDogfoodDryRunJSONContract(jsonRun, true)
					jsonResult.Status = status
					jsonResult.Reason = reason
				} else if !liveDogfoodJSONValid(jsonRun) {
					jsonResult.Status = LiveDogfoodStatusFail
					jsonResult.Reason = "invalid JSON"
				} else {
					jsonResult.Status = LiveDogfoodStatusPass
					jsonResult.Reason = ""
				}
			} else if successCodes[jsonRun.exitCode] {
				jsonResult.Status = LiveDogfoodStatusSkip
				jsonResult.Reason = liveDogfoodDeclaredNonzeroExitReason(jsonRun.exitCode)
				if liveDogfoodStructuredOutcome(jsonRun) {
					jsonResult.Status = LiveDogfoodStatusPass
				}
			} else if featureAbsentReason := liveDogfoodFeatureAbsentFixtureReason(jsonRun); featureAbsentReason != "" {
				jsonResult.Status = LiveDogfoodStatusSkip
				jsonResult.Reason = featureAbsentReason
			} else if liveDogfoodUnverifiedNeedsAccess(jsonRun) {
				jsonResult.Status = LiveDogfoodStatusUnverified
				jsonResult.Reason = reasonUnverifiedNeedsAccess
			} else if liveDogfoodUnavailableForRunner(jsonRun) {
				jsonResult.Status = LiveDogfoodStatusSkip
				jsonResult.Reason = reasonUnavailableRunnerCredentials
			} else if requiredParamReason := liveDogfoodRequiredParamFixtureReason(jsonRun); requiredParamReason != "" {
				jsonResult.Status = LiveDogfoodStatusSkip
				jsonResult.Reason = requiredParamReason
			}
			results = append(results, jsonResult)
		} else {
			results = append(results, skippedLiveDogfoodResult(commandName, LiveDogfoodTestJSON, "--json not supported"))
		}
	}

	takesArg := liveDogfoodCommandTakesArg(command.Help)
	if takesArg && annotationIsTrueValue(command.Annotations[noErrorPathProbeAnnotation]) {
		results = append(results, skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, reasonNoErrorPathProbeAnnotation))
	} else if takesArg {
		if mutating {
			// Mutating commands cannot run the error_path probe safely: the
			// __printing_press_invalid__ sentinel is sent as a real argument
			// and many APIs accept arbitrary string fields (tag names, labels,
			// notes), turning the probe into a real create/update/delete with
			// no rollback. --dry-run injection is the happy_path-only safety
			// net; for the error_path we skip outright, mirroring how
			// error_path_real already skips below.
			results = append(results, skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, reasonMutatingErrorPath))
		} else {
			flagNames := extractFlagNames(command.Help)
			hasQueryFlag := slices.Contains(flagNames, "query")
			isSearch := commandSupportsSearch(command.Help)
			suppliedJSON := slices.Contains(flagNames, "json")

			var errorArgs []string
			if isSearch {
				errorArgs = append([]string{}, command.Path...)
				if hasQueryFlag {
					errorArgs = append(errorArgs, "--query", "__printing_press_invalid__")
				} else {
					errorArgs = append(errorArgs, "__printing_press_invalid__")
				}
				if suppliedJSON {
					errorArgs = appendJSONArg(errorArgs)
				}
			} else {
				errorArgs = append(append([]string{}, command.Path...), "__printing_press_invalid__")
			}

			errorRun := runLiveDogfoodMatrixProcess(ctx.binaryPath, ctx.cliDir, errorArgs, len(command.Path), ctx.timeout, nil)
			errorResult := applyLiveDogfoodErrorPathVerdict(
				liveDogfoodResult(commandName, LiveDogfoodTestError, errorArgs, errorRun, ctx.authEnvValue),
				errorRun,
				isSearch,
				suppliedJSON,
			)
			results = append(results, errorResult)
		}
	} else {
		results = append(results, skippedLiveDogfoodResult(commandName, LiveDogfoodTestError, "no positional argument"))
	}

	if useDryRun {
		if resolveSkipped {
			results = append(results, skippedLiveDogfoodResult(commandName, LiveDogfoodTestErrorReal, resolveReason))
		} else {
			results = append(results, skippedLiveDogfoodResult(commandName, LiveDogfoodTestErrorReal, reasonMutatingDryRunOnly))
		}
	}

	appendDryRunJSON(happyArgs, true, stdinPayload, "")
	return results
}

// commandSupportsSearch reports whether a command behaves like a search:
// either it ships a --query flag, or its Usage suffix carries a <query>
// positional placeholder. Search-shape commands canonically return exit 0
// with empty (or fallback) results on no-match, so error_path treats them
// differently from mutating writes.
//
// Flag detection is scoped to the Flags: section so cross-references in
// Examples or Long descriptions (e.g., "see widgets list --query=foo") do
// not contaminate the heuristic.
func commandSupportsSearch(help string) bool {
	if slices.Contains(extractFlagNames(extractFlagsSection(help)), "query") {
		return true
	}
	return slices.Contains(extractPositionalPlaceholders(liveDogfoodUsageSuffix(help)), "query")
}

// liveDogfoodCommandStdinOnly reports body commands with no command-local
// request input besides --stdin. Inherited global flags are runner controls,
// not request inputs, so they do not prevent the honest no-fixture skip.
func liveDogfoodCommandStdinOnly(command liveDogfoodCommand) bool {
	flags := extractCommandFlagsSection(command.Help)
	if !slices.Contains(extractFlagNames(flags), "stdin") ||
		liveDogfoodCommandTakesArg(command.Help) {
		return false
	}
	allowed := map[string]bool{
		"all": true, "content-type": true, "dry-run": true, "file": true,
		"json": true, "stdin": true,
	}
	for _, name := range extractFlagNames(flags) {
		if !allowed[name] {
			return false
		}
	}
	return true
}

// extractCommandFlagsSection returns only the command-local Cobra "Flags:"
// block. "Global Flags:" contains process controls such as --config and
// --timeout, which are not request inputs for stdin-only classification.
func extractCommandFlagsSection(help string) string {
	lines := strings.Split(help, "\n")
	var out []string
	inFlags := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "Flags:" {
			inFlags = true
			continue
		}
		if trimmed == "Global Flags:" {
			inFlags = false
			continue
		}
		if inFlags {
			if trimmed == "" {
				break
			}
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// extractFlagsSection returns the body of a Cobra `--help` "Flags:" or
// "Global Flags:" block — everything from the section header through the
// next blank line. Used to scope flag-name extraction so cross-reference
// strings outside the actual flag section can't trigger false positives.
func extractFlagsSection(help string) string {
	lines := strings.Split(help, "\n")
	var out []string
	inFlags := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "Flags:" || trimmed == "Global Flags:" {
			inFlags = true
			continue
		}
		if inFlags {
			if trimmed == "" {
				inFlags = false
				continue
			}
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// runLiveDogfoodMatrixProcess runs one live-matrix subprocess from a
// throwaway working directory. Example commands write relative files
// (plans, downloads, starter configs); those must not land in the CLI
// source tree, which is what gets published. Fixture paths named in args
// that already exist under cliDir are copied in so the command still
// finds them. The scratch directory is removed before return.
func runLiveDogfoodMatrixProcess(binaryPath, cliDir string, args []string, pathLen int, timeout time.Duration, stdin []byte) liveDogfoodRun {
	scratch, err := os.MkdirTemp("", "printing-press-live-dogfood-*")
	if err != nil {
		return liveDogfoodRun{exitCode: -1, err: fmt.Errorf("create live dogfood scratch dir: %w", err), setupFailure: true}
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	if err := copyCLIDirFixtures(args, pathLen, cliDir, scratch); err != nil {
		return liveDogfoodRun{exitCode: -1, err: err, setupFailure: true}
	}
	return runLiveDogfoodProcessWithStdin(binaryPath, scratch, args, timeout, stdin)
}

// snapshotLiveDogfoodCLITree records every path under cliDir so a later diff
// can report files a subprocess left behind. The walk is bounded to cliDir.
func snapshotLiveDogfoodCLITree(cliDir string) (map[string]struct{}, error) {
	if strings.TrimSpace(cliDir) == "" {
		return nil, fmt.Errorf("CLI dir is empty")
	}
	root := filepath.Clean(cliDir)
	snap := make(map[string]struct{})
	err := filepath.WalkDir(root, func(path string, _ os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if filepath.Clean(path) == root {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		snap[rel] = struct{}{}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return snap, nil
}

func liveDogfoodNewCLIPaths(before, after map[string]struct{}) []string {
	var out []string
	for path := range after {
		if _, ok := before[path]; !ok {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

// omitUnshippableCLIPaths drops new paths the publish step already removes.
// Publish force-adds the CLI tree, so a gitignore rule does not keep a
// leftover out of the public library. Only live-check staging directories
// and compiled probe binaries are stripped before that add.
func omitUnshippableCLIPaths(cliDir string, paths []string) []string {
	if len(paths) == 0 {
		return paths
	}
	kept := make([]string, 0, len(paths))
	for _, path := range paths {
		if cliPathPublishWouldDrop(cliDir, path) {
			continue
		}
		kept = append(kept, path)
	}
	return kept
}

func cliPathPublishWouldDrop(cliDir, rel string) bool {
	rel = filepath.Clean(rel)
	if rel == "." || rel == "" || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
		return false
	}
	if slices.ContainsFunc(strings.Split(rel, string(filepath.Separator)), isLiveCheckStagingDirName) {
		return true
	}
	abs := filepath.Join(cliDir, rel)
	info, err := os.Lstat(abs)
	if err != nil || info.IsDir() {
		return false
	}
	drop, err := isStrayPackageExecutable(abs, fs.FileInfoToDirEntry(info))
	if err != nil {
		return false
	}
	return drop
}

func liveDogfoodStrayCLIFileReason(paths []string) string {
	listed := paths
	extra := ""
	if len(paths) > liveDogfoodStrayCLIFileListMax {
		listed = paths[:liveDogfoodStrayCLIFileListMax]
		extra = fmt.Sprintf(" (+%d more)", len(paths)-liveDogfoodStrayCLIFileListMax)
	}
	return reasonStrayCLIFiles + ": " + strings.Join(listed, ", ") + extra
}

func reportLiveDogfoodStrayCLIFiles(report *LiveDogfoodReport, cliDir string, before map[string]struct{}) {
	if report == nil || before == nil {
		return
	}
	after, err := snapshotLiveDogfoodCLITree(cliDir)
	if err != nil {
		return
	}
	stray := omitUnshippableCLIPaths(cliDir, liveDogfoodNewCLIPaths(before, after))
	if len(stray) == 0 {
		return
	}
	report.Tests = append(report.Tests, failedLiveDogfoodResult(
		"live-dogfood",
		LiveDogfoodTestHappy,
		nil,
		liveDogfoodStrayCLIFileReason(stray),
	))
}

func runLiveDogfoodProcess(binaryPath, cliDir string, args []string, timeout time.Duration) liveDogfoodRun {
	return runLiveDogfoodProcessWithStdin(binaryPath, cliDir, args, timeout, nil)
}

func runLiveDogfoodProcessWithStdin(binaryPath, cliDir string, args []string, timeout time.Duration, stdin []byte) liveDogfoodRun {
	deadline := time.Now().Add(timeout)
	run := runLiveDogfoodProcessOnceWithStdin(binaryPath, cliDir, args, timeout, stdin)
	if !liveDogfoodRetryableAuth401(run) || time.Until(deadline) <= liveDogfoodAuthRetryDelay {
		return run
	}
	time.Sleep(liveDogfoodAuthRetryDelay)
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return run
	}
	return runLiveDogfoodProcessOnceWithStdin(binaryPath, cliDir, args, remaining, stdin)
}

func runLiveDogfoodProcessOnceWithStdin(binaryPath, cliDir string, args []string, timeout time.Duration, stdin []byte) liveDogfoodRun {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, binaryPath, args...)
	cmd.Dir = cliDir
	applyDefaultSubprocessEnv(cmd)
	// Strip PRINTING_PRESS_VERIFY{,_LIVE_HTTP} from the subprocess env so an
	// operator who inherited them from a parent shell, CI runner, or
	// container image cannot silently noop the destructive live path.
	// The transport-layer short-circuit is for verify mock-mode only.
	cmd.Env = filterVerifyEnv(cmd.Env)
	cmd.Env = append(cmd.Env, dogfoodEnvVar+"=1")
	stdoutSample := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	stdoutCap := &limitedWriter{w: stdoutSample, remaining: liveDogfoodMaxOutputBytes}
	stderrCap := &limitedWriter{w: stderr, remaining: MaxErrorOutputBytes}
	jsonRequested := liveDogfoodJSONRequested(args)
	var rawStdout *os.File
	if jsonRequested {
		var err error
		rawStdout, err = os.CreateTemp("", "printing-press-live-dogfood-stdout-*")
		if err != nil {
			return liveDogfoodRun{exitCode: -1, err: fmt.Errorf("create raw stdout capture: %w", err)}
		}
		cmd.Stdout = io.MultiWriter(rawStdout, stdoutCap)
	} else {
		cmd.Stdout = stdoutCap
	}
	cmd.Stderr = stderrCap
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}

	err := cmd.Run()
	rawJSONValid := false
	rawStructuredOutcome := false
	if rawStdout != nil {
		rawPath := rawStdout.Name()
		closeErr := rawStdout.Close()
		if err == nil {
			err = closeErr
		}
		rawJSONValid, rawStructuredOutcome = inspectLiveDogfoodJSONFile(rawPath)
		_ = os.Remove(rawPath)
	}
	result := liveDogfoodRun{
		stdout:                  stdoutSample.String(),
		stderr:                  stderr.String(),
		stdoutTruncated:         stdoutCap.truncated,
		stdoutJSONValid:         rawJSONValid,
		stdoutJSONCheck:         jsonRequested,
		stdoutStructuredOutcome: rawStructuredOutcome,
		exitCode:                0,
		err:                     err,
	}
	if ctx.Err() == context.DeadlineExceeded {
		result.exitCode = -1
		result.err = fmt.Errorf("timed out after %s", timeout)
		return result
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			result.exitCode = exitErr.ExitCode()
		} else {
			result.exitCode = -1
		}
	}
	return result
}

func liveDogfoodRetryableAuth401(run liveDogfoodRun) bool {
	if run.exitCode == 0 {
		return false
	}
	return liveDogfoodAuth401(run)
}

func liveDogfoodJSONRequested(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--json" || strings.HasPrefix(arg, "--json=") {
			return true
		}
	}
	return false
}

func liveDogfoodJSONValid(run liveDogfoodRun) bool {
	if run.stdoutJSONCheck {
		return run.stdoutJSONValid
	}
	return validLiveDogfoodJSONOutput(run.stdout)
}

func liveDogfoodResult(command string, kind LiveDogfoodTestKind, args []string, run liveDogfoodRun, authEnvValue string) LiveDogfoodTestResult {
	result := LiveDogfoodTestResult{
		Command:      command,
		Kind:         kind,
		Args:         append([]string{}, args...),
		Status:       LiveDogfoodStatusFail,
		ExitCode:     run.exitCode,
		OutputSample: sampleLiveDogfoodOutput(authEnvValue, run.stdout, run.stderr),
	}
	if run.exitCode != 0 {
		result.Reason = fmt.Sprintf("exit %d", run.exitCode)
	}
	if run.err != nil && result.Reason == "" {
		result.Reason = run.err.Error()
	}
	if run.setupFailure && run.err != nil {
		result.Reason = run.err.Error()
	}
	return result
}

// preserveLiveDogfoodSetupFailure keeps a scratch-directory or fixture-copy
// error from being reclassified. The command never started, so a non-zero
// exit is not evidence that an error-path probe worked or that --dry-run
// declined to short-circuit.
func preserveLiveDogfoodSetupFailure(result *LiveDogfoodTestResult, run liveDogfoodRun) bool {
	if !run.setupFailure {
		return false
	}
	result.Status = LiveDogfoodStatusFail
	if run.err != nil {
		result.Reason = run.err.Error()
	}
	return true
}

func applyLiveDogfoodErrorPathVerdict(result LiveDogfoodTestResult, run liveDogfoodRun, isSearch, suppliedJSON bool) LiveDogfoodTestResult {
	if preserveLiveDogfoodSetupFailure(&result, run) {
		return result
	}
	if isSearch {
		// Real-world feed/content APIs return recent items as a fallback
		// for unmatched queries, so non-empty results under exit 0 are
		// not a failure signal. The only fail mode is invalid JSON when
		// the caller asked for --json.
		switch {
		case run.exitCode != 0:
			result.Status = LiveDogfoodStatusPass
			result.Reason = ""
		case suppliedJSON && !liveDogfoodJSONValid(run):
			result.Status = LiveDogfoodStatusFail
			result.Reason = "invalid JSON under --json"
		default:
			result.Status = LiveDogfoodStatusPass
			result.Reason = ""
		}
		return result
	}
	if run.exitCode != 0 {
		result.Status = LiveDogfoodStatusPass
		result.Reason = ""
		return result
	}
	result.Status = LiveDogfoodStatusFail
	result.Reason = "expected non-zero exit for invalid argument"
	return result
}

func applyLiveDogfoodDryRunJSONVerdict(result LiveDogfoodTestResult, run liveDogfoodRun, requireHonour bool) LiveDogfoodTestResult {
	if preserveLiveDogfoodSetupFailure(&result, run) {
		return result
	}
	status, reason := liveDogfoodDryRunJSONContract(run, requireHonour)
	result.Status = status
	result.Reason = reason
	return result
}

func sampleLiveDogfoodOutput(authEnvValue string, parts ...string) string {
	combined := boundedLiveDogfoodOutput(parts...)
	redacted := artifacts.RedactLiveOutputSecrets([]byte(combined), authEnvValue)
	if bytes.Equal(redacted, []byte(combined)) {
		return sampleOutputParts(parts...)
	}
	redactedParts := make([]string, len(parts))
	for i, part := range parts {
		redactedParts[i] = string(artifacts.RedactLiveOutputSecrets([]byte(part), authEnvValue))
	}
	if bytes.Equal(redacted, []byte(boundedLiveDogfoodOutput(redactedParts...))) {
		return sampleOutputParts(redactedParts...)
	}
	return sampleOutput(string(redacted))
}

func boundedLiveDogfoodOutput(parts ...string) string {
	remaining := outputSampleMaxBytes + sampleRedactionLookaheadBytes
	var combined strings.Builder
	combined.Grow(remaining)
	for _, part := range parts {
		if remaining == 0 {
			break
		}
		if len(part) > remaining {
			combined.WriteString(truncateUTF8(part, remaining))
			break
		}
		combined.WriteString(part)
		remaining -= len(part)
	}
	return combined.String()
}

func failedLiveDogfoodResult(command string, kind LiveDogfoodTestKind, args []string, reason string) LiveDogfoodTestResult {
	return LiveDogfoodTestResult{
		Command: command,
		Kind:    kind,
		Args:    append([]string{}, args...),
		Status:  LiveDogfoodStatusFail,
		Reason:  reason,
	}
}

func skippedLiveDogfoodResult(command string, kind LiveDogfoodTestKind, reason string) LiveDogfoodTestResult {
	return LiveDogfoodTestResult{
		Command: command,
		Kind:    kind,
		Status:  LiveDogfoodStatusSkip,
		Reason:  reason,
	}
}

func skippedLiveDogfoodCommandResults(command, reason string) []LiveDogfoodTestResult {
	return []LiveDogfoodTestResult{
		skippedLiveDogfoodResult(command, LiveDogfoodTestHelp, reason),
		skippedLiveDogfoodResult(command, LiveDogfoodTestHappy, reason),
		skippedLiveDogfoodResult(command, LiveDogfoodTestJSON, reason),
		skippedLiveDogfoodResult(command, LiveDogfoodTestDryRunJSON, reason),
		skippedLiveDogfoodResult(command, LiveDogfoodTestError, reason),
	}
}

const (
	endpointAnnotation         = "pp:endpoint"
	endpointMethodAnnotation   = "pp:method"
	endpointPathAnnotation     = "pp:path"
	mcpReadOnlyAnnotation      = "mcp:read-only"
	mcpLocalWriteAnnotation    = "mcp:local-write"
	destructiveAuthAnnotation  = "pp:destructive-auth"
	noErrorPathProbeAnnotation = "pp:no-error-path-probe"
	requiresTierAnnotation     = "pp:requires-tier"
	interactiveAnnotation      = "pp:interactive"
	// Paid generations and local writes deliver value only as a side effect,
	// so dry-run alone leaves them as hollow coverage forever; this lets the
	// operator approve one real run (together with --allow-destructive).
	liveHappyPathAnnotation = "pp:live-happy-path"
	// A mutating command whose default run only previews (it writes only
	// behind a confirm flag) declares this so its happy path runs for real,
	// without --dry-run and without the matrix-wide --allow-destructive.
	previewHappyPathAnnotation = "pp:preview-happy-path"
	liveDogfoodMaxOutputBytes  = 10 << 20
)

const reasonPreviewHappyConfirmFlag = "preview happy path must not pass a confirm flag"

// liveDogfoodConfirmFlags are the flags that turn a preview-by-default
// command into a real write. A preview happy path carrying one of them
// would write without operator approval.
var liveDogfoodConfirmFlags = map[string]bool{
	"yes": true, "y": true, "confirm": true, "force": true,
	"execute": true, "apply": true, "send": true, "launch": true,
}

// liveDogfoodConfirmFlag returns the first argument that enables a confirm
// flag, or "". An explicit false value (`--yes=false`, `-y=false`) does not
// confirm. Single-dash tokens follow pflag shorthand clustering, so `-vy`
// and `-yy` both enable `-y`, while `-qy` with a value-taking `-q` only sets
// `-q` to "y".
func liveDogfoodConfirmFlag(args []string, shorthands map[byte]bool) string {
	for _, arg := range args {
		if arg == "--" {
			return ""
		}
		if !isLiveDogfoodFlagToken(arg) {
			continue
		}
		if long, ok := strings.CutPrefix(arg, "--"); ok {
			name, value, hasValue := strings.Cut(long, "=")
			if liveDogfoodConfirmFlags[strings.ToLower(name)] && (!hasValue || !liveDogfoodFalseFlagValue(value)) {
				return arg
			}
			continue
		}
		if liveDogfoodShorthandClusterConfirms(strings.TrimPrefix(arg, "-"), shorthands) {
			return arg
		}
	}
	return ""
}

// liveDogfoodShorthandClusterConfirms reads a shorthand cluster the way pflag
// does: `-abc` sets each letter, `-ab=v` gives the value to the letter right
// before `=`, and a value-taking letter takes the rest of the token as its
// value. Letters missing from help are treated as boolean, which keeps
// scanning and errs toward refusing.
func liveDogfoodShorthandClusterConfirms(cluster string, shorthands map[byte]bool) bool {
	for i := 0; i < len(cluster); i++ {
		c := cluster[i]
		if c == '=' {
			return false
		}
		if !liveDogfoodConfirmFlags[strings.ToLower(string(c))] {
			if shorthands[c] {
				return false
			}
			continue
		}
		if i+1 < len(cluster) && cluster[i+1] == '=' && liveDogfoodFalseFlagValue(cluster[i+2:]) {
			return false
		}
		return true
	}
	return false
}

func liveDogfoodFalseFlagValue(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "false", "0", "no":
		return true
	default:
		return false
	}
}

var liveDogfoodRequiredParamFixturePhrases = []string{
	"missing parameter",
	"missing param",
	"required parameter",
	"required param",
	"must provide parameter",
	"must provide param",
	"please provide email",
}

// destructiveAuthTerms are case-insensitive command or endpoint tokens
// classifying a command as destructive-at-auth.
var destructiveAuthTerms = map[string]bool{
	"refresh":    true,
	"rotate":     true,
	"revoke":     true,
	"regenerate": true,
	"reset":      true,
	"cycle":      true,
}

var destructiveAuthResources = map[string]bool{
	"api-keys": true,
	"api_keys": true,
	"sessions": true,
	"tokens":   true,
}

type destructiveAuthScope string

const (
	destructiveAuthScopeAuth              destructiveAuthScope = "auth"
	destructiveAuthScopeOAuth             destructiveAuthScope = "oauth"
	destructiveAuthScopeAPIKeys           destructiveAuthScope = "api-keys"
	destructiveAuthScopeAPIKeysUnderscore destructiveAuthScope = "api_keys"
	destructiveAuthScopeSessions          destructiveAuthScope = "sessions"
	destructiveAuthScopeTokens            destructiveAuthScope = "tokens"
)

var destructiveAuthScopes = map[destructiveAuthScope]bool{
	destructiveAuthScopeAuth:              true,
	destructiveAuthScopeOAuth:             true,
	destructiveAuthScopeAPIKeys:           true,
	destructiveAuthScopeAPIKeysUnderscore: true,
	destructiveAuthScopeSessions:          true,
	destructiveAuthScopeTokens:            true,
}

// isDestructiveAtAuth reports whether a command can invalidate the bearer
// the live-dogfood runner is using. Reads pp:endpoint
// (authoritative for endpoint-mirror commands) and falls back to
// path-segment matching across the command path for novel commands.
// Auth-scoped destructive endpoint names take precedence over inferred
// read-only metadata; ordinary read endpoints named refresh remain probeable.
func isDestructiveAtAuth(annotations map[string]string, commandPath []string) bool {
	if v, ok := annotations[destructiveAuthAnnotation]; ok {
		return annotationIsTrueValue(v)
	}
	if endpoint := annotations[endpointAnnotation]; endpoint != "" {
		readOnly := annotationIsTrueValue(annotations[mcpReadOnlyAnnotation])
		if containsDestructiveAuthTerm(endpoint) &&
			(!readOnly || endpointTargetsAuthScope(endpoint, annotations[endpointPathAnnotation])) {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(annotations[endpointMethodAnnotation]), "DELETE") &&
			endpointTargetsAuthResource(endpoint, annotations[endpointPathAnnotation]) {
			return true
		}
		return false
	}
	if annotationIsTrueValue(annotations[mcpReadOnlyAnnotation]) {
		return false
	}
	return slices.ContainsFunc(commandPath, containsDestructiveAuthTerm)
}

func containsDestructiveAuthTerm(s string) bool {
	return slices.ContainsFunc(commandNameTokens(s), func(token string) bool {
		return destructiveAuthTerms[token]
	})
}

func endpointTargetsAuthResource(endpoint, path string) bool {
	for _, segment := range splitPath(path) {
		segment = strings.ToLower(strings.Trim(segment, "{}:"))
		if destructiveAuthResources[segment] {
			return true
		}
	}
	return slices.ContainsFunc(strings.Split(strings.ToLower(endpoint), "."), func(segment string) bool {
		return destructiveAuthResources[segment]
	})
}

func endpointTargetsAuthScope(endpoint, path string) bool {
	if slices.ContainsFunc(splitPath(path), func(segment string) bool {
		segment = strings.ToLower(strings.Trim(segment, "{}:"))
		return destructiveAuthScopes[destructiveAuthScope(segment)]
	}) {
		return true
	}
	return slices.ContainsFunc(strings.Split(strings.ToLower(endpoint), "."), func(segment string) bool {
		return destructiveAuthScopes[destructiveAuthScope(strings.Trim(segment, "{}:"))]
	})
}

// File-shaped positional placeholders are classified before positional ID
// resolution so missing local files are reported as harness skips.
func happyPathFileFixtureSkipForCommand(command liveDogfoodCommand, args []string, cliDir string) string {
	start := min(len(command.Path), len(args))
	placeholders := extractPositionalPlaceholders(liveDogfoodUsageSuffix(command.Help))
	valueFlags := liveDogfoodFlagValueNames(command.Help)
	for i := 0; i < len(args); i++ {
		if i < start {
			continue
		}
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			continue
		}
		name := strings.TrimPrefix(a, "--")
		var value string
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			value = name[eq+1:]
			name = name[:eq]
		} else if i+1 < len(args) && !isLiveDogfoodFlagToken(args[i+1]) &&
			(liveDogfoodFlagSuggestsFile(name, command.Help, valueFlags) ||
				liveDogfoodFlagHasSeparateValueWithTypes(args, start, i, len(placeholders), valueFlags)) {
			value = args[i+1]
			i++
		}
		if !liveDogfoodFlagSuggestsFile(name, command.Help, valueFlags) {
			continue
		}
		if value == "" || strings.Contains(value, "://") {
			continue
		}
		if fileExistsRelativeTo(value, cliDir) {
			continue
		}
		return fmt.Sprintf("%s: --%s %s", reasonFileFixtureRequired, name, value)
	}

	if len(placeholders) == 0 {
		return ""
	}
	positional := 0
	afterTerminator := false
	for i := start; i < len(args) && positional < len(placeholders); i++ {
		arg := args[i]
		if arg == "--" {
			afterTerminator = true
			continue
		}
		if !afterTerminator && isLiveDogfoodFlagToken(arg) {
			if !strings.Contains(arg, "=") && liveDogfoodFlagHasSeparateValueWithTypes(args, start, i, len(placeholders), valueFlags) {
				i++
			}
			continue
		}
		name := placeholders[positional]
		positional++
		if !positionalFileFixtureValue(name, arg) || strings.Contains(arg, "://") {
			continue
		}
		if fileExistsRelativeTo(arg, cliDir) {
			continue
		}
		return fmt.Sprintf("%s: <%s> %s", reasonFileFixtureRequired, name, arg)
	}
	return ""
}

func positionalFileFixtureValue(name, value string) bool {
	var normalized strings.Builder
	runes := []rune(strings.TrimSpace(name))
	for i, r := range runes {
		if unicode.IsUpper(r) && i > 0 {
			previous := runes[i-1]
			nextIsLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(previous) || unicode.IsDigit(previous) || (unicode.IsUpper(previous) && nextIsLower) {
				normalized.WriteByte('-')
			}
		}
		normalized.WriteRune(unicode.ToLower(r))
	}
	name = strings.ReplaceAll(strings.ReplaceAll(normalized.String(), "_", "-"), " ", "-")
	parts := strings.FieldsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	if slices.Contains(parts, "id") || slices.Contains(parts, "ids") || strings.HasSuffix(name, "id") || strings.HasSuffix(name, "ids") {
		return false
	}
	for _, marker := range []string{"file", "path", "csv", "tsv", "pdf", "docx", "xls", "xlsx", "json", "yaml", "yml", "xml", "document"} {
		fileMarker := marker == "file" && strings.HasSuffix(name, "file") && !strings.HasSuffix(name, "profile")
		if slices.Contains(parts, marker) || strings.HasSuffix(name, "-"+marker) || fileMarker {
			if marker == "json" || marker == "yaml" || marker == "yml" || marker == "xml" {
				return strings.EqualFold(filepath.Ext(filepath.Base(value)), "."+marker)
			}
			if marker == "path" || marker == "document" {
				return filepath.Ext(filepath.Base(value)) != ""
			}
			return true
		}
	}
	return false
}

func flagNameSuggestsFile(name string) bool {
	n := strings.ToLower(name)
	if n == "file" || n == "csv" {
		return true
	}
	// Anchor on a separator so `--profile` (contains "file") and similar
	// non-file flags don't trigger spurious skips. Common shapes covered:
	// `--input-file`, `--output_file`, `--import-csv`, `--config-csv`.
	return strings.HasSuffix(n, "-file") || strings.HasSuffix(n, "_file") ||
		strings.HasSuffix(n, "-csv") || strings.HasSuffix(n, "_csv")
}

func liveDogfoodFlagSuggestsFile(name, help string, valueFlags map[string]struct{}) bool {
	if !flagNameSuggestsFile(name) {
		return false
	}
	if _, ok := valueFlags[strings.ToLower(name)]; ok {
		return true
	}
	return strings.TrimSpace(help) == ""
}

func fileExistsRelativeTo(p, cliDir string) bool {
	if p == "" {
		return false
	}
	if filepath.IsAbs(p) {
		_, err := os.Stat(p)
		return err == nil
	}
	candidates := []string{p}
	if cliDir != "" {
		candidates = append(candidates, filepath.Join(cliDir, p))
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return true
		}
	}
	return false
}

func liveDogfoodHappyArgs(command liveDogfoodCommand) ([]string, bool) {
	args, ok, _ := liveDogfoodHappyArgsParsed(command)
	return args, ok
}

func liveDogfoodAppendStdinArg(args []string) []string {
	if slices.ContainsFunc(args, func(arg string) bool {
		return arg == "--stdin" || strings.HasPrefix(arg, "--stdin=")
	}) {
		return args
	}
	return append(append([]string{}, args...), "--stdin")
}

func liveDogfoodHappyArgsParsed(command liveDogfoodCommand) ([]string, bool, happyArgs) {
	// pp:happy-args supplies real happy-path args, overlaying the Example-derived
	// placeholders (e.g. "--ids example-value") that strict upstream validators
	// reject with HTTP 400. Same `;`-separated `--flag=value` / `<name>=value`
	// grammar the runtime layer uses (parseHappyArgsAnnotation), so a single
	// annotation drives both surfaces.
	if raw := strings.TrimSpace(command.Annotations[happyArgsAnnotation]); raw != "" {
		parsed := parseHappyArgsAnnotation(raw)
		args, hasExample := liveDogfoodExampleArgs(command)
		if !hasExample {
			args = append([]string{}, command.Path...)
		}
		args = overlayLiveDogfoodHappyArgs(args, command, parsed)
		args = normalizeLiveDogfoodNegativeNumericArgs(args, command.Path,
			len(extractPositionalPlaceholders(liveDogfoodUsageSuffix(command.Help))), liveDogfoodFlagValueNames(command.Help))
		return args, len(args) > len(command.Path) || hasExample, parsed
	}
	args, ok := liveDogfoodExampleArgs(command)
	return normalizeLiveDogfoodNegativeNumericArgs(args, command.Path,
		len(extractPositionalPlaceholders(liveDogfoodUsageSuffix(command.Help))), liveDogfoodFlagValueNames(command.Help)), ok, happyArgs{}
}

func liveDogfoodExampleArgs(command liveDogfoodCommand) ([]string, bool) {
	examples := extractExamplesSection(command.Help)
	// Split the example section into logical commands: backslash-newline
	// continuations fold into the command they belong to; any other line
	// boundary starts a new candidate. Generated examples use
	// backslash-newline continuations, so a per-line parse of the first
	// continuation line yields a stray "\" token as a positional and drops
	// the real example flags (e.g. teach-pattern --query-template). Parsing
	// the whole block as one command is wrong the other way: shellargs
	// treats a bare newline as whitespace, so a target-first example
	// swallows every later example's tokens into its argument list.
	var blocks []string
	var cur strings.Builder
	for line := range strings.SplitSeq(examples, "\n") {
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "$"))
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		cur.WriteString(t)
		if strings.HasSuffix(t, "\\") {
			cur.WriteString("\n") // backslash continuation: newline folds like the real help text
			continue
		}
		blocks = append(blocks, cur.String()) // distinct example command boundary
		cur.Reset()
	}
	if cur.Len() > 0 {
		blocks = append(blocks, cur.String())
	}
	for _, block := range blocks {
		args, err := parseExampleArgs(block)
		if err == nil && len(args) > 0 && slices.Equal(args[:min(len(command.Path), len(args))], command.Path) {
			return args, true
		}
	}
	return nil, false
}

func overlayLiveDogfoodHappyArgs(args []string, command liveDogfoodCommand, parsed happyArgs) []string {
	out := append([]string{}, args...)
	valueFlags := liveDogfoodFlagValueNames(command.Help)
	if len(parsed.positionals) > 0 {
		out = overlayLiveDogfoodPositionals(out, command.Path, parsed.positionals,
			len(extractPositionalPlaceholders(liveDogfoodUsageSuffix(command.Help))), valueFlags)
	}
	if len(parsed.flags) > 0 {
		out = overlayLiveDogfoodFlags(out, command.Path, parsed.flags, len(extractPositionalPlaceholders(liveDogfoodUsageSuffix(command.Help))), valueFlags)
	}
	return out
}

func normalizeLiveDogfoodNegativeNumericArgs(args, commandPath []string, positionalCount int, valueFlags map[string]struct{}) []string {
	out := append([]string{}, args...)
	start := min(len(commandPath), len(out))
	for i := start; i+1 < len(out); i++ {
		if out[i] == "--" {
			break
		}
		if !isLiveDogfoodFlagToken(out[i]) || strings.Contains(out[i], "=") ||
			!isNegativeNumericArg(out[i+1]) || !liveDogfoodFlagHasSeparateValueWithTypes(out, start, i, positionalCount, valueFlags) {
			continue
		}
		out[i] += "=" + out[i+1]
		out = append(out[:i+1], out[i+2:]...)
	}
	return out
}

func protectLiveDogfoodNegativeNumericPositionals(args, commandPath []string, positionalCount int, valueFlags, flagNames map[string]struct{}) []string {
	if positionalCount == 0 {
		return args
	}
	start := min(len(commandPath), len(args))
	var flags []string
	var positionals []string
	hasNegativePositional := false
	hasTerminator := false
	for i := start; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			hasTerminator = true
			continue
		}
		if !hasTerminator && isLiveDogfoodFlagToken(arg) {
			if !strings.Contains(arg, "=") && i+1 < len(args) && !isLiveDogfoodFlagToken(args[i+1]) {
				if liveDogfoodFlagHasTypedValue(args, i, valueFlags) {
					flags = append(flags, arg, args[i+1])
					i++
					continue
				}
				if !isNegativeNumericArg(args[i+1]) {
					flagName := strings.ToLower(strings.TrimPrefix(arg, "--"))
					if _, known := flagNames[flagName]; !known {
						return args
					}
				}
			}
			flags = append(flags, arg)
			continue
		}
		positionals = append(positionals, arg)
		if isNegativeNumericArg(arg) {
			hasNegativePositional = true
		}
	}
	if !hasNegativePositional {
		return args
	}

	out := append([]string{}, args[:start]...)
	out = append(out, flags...)
	out = append(out, "--")
	out = append(out, positionals...)
	return out
}

func overlayLiveDogfoodPositionals(args, commandPath, positionals []string, positionalCount int, valueFlags map[string]struct{}) []string {
	if len(positionals) == 0 {
		return args
	}
	out := append([]string{}, args...)
	start := min(len(commandPath), len(out))
	var positionalIndexes []int
	insertAt := len(out)
	for i := start; i < len(out); i++ {
		arg := out[i]
		if isLiveDogfoodFlagToken(arg) {
			if insertAt == len(out) {
				insertAt = i
			}
			if !strings.Contains(arg, "=") && i+1 < len(out) &&
				(liveDogfoodFlagHasSeparateValueWithTypes(out, start, i, positionalCount, valueFlags) ||
					(!isLiveDogfoodFlagToken(out[i+1]) && !isNegativeNumericArg(out[i+1]))) {
				i++
			}
			continue
		}
		positionalIndexes = append(positionalIndexes, i)
	}
	for i, value := range positionals {
		if i < len(positionalIndexes) {
			out[positionalIndexes[i]] = value
			continue
		}
		out = append(out[:insertAt], append([]string{value}, out[insertAt:]...)...)
		insertAt++
	}
	return out
}

func overlayLiveDogfoodFlags(args, commandPath, flags []string, positionalCount int, valueFlags map[string]struct{}) []string {
	out := append([]string{}, args...)
	for i := 0; i+1 < len(flags); i += 2 {
		flag := flags[i]
		value := flags[i+1]
		replaced := false
		start := min(len(commandPath), len(out))
		for j := start; j < len(out); j++ {
			arg := out[j]
			if strings.HasPrefix(arg, flag+"=") {
				out[j] = flag + "=" + value
				replaced = true
				break
			}
			if arg != flag {
				continue
			}
			if isNegativeNumericArg(value) {
				separate := liveDogfoodFlagHasSeparateValueWithTypes(out, start, j, positionalCount, valueFlags)
				out[j] = flag + "=" + value
				if separate {
					out = append(out[:j+1], out[j+2:]...)
				}
			} else if liveDogfoodFlagHasSeparateValueWithTypes(out, start, j, positionalCount, valueFlags) {
				out[j+1] = value
			} else if !liveDogfoodFlagTakesTypedValue(flag, valueFlags) && liveDogfoodBoolAnnotationValue(value) {
				// No value slot. A separate "true" would be a positional, and
				// dropping an optional positional makes the resolver treat it
				// as the placeholder it just removed.
				out[j] = liveDogfoodBooleanFlagArg(flag, value)
			} else {
				out = append(out[:j+1], append([]string{value}, out[j+1:]...)...)
			}
			replaced = true
			break
		}
		if !replaced {
			if isNegativeNumericArg(value) {
				out = append(out, flag+"="+value)
			} else if !liveDogfoodFlagTakesTypedValue(flag, valueFlags) && liveDogfoodBoolAnnotationValue(value) {
				out = append(out, liveDogfoodBooleanFlagArg(flag, value))
			} else {
				out = append(out, flag, value)
			}
		}
	}
	return out
}

func liveDogfoodBooleanFlagArg(flag, value string) string {
	if liveDogfoodBoolAnnotationTrue(value) {
		return flag
	}
	return flag + "=" + value
}

func liveDogfoodBoolAnnotationValue(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "0", "t", "f", "true", "false":
		return true
	default:
		return false
	}
}

func liveDogfoodBoolAnnotationTrue(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "t", "true":
		return true
	default:
		return false
	}
}

func isLiveDogfoodFlagToken(arg string) bool {
	return strings.HasPrefix(arg, "-") && !isNegativeNumericArg(arg)
}

func liveDogfoodFlagValueNames(help string) map[string]struct{} {
	valueFlags := make(map[string]struct{})
	for line := range strings.SplitSeq(extractFlagsSection(help), "\n") {
		decl, ok := parseLiveDogfoodFlagDecl(line)
		if ok && decl.long != "" && decl.takesValue {
			valueFlags[strings.ToLower(decl.long)] = struct{}{}
		}
	}
	return valueFlags
}

// liveDogfoodFlagDecl is one Cobra help flag declaration.
type liveDogfoodFlagDecl struct {
	shorthand  byte // 0 when the flag has no shorthand
	long       string
	takesValue bool
	slice      bool
}

// parseLiveDogfoodFlagDecl reads the declaration segment of a Cobra help
// flag line: `-v, --name type`, then two or more spaces, then the usage
// text. Only a type token inside that segment counts, so a description
// that starts with a word like "String" never makes a boolean flag look
// value-taking.
func parseLiveDogfoodFlagDecl(line string) (liveDogfoodFlagDecl, bool) {
	segment := strings.TrimSpace(line)
	if gap := strings.Index(segment, "  "); gap >= 0 {
		segment = segment[:gap]
	}
	fields := strings.Fields(segment)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "-") {
		return liveDogfoodFlagDecl{}, false
	}
	var decl liveDogfoodFlagDecl
	i := 0
	if short := strings.TrimSuffix(fields[0], ","); len(short) == 2 && short[0] == '-' && short[1] != '-' {
		decl.shorthand = short[1]
		i = 1
	}
	if i < len(fields) && strings.HasPrefix(fields[i], "--") {
		name, value, hasValue := strings.Cut(strings.TrimPrefix(strings.TrimSuffix(fields[i], ","), "--"), "=")
		decl.long = name
		if hasValue {
			applyLiveDogfoodFlagType(&decl, value)
			return decl, true
		}
		i++
	}
	if decl.shorthand == 0 && decl.long == "" {
		return liveDogfoodFlagDecl{}, false
	}
	if i < len(fields) {
		applyLiveDogfoodFlagType(&decl, fields[i])
	}
	return decl, true
}

func applyLiveDogfoodFlagType(decl *liveDogfoodFlagDecl, value string) {
	decl.takesValue = isLiveDogfoodFlagValueType(value)
	decl.slice = isLiveDogfoodSliceType(value)
}

func liveDogfoodSliceFlagNames(help string) map[string]struct{} {
	names := make(map[string]struct{})
	for line := range strings.SplitSeq(extractFlagsSection(help), "\n") {
		decl, ok := parseLiveDogfoodFlagDecl(line)
		if ok && decl.long != "" && decl.slice {
			names[strings.ToLower(decl.long)] = struct{}{}
		}
	}
	return names
}

func liveDogfoodFlagNames(help string) map[string]struct{} {
	flagNames := make(map[string]struct{})
	for _, name := range extractFlagNames(help) {
		flagNames[name] = struct{}{}
	}
	return flagNames
}

func isLiveDogfoodFlagValueType(value string) bool {
	value = strings.ToLower(strings.Trim(value, ","))
	switch value {
	case "string", "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "float", "float32", "float64", "duration":
		return true
	default:
		return isLiveDogfoodSliceType(value)
	}
}

func isLiveDogfoodSliceType(value string) bool {
	value = strings.ToLower(strings.Trim(value, ","))
	switch value {
	case "stringslice", "stringarray", "strings", "ints", "uints", "bools", "floats", "durations", "ips":
		return true
	default:
		return strings.HasSuffix(value, "slice") || strings.HasSuffix(value, "array")
	}
}

func liveDogfoodFlagTakesTypedValue(flag string, valueFlags map[string]struct{}) bool {
	name, ok := strings.CutPrefix(flag, "--")
	if !ok || name == "" || strings.Contains(name, "=") {
		return false
	}
	_, takesValue := valueFlags[strings.ToLower(name)]
	return takesValue
}

func liveDogfoodFlagHasTypedValue(args []string, flagIndex int, valueFlags map[string]struct{}) bool {
	if flagIndex < 0 || flagIndex >= len(args) {
		return false
	}
	flag := strings.TrimPrefix(args[flagIndex], "--")
	if name, _, ok := strings.Cut(flag, "="); ok {
		flag = name
	}
	_, ok := valueFlags[strings.ToLower(flag)]
	return ok
}

func liveDogfoodFlagHasSeparateValueWithTypes(args []string, start, flagIndex, positionalCount int, valueFlags map[string]struct{}) bool {
	next := flagIndex + 1
	if next >= len(args) || isLiveDogfoodFlagToken(args[next]) {
		return false
	}
	flag := strings.TrimPrefix(args[flagIndex], "--")
	if name, _, ok := strings.Cut(flag, "="); ok {
		flag = name
	}
	if _, ok := valueFlags[strings.ToLower(flag)]; ok {
		return true
	}
	return liveDogfoodFlagHasSeparateValue(args, start, flagIndex, positionalCount)
}

func liveDogfoodFlagHasSeparateValue(args []string, start, flagIndex, positionalCount int) bool {
	next := flagIndex + 1
	if next >= len(args) || isLiveDogfoodFlagToken(args[next]) {
		return false
	}
	remainingPositionals := positionalCount - countNonFlagArgs(args[start:flagIndex])
	if remainingPositionals <= 0 {
		return true
	}
	return countNonFlagArgs(args[next+1:]) >= remainingPositionals
}

func countNonFlagArgs(args []string) int {
	count := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if isLiveDogfoodFlagToken(arg) {
			if !strings.Contains(arg, "=") && i+1 < len(args) && !isLiveDogfoodFlagToken(args[i+1]) {
				i++
			}
			continue
		}
		count++
	}
	return count
}

func commandSupportsJSON(help string) bool {
	return slices.Contains(extractFlagNames(help), "json")
}

func validLiveDogfoodJSONOutput(stdout string) bool {
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return false
	}
	if json.Valid([]byte(trimmed)) {
		return true
	}
	for line := range strings.SplitSeq(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !json.Valid([]byte(line)) {
			return false
		}
	}
	return true
}

func inspectLiveDogfoodJSONFile(path string) (valid, structuredOutcome bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	return validLiveDogfoodJSONData(data), liveDogfoodStructuredOutcomeData(data)
}

func validLiveDogfoodJSONReader(reader io.Reader) bool {
	data, err := io.ReadAll(reader)
	if err != nil {
		return false
	}
	return validLiveDogfoodJSONData(data)
}

func validLiveDogfoodJSONData(data []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	documents := 0
	for {
		if err := consumeLiveDogfoodJSONValue(decoder); err != nil {
			if errors.Is(err, io.EOF) {
				return documents > 0
			}
			return false
		}
		documents++

		// Multiple top-level JSON documents are valid only as JSONL. The
		// decoder accepts adjacent values, so explicitly require a newline
		// between documents rather than treating concatenated JSON as valid.
		offset := decoder.InputOffset()
		hasNextDocument := false
		hasNewline := false
		for i := int(offset); i < len(data); i++ {
			switch data[i] {
			case ' ', '\t', '\r':
				continue
			case '\n':
				hasNewline = true
			default:
				hasNextDocument = true
			}
			if hasNextDocument {
				break
			}
		}
		if hasNextDocument && !hasNewline {
			return false
		}
	}
}

func consumeLiveDogfoodJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}

	var closing json.Delim
	switch delim {
	case '{':
		closing = '}'
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			if _, ok := key.(string); !ok {
				return fmt.Errorf("JSON object key is %T", key)
			}
			if err := consumeLiveDogfoodJSONValue(decoder); err != nil {
				return err
			}
		}
	case '[':
		closing = ']'
		for decoder.More() {
			if err := consumeLiveDogfoodJSONValue(decoder); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delim)
	}

	end, err := decoder.Token()
	if err != nil {
		return err
	}
	if end != closing {
		return fmt.Errorf("expected JSON delimiter %q, got %v", closing, end)
	}
	return nil
}

func liveDogfoodUnavailableForRunner(run liveDogfoodRun) bool {
	output := strings.ToLower(run.stdout + run.stderr)
	// A non-typed process failure that happens to print 403/permission text is
	// not enough to excuse the command. The runner may skip clean output or the
	// generated auth exit code, but a crash must remain a matrix failure.
	if run.exitCode != 0 && run.exitCode != liveDogfoodAuthExitCode {
		return false
	}
	if liveDogfoodAuth401(run) {
		return true
	}
	return strings.Contains(output, "http 403") ||
		strings.Contains(output, "permission denied") ||
		strings.Contains(output, "your credentials are valid but lack access")
}

// liveDogfoodUnverifiedNeedsAccess recognizes a clean permission denial from
// the generated CLI. The typed auth exit code is the important boundary: a
// process crash that happens to print 401/403 remains a real failure, while a
// command that returned the CLI's documented auth/permission code is evidence
// that the runner lacks access to the target account or tier.
func liveDogfoodUnverifiedNeedsAccess(run liveDogfoodRun) bool {
	if run.exitCode != liveDogfoodAuthExitCode {
		return false
	}
	output := strings.ToLower(run.stdout + " " + run.stderr)
	return strings.Contains(output, "http 401") ||
		strings.Contains(output, "http 403") ||
		strings.Contains(output, "permission denied") ||
		strings.Contains(output, "forbidden")
}

func liveDogfoodRequiredParamFixtureReason(run liveDogfoodRun) string {
	if run.exitCode == 0 {
		return ""
	}
	output := strings.ToLower(run.stdout + " " + run.stderr)
	if !strings.Contains(output, "http 400") && !strings.Contains(output, "http 422") {
		return ""
	}
	if containsAnyOf(output, liveDogfoodRequiredParamFixturePhrases) {
		return reasonRequiredParamFixture
	}
	return ""
}

func liveDogfoodFeatureAbsentFixtureReason(run liveDogfoodRun) string {
	if run.exitCode == 0 {
		return ""
	}
	output := strings.ToLower(run.stdout + " " + run.stderr)
	if !strings.Contains(output, "http 404") && !strings.Contains(output, "http 403") {
		return ""
	}
	featureAbsentPhrases := []string{
		"feature not enabled",
		" are not enabled for this ",
		" is not enabled for this ",
		"upgrade your plan",
		"requires a paid plan",
		"plan does not include",
		"plan doesn't include",
		"account does not have access to this feature",
	}
	if containsAnyOf(output, featureAbsentPhrases) {
		return reasonFeatureAbsentFixture
	}
	return ""
}

func resolveLiveDogfoodAuthTier(flagValue string) string {
	if tier := strings.TrimSpace(flagValue); tier != "" {
		return tier
	}
	return strings.TrimSpace(os.Getenv(liveDogfoodAuthTierEnvVar))
}

func liveDogfoodRequiresTierSkipReason(annotations map[string]string, activeTier string) string {
	requiredTier := strings.TrimSpace(annotations[requiresTierAnnotation])
	if requiredTier == "" {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(activeTier), requiredTier) {
		return ""
	}
	return fmt.Sprintf("blocked-fixture: requires auth tier %q", requiredTier)
}

// liveDogfoodAuthExitCode is the typed exit code a printed CLI returns from
// authErr, so it is authoritative about the failure class regardless of how the
// vendor worded the 401 body.
const liveDogfoodAuthExitCode = 4

func liveDogfoodAuth401(run liveDogfoodRun) bool {
	output := strings.ToLower(run.stdout + run.stderr)
	if run.exitCode == liveDogfoodAuthExitCode && strings.Contains(output, "http 401") {
		return true
	}
	return liveDogfoodAuth401Output(output)
}

func liveDogfoodAuth401Output(output string) bool {
	if !strings.Contains(output, "http 401") {
		return false
	}
	return containsAnyOf(output, liveDogfoodAuth401Phrases)
}

// Vendor 401 bodies are unstandardized; each entry is a lowercase substring
// observed in a real provider's unauthenticated response.
var liveDogfoodAuth401Phrases = []string{
	"couldn't authenticate",
	"could not authenticate",
	"login required",
	"request is missing required authentication credential",
	"not authenticated",
	"invalid access token",
	"invalid token",
	"expired token",
	"token expired",
	"unauthorized",
}

func commandSupportsDryRun(help string) bool {
	return slices.Contains(extractFlagNames(help), "dry-run")
}

func probeLiveDogfoodDryRunJSON(command liveDogfoodCommand, ctx resolveCtx, mutation commandMutationClassification, happyArgs []string, stdinPayload []byte, argsOK bool, skipReason string) *LiveDogfoodTestResult {
	if !commandSupportsDryRun(command.Help) {
		return nil
	}
	commandName := strings.Join(command.Path, " ")
	if mutation.mutating && !ctx.allowDestructive {
		result := skippedLiveDogfoodResult(commandName, LiveDogfoodTestDryRunJSON, reasonMutatingRequiresAllowDestructive)
		return &result
	}
	if skipReason != "" {
		result := skippedLiveDogfoodResult(commandName, LiveDogfoodTestDryRunJSON, skipReason)
		return &result
	}
	args := append([]string{}, command.Path...)
	if argsOK && len(happyArgs) >= len(command.Path) {
		args = append([]string{}, happyArgs...)
	} else if liveDogfoodCommandTakesArg(command.Help) {
		result := skippedLiveDogfoodResult(commandName, LiveDogfoodTestDryRunJSON, "missing runnable example")
		return &result
	}
	args = protectLiveDogfoodNegativeNumericPositionals(args, command.Path,
		len(extractPositionalPlaceholders(liveDogfoodUsageSuffix(command.Help))), liveDogfoodFlagValueNames(command.Help), liveDogfoodFlagNames(command.Help))
	args = ensureLiveDogfoodDryRunArg(appendJSONArg(args), command.Help)
	run := runLiveDogfoodMatrixProcess(ctx.binaryPath, ctx.cliDir, args, len(command.Path), ctx.timeout, stdinPayload)
	result := applyLiveDogfoodDryRunJSONVerdict(
		liveDogfoodResult(commandName, LiveDogfoodTestDryRunJSON, args, run, ctx.authEnvValue),
		run,
		false,
	)
	return &result
}

func liveDogfoodDryRunJSONContract(run liveDogfoodRun, requireHonour bool) (LiveDogfoodStatus, string) {
	if run.exitCode != 0 {
		return LiveDogfoodStatusSkip, "no --dry-run short-circuit"
	}
	payload, ok := parseLiveDogfoodJSONObject(run.stdout)
	if !ok {
		return LiveDogfoodStatusFail, "invalid JSON"
	}
	dryRun, hasDryRun := liveDogfoodJSONBool(payload["dry_run"])
	if !hasDryRun || !dryRun {
		if requireHonour {
			return LiveDogfoodStatusFail, "missing dry_run:true"
		}
		return LiveDogfoodStatusSkip, "command does not honour --dry-run"
	}
	action, _ := payload["action"].(string)
	if strings.TrimSpace(action) == "" {
		return LiveDogfoodStatusFail, "empty dry-run action"
	}
	return LiveDogfoodStatusPass, ""
}

func parseLiveDogfoodJSONObject(stdout string) (map[string]any, bool) {
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return nil, false
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(trimmed), &payload); err == nil {
		return payload, true
	}
	for line := range strings.SplitSeq(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if err := json.Unmarshal([]byte(line), &payload); err == nil {
			return payload, true
		}
		return nil, false
	}
	return nil, false
}

func liveDogfoodJSONBool(v any) (bool, bool) {
	b, ok := v.(bool)
	return b, ok
}

func appendJSONArg(args []string) []string {
	out := append([]string{}, args...)
	for _, arg := range out {
		if arg == "--" {
			break
		}
		if arg == "--json" {
			return out
		}
		if value, ok := strings.CutPrefix(arg, "--json="); ok {
			value = strings.TrimSpace(value)
			if !strings.EqualFold(value, "false") && value != "0" {
				return out
			}
		}
	}
	if hasExplicitOutputMode(out) {
		return out
	}
	if terminator := slices.Index(out, "--"); terminator >= 0 {
		out = append(out, "")
		copy(out[terminator+1:], out[terminator:len(out)-1])
		out[terminator] = "--json"
		return out
	}
	return append(out, "--json")
}

// copyCLIDirFixtures copies relative argument paths that exist under cliDir
// (input fixtures such as ./input.png or a fixture directory) into the same
// relative location under scratch, so a command run from scratch still finds
// its inputs while anything it writes, including over a same-named fixture,
// lands in the scratch copy instead of the CLI tree. Args are not rewritten.
// Paths that are absolute, URLs, or escape cliDir are ignored.
func copyCLIDirFixtures(args []string, pathLen int, cliDir, scratch string) error {
	if strings.TrimSpace(cliDir) == "" {
		return nil
	}
	root, err := filepath.EvalSymlinks(cliDir)
	if err != nil {
		return nil
	}
	// One budget covers every fixture argument of the run.
	budget := &liveDogfoodFixtureBudget{}
	for i := min(pathLen, len(args)); i < len(args); i++ {
		value := args[i]
		if value == "--" {
			continue
		}
		if strings.HasPrefix(value, "-") {
			_, v, ok := strings.Cut(value, "=")
			if !ok {
				continue
			}
			value = v
		}
		value = strings.TrimPrefix(value, "@")
		if value == "" || filepath.IsAbs(value) || strings.Contains(value, "://") {
			continue
		}
		rel := filepath.Clean(value)
		if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		src, ok := liveDogfoodFixtureSource(root, filepath.Join(cliDir, rel))
		if !ok {
			continue
		}
		if err := budget.copy(root, src, filepath.Join(scratch, rel), nil); err != nil {
			return fmt.Errorf("copy fixture %s: %w", rel, err)
		}
	}
	return nil
}

// liveDogfoodFixtureSource resolves symlinks so a linked fixture is copied
// as its target, but only when the target stays inside the CLI directory;
// a link pointing elsewhere on the host is never followed.
func liveDogfoodFixtureSource(root, path string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	if resolved != root && !strings.HasPrefix(resolved, root+string(filepath.Separator)) {
		return "", false
	}
	return resolved, true
}

// Fixture copies run before the subprocess timeout is armed, so total work
// is capped: a tree whose links fan back into each other would otherwise be
// copied once per link path.
const (
	liveDogfoodFixtureMaxLinkDepth = 8
	liveDogfoodFixtureMaxFiles     = 2000
	liveDogfoodFixtureMaxBytes     = 256 << 20
)

type liveDogfoodFixtureBudget struct {
	files  int
	bytes  int64
	copied map[string]struct{}
}

// copy walks src into dst. ancestors holds the resolved directories already
// being copied on this link chain; a directory link back into one of them is
// a cycle and is skipped rather than copied again.
func (b *liveDogfoodFixtureBudget) copy(root, src, dst string, ancestors []string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return b.copyFile(src, dst, info)
	}
	if len(ancestors) > liveDogfoodFixtureMaxLinkDepth {
		return nil
	}
	chain := append(append([]string{}, ancestors...), src)
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		real, ok := liveDogfoodFixtureSource(root, path)
		if !ok {
			return nil
		}
		fi, err := os.Stat(real)
		if err != nil {
			return nil
		}
		if fi.IsDir() {
			// WalkDir does not follow directory symlinks; copy the in-tree
			// target explicitly so inputs read through the link exist.
			for _, a := range chain {
				if real == a || strings.HasPrefix(a, real+string(filepath.Separator)) {
					return nil
				}
			}
			return b.copy(root, real, target, chain)
		}
		return b.copyFile(real, target, fi)
	})
}

func (b *liveDogfoodFixtureBudget) copyFile(src, dst string, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return nil
	}
	// The same fixture can be named twice (./in.png and --image=@in.png);
	// it lands on one scratch file, so it is copied and charged once.
	if _, done := b.copied[dst]; done {
		return nil
	}
	if b.copied == nil {
		b.copied = map[string]struct{}{}
	}
	b.copied[dst] = struct{}{}
	b.files++
	b.bytes += info.Size()
	if b.files > liveDogfoodFixtureMaxFiles || b.bytes > liveDogfoodFixtureMaxBytes {
		return fmt.Errorf("fixture copy exceeds %d files or %d MiB", liveDogfoodFixtureMaxFiles, liveDogfoodFixtureMaxBytes>>20)
	}
	return copyLiveDogfoodFile(src, dst, info)
}

// copyLiveDogfoodFile copies regular files only. FIFOs, sockets and devices
// are skipped because reading them can block before the subprocess timeout
// is armed.
func copyLiveDogfoodFile(src, dst string, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, info.Mode().Perm())
}

// pflag booleans use strconv.ParseBool, so f, F, false, and 0 are live runs.
// A value that does not parse still counts, and tokens after "--" are positional.
func liveDogfoodArgsContainDryRun(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--dry-run" {
			return true
		}
		value, ok := strings.CutPrefix(arg, "--dry-run=")
		if !ok {
			continue
		}
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil || parsed {
			return true
		}
	}
	return false
}

// Example strings on paid commands usually show --dry-run so copying them is
// safe; an approved live run must not inherit it. Values after "--" are
// positional data, not flags, so they are left alone.
func removeDryRunArgs(args []string) []string {
	return stripLiveDogfoodDryRunFlags(args, "")
}

func appendDryRunArg(args []string) []string {
	out := append([]string{}, args...)
	for _, arg := range out {
		if arg == "--" {
			break
		}
		if arg == "--dry-run" || strings.HasPrefix(arg, "--dry-run=") {
			return out
		}
	}
	if terminator := slices.Index(out, "--"); terminator >= 0 {
		out = append(out, "")
		copy(out[terminator+1:], out[terminator:len(out)-1])
		out[terminator] = "--dry-run"
		return out
	}
	return append(out, "--dry-run")
}

func liveDogfoodCommandTakesArg(help string) bool {
	usage := liveDogfoodUsageSuffix(help)
	return len(extractPositionalPlaceholders(usage)) > 0
}

func liveDogfoodUsageSuffix(help string) string {
	lines := strings.Split(help, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != "Usage:" {
			continue
		}
		if i+1 < len(lines) {
			return lines[i+1]
		}
	}
	return ""
}

func finalizeLiveDogfoodReport(report *LiveDogfoodReport, authType string) {
	hasUnavailableRunnerSkip := false
	hasUnverifiedAccess := false
	hasLiveHappyOrJSONPass := false
	for _, result := range report.Tests {
		switch result.Status {
		case LiveDogfoodStatusPass:
			report.Passed++
			report.MatrixSize++
			if (result.Kind == LiveDogfoodTestHappy || result.Kind == LiveDogfoodTestJSON) && !liveDogfoodResultRequestsDryRun(result) {
				hasLiveHappyOrJSONPass = true
			}
		case LiveDogfoodStatusFail:
			report.Failed++
			report.MatrixSize++
		case LiveDogfoodStatusSkip, LiveDogfoodStatusUnverified:
			report.Skipped++
			report.Unverified++
			if result.Reason == reasonUnavailableRunnerCredentials {
				hasUnavailableRunnerSkip = true
			}
			if result.Status == LiveDogfoodStatusUnverified || result.Reason == reasonUnverifiedNeedsAccess {
				hasUnverifiedAccess = true
			}
		}
	}
	if (hasUnavailableRunnerSkip || hasUnverifiedAccess) && !hasLiveHappyOrJSONPass {
		// Browser-session auth (cookie/composed/session_handshake) cannot be
		// exercised by the sandboxed dogfood HOME: it carries no captured
		// session, so every command 401s. That is a harness artifact, not a CLI
		// defect — record a clean skip outcome (CLI exits 0; the gate accepts a
		// cookie-auth-no-harness-session skip marker) rather than the FAIL the
		// no-live-signal path would otherwise produce. Pass the captured session
		// via the config-override env var to exercise the matrix for real.
		//
		// Only take the clean-skip path when nothing genuinely failed. A
		// non-auth defect (e.g. a crashing --help) records a real FAIL that the
		// session-less 401s must not mask: with report.Failed > 0 we fall
		// through to the no-live-signal FAIL so the gate still sees the defect.
		if isBrowserSessionAuthType(authType) && report.Failed == 0 {
			report.Skipped++
			report.Tests = append(report.Tests, LiveDogfoodTestResult{
				Command: "live-dogfood",
				Kind:    LiveDogfoodTestHappy,
				Status:  LiveDogfoodStatusSkip,
				Reason:  reasonCookieAuthNoHarnessSession,
			})
			refreshLiveDogfoodCoverageCounts(report)
			report.Verdict = liveDogfoodVerdictCookieAuthNoSession
			return
		}
		report.Failed++
		report.MatrixSize++
		report.Tests = append(report.Tests, LiveDogfoodTestResult{
			Command: "live-dogfood",
			Kind:    LiveDogfoodTestHappy,
			Status:  LiveDogfoodStatusFail,
			Reason:  reasonNoLiveSignal,
		})
	}
	refreshLiveDogfoodCoverageCounts(report)
	// Failed-or-empty wins. Skips are non-failures, but quick acceptance still
	// needs enough counted signal before it can write an acceptance marker.
	switch {
	case report.Failed > 0 || report.MatrixSize == 0:
		report.Verdict = "FAIL"
	case report.Level == "quick" && report.MatrixSize >= 4 && report.Passed+report.Skipped >= min(5, report.MatrixSize):
		report.Verdict = "PASS"
	case report.Level == "quick":
		report.Verdict = "FAIL"
	}
}

func refreshLiveDogfoodCoverageCounts(report *LiveDogfoodReport) {
	if report == nil {
		return
	}
	report.Passed = 0
	report.Failed = 0
	report.Skipped = 0
	report.MatrixSize = 0
	report.Unverified = 0
	for _, result := range report.Tests {
		switch result.Status {
		case LiveDogfoodStatusPass:
			report.Passed++
			report.MatrixSize++
		case LiveDogfoodStatusFail:
			report.Failed++
			report.MatrixSize++
		case LiveDogfoodStatusSkip, LiveDogfoodStatusUnverified:
			report.Skipped++
			report.Unverified++
		}
	}
	if report.Passed+report.Failed == 0 {
		report.PassRate = 0
		return
	}
	report.PassRate = float64(report.Passed) / float64(report.Passed+report.Failed) * 100
}

// finalizeLiveDogfoodCoverage compares planned novel-feature commands with
// the checks that actually reached a happy_path pass. A feature can be
// present in research.json and still have only help or skipped checks, which
// must be visible instead of disappearing into the headline pass rate.
// A feature with no live pass can still be proof-covered (see
// liveDogfoodProofCoverage); those are listed separately, never merged into
// passes.
func finalizeLiveDogfoodCoverage(report *LiveDogfoodReport, researchDir string, proofs liveDogfoodProofContext) {
	if report == nil || strings.TrimSpace(researchDir) == "" {
		return
	}
	research, err := loadResearchNearDir(researchDir)
	if err != nil {
		markLiveDogfoodCoverageUnchecked(report, err)
		return
	}
	checked := len(research.NovelFeatures)
	report.NovelFeaturesChecked = &checked
	if checked == 0 {
		return
	}

	paths := make(map[string]bool, len(report.Commands))
	leaves := make(map[string]bool, len(report.Commands))
	for _, command := range report.Commands {
		path := commandPath(command)
		if path == "" {
			continue
		}
		paths[path] = true
		_, leaf := splitCommandPath(path)
		leaves[leaf] = true
	}

	for _, feature := range research.NovelFeatures {
		if !matchNovelFeature(feature, paths, leaves) {
			addHollowFeature(report, feature.Command, "")
			continue
		}
		featurePassed := false
		for _, result := range report.Tests {
			if result.Kind != LiveDogfoodTestHappy || result.Status != LiveDogfoodStatusPass || liveDogfoodResultRequestsDryRun(result) {
				continue
			}
			candidate := map[string]bool{commandPath(result.Command): true}
			if matchNovelFeature(feature, candidate, nil) {
				featurePassed = true
				break
			}
		}
		if featurePassed {
			continue
		}
		if covered, ok := liveDogfoodProofCoverage(feature, report.Tests, proofs); ok {
			report.ProofCoveredFeatures = append(report.ProofCoveredFeatures, covered)
			continue
		}
		if liveDogfoodReusedHappyCoverage(feature, report.LiveHappyPathRuns) {
			continue
		}
		if liveDogfoodHollowExempt(feature, paths) {
			continue
		}
		reason := liveHappyRejectionReason(feature, proofs)
		if reason == "" {
			reason = liveDogfoodHappySkipReason(feature, report.Tests)
		}
		if reason == "" {
			reason = liveDogfoodDryRunPassHollowReason(feature, report.Tests)
		}
		addHollowFeature(report, feature.Command, reason)
	}
	sort.Strings(report.HollowFeatures)
	sort.Slice(report.ProofCoveredFeatures, func(i, j int) bool {
		return report.ProofCoveredFeatures[i].Command < report.ProofCoveredFeatures[j].Command
	})
	report.CoverageHollow = len(report.HollowFeatures) > 0
}

// markLiveDogfoodCoverageUnchecked records that --research-dir was set but
// research.json could not be loaded. A missing check must not look like a
// pass: the verdict fails and the acceptance marker records the skip.
func markLiveDogfoodCoverageUnchecked(report *LiveDogfoodReport, err error) {
	reason := "novel-feature coverage skipped: " + err.Error()
	report.ResearchLoadError = reason
	report.NovelFeatureCoverageSkipped = true
	report.NovelFeaturesChecked = nil
	report.Tests = append(report.Tests, LiveDogfoodTestResult{
		Command: "novel-feature-coverage",
		Kind:    LiveDogfoodTestHappy,
		Status:  LiveDogfoodStatusFail,
		Reason:  reason,
	})
	refreshLiveDogfoodCoverageCounts(report)
	report.Verdict = DogfoodVerdictFail
}

// isBrowserSessionAuthType reports whether the auth type relies on a captured
// browser session (cookie jar / handshake) rather than an env-var credential.
// These cannot be exercised by the sandboxed dogfood HOME without injecting the
// session via the config-override env var.
func isBrowserSessionAuthType(authType string) bool {
	switch strings.ToLower(strings.TrimSpace(authType)) {
	case "cookie", "composed", "session_handshake":
		return true
	default:
		return false
	}
}

func writeLiveDogfoodAcceptance(opts LiveDogfoodOptions, report *LiveDogfoodReport, source SourceFingerprint) error {
	// Identity (api_name/run_id) is recorded so `lock promote`'s cross-check
	// in validatePhase5Marker can reject stale markers. Three sources, in
	// order: the working-dir manifest (most authoritative — already merged
	// catalog/spec data), the runstate for this working dir (covers the
	// pre-promote case where generate has not written the manifest yet), and
	// finally an empty fall-back so dogfood still emits a marker for foreign
	// working dirs. The marker carries empty identity only when neither
	// source exists, which is the scenario where a downstream gate has no
	// manifest identity to compare against either.
	apiName, runID, authType := resolveLiveDogfoodAcceptanceIdentity(opts.CLIDir)
	if authType == "" {
		authType = "none"
	}

	// Browser-session auth with no captured session: emit a skip marker (the
	// gate reads phase5-skip.json beside the acceptance path), not a fail
	// acceptance marker. The 401-cascade is a harness artifact, not a defect.
	if report.Verdict == liveDogfoodVerdictCookieAuthNoSession {
		skipMarker := Phase5GateMarker{
			SchemaVersion:     1,
			APIName:           apiName,
			RunID:             runID,
			Status:            "skip",
			Level:             "none",
			SkipReason:        phase5SkipReasonCookieAuthNoHarnessSession,
			SourceFingerprint: source.Digest,
			SourceFiles:       source.Files,
			AuthContext: Phase5AuthContext{
				Type:                    authType,
				BrowserSessionAvailable: false,
			},
		}
		skipPath := filepath.Join(filepath.Dir(opts.WriteAcceptancePath), Phase5SkipFilename)
		return writeLiveDogfoodAcceptanceAndMirror(opts, skipPath, skipMarker)
	}

	status := "pass"
	var failureSummary *Phase5FailureSummary
	if report.Verdict != "PASS" {
		status = "fail"
		failureSummary = summarizeLiveDogfoodFailures(report)
	}

	marker := Phase5GateMarker{
		SchemaVersion:               1,
		APIName:                     apiName,
		RunID:                       runID,
		Status:                      status,
		Level:                       report.Level,
		MatrixSize:                  report.MatrixSize,
		TestsPassed:                 report.Passed,
		TestsSkipped:                report.Skipped,
		TestsUnverified:             report.Unverified,
		TestsFailed:                 report.Failed,
		CoverageHollow:              report.CoverageHollow,
		HollowFeatures:              append([]string(nil), report.HollowFeatures...),
		NovelFeaturesChecked:        report.NovelFeaturesChecked,
		NovelFeatureCoverageSkipped: report.NovelFeatureCoverageSkipped,
		HollowReasons:               maps.Clone(report.HollowReasons),
		ProofCoveredFeatures:        append([]ProofCoveredFeature(nil), report.ProofCoveredFeatures...),
		LiveHappyPathRuns:           append([]LiveHappyPathRun(nil), report.LiveHappyPathRuns...),
		SourceFingerprint:           source.Digest,
		SourceFiles:                 source.Files,
		AuthContext: Phase5AuthContext{
			Type:            authType,
			APIKeyAvailable: opts.AuthEnv != "" && os.Getenv(opts.AuthEnv) != "",
		},
		FailureSummary: failureSummary,
	}
	return writeLiveDogfoodAcceptanceAndMirror(opts, opts.WriteAcceptancePath, marker)
}

func writeLiveDogfoodAcceptanceAndMirror(opts LiveDogfoodOptions, path string, marker Phase5GateMarker) error {
	if err := writeLiveDogfoodMarkerFile(path, marker); err != nil {
		return err
	}
	if err := mirrorLiveDogfoodAcceptanceToRunstate(opts, path, marker); err != nil {
		// A shadowed skip leaves the run's promotion gate on the old verdict.
		if marker.Status == "skip" {
			return fmt.Errorf("mirroring phase5 skip to runstate proofs: %w", err)
		}
		fmt.Fprintf(os.Stderr, "warning: could not mirror phase5 marker into runstate proofs: %v\n", err)
	}
	return nil
}

func mirrorLiveDogfoodAcceptanceToRunstate(opts LiveDogfoodOptions, path string, marker Phase5GateMarker) error {
	if strings.TrimSpace(opts.CLIDir) == "" || strings.TrimSpace(path) == "" {
		return nil
	}
	state, err := FindStateByWorkingDir(opts.CLIDir)
	if err != nil || state == nil || strings.TrimSpace(state.RunID) == "" {
		return nil
	}
	dest := filepath.Join(state.ProofsDir(), filepath.Base(path))
	if sameResolvedPath(path, dest) {
		return nil
	}
	if err := writeLiveDogfoodMarkerFile(dest, marker); err != nil {
		return err
	}
	return copyProofFiles(filepath.Dir(path), state.ProofsDir(), marker.ProofCoveredFeatures)
}

func sameResolvedPath(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return absA == absB
}

func writeLiveDogfoodMarkerFile(path string, marker Phase5GateMarker) error {
	data, err := json.MarshalIndent(marker, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling phase5 marker: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating phase5 marker directory: %w", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("writing phase5 marker: %w", err)
	}
	// The gate reads acceptance first. Retire a prior failure only after
	// writing its replacement, for both the requested path and its mirror.
	if marker.Status == "skip" && filepath.Base(path) == Phase5SkipFilename {
		return removeShadowedPhase5Acceptance(path)
	}
	return nil
}

// summarizeLiveDogfoodFailures groups failed test results by category so the
// fail-marker carries a one-glance triage hint. Categories mirror the
// retro's suggested buckets: transport-error, http-4xx, http-5xx,
// exit-nonzero, output-mismatch, other. Commands lists deduplicated command
// names that contributed at least one failure.
func summarizeLiveDogfoodFailures(report *LiveDogfoodReport) *Phase5FailureSummary {
	if report == nil {
		return nil
	}
	summary := &Phase5FailureSummary{}
	seen := map[string]bool{}
	for _, t := range report.Tests {
		if t.Status != LiveDogfoodStatusFail {
			continue
		}
		switch classifyLiveDogfoodFailure(t) {
		case "transport_error":
			summary.TransportError++
		case "http_4xx":
			summary.HTTP4xx++
		case "http_5xx":
			summary.HTTP5xx++
		case "exit_nonzero":
			summary.ExitNonzero++
		case "output_mismatch":
			summary.OutputMismatch++
		default:
			summary.Other++
		}
		if t.Command != "" && !seen[t.Command] {
			seen[t.Command] = true
			summary.Commands = append(summary.Commands, t.Command)
		}
	}
	if summary.TransportError == 0 && summary.HTTP4xx == 0 && summary.HTTP5xx == 0 &&
		summary.ExitNonzero == 0 && summary.OutputMismatch == 0 && summary.Other == 0 {
		return nil
	}
	sort.Strings(summary.Commands)
	return summary
}

// classifyLiveDogfoodFailure picks the failure bucket for one test result.
// The reason string and a small slice of the captured output (already
// truncated to OutputSample) are the only signals; classification is a
// best-effort hint, not a contract.
func classifyLiveDogfoodFailure(t LiveDogfoodTestResult) string {
	hay := strings.ToLower(t.Reason + " " + t.OutputSample)
	// The transport keywords are matched against the runner-authored Reason
	// only, never the combined hay. OutputSample is command-controlled echo:
	// a help-kind failure carries the full --help text, which on every
	// printed CLI includes the global flag line "--timeout duration  Request
	// timeout (default 1m0s)". Scanning that with the bare "timeout" token
	// mislabels every help failure as transport_error.
	reason := strings.ToLower(t.Reason)
	// 4xx is checked before 5xx: a legitimate 5xx response is unlikely to
	// also mention "http 4", whereas error strings citing 400/401/403/404
	// frequently start with digit 4 and would otherwise be shadowed if 5xx
	// were checked first (e.g., a retry-count log like
	// "retried http 5 times, status http 404").
	switch {
	case strings.Contains(hay, "http 4"):
		return "http_4xx"
	case strings.Contains(hay, "http 5"):
		return "http_5xx"
	case strings.Contains(reason, "connection refused") ||
		strings.Contains(reason, "no such host") ||
		strings.Contains(reason, "timeout") ||
		strings.Contains(reason, "dial tcp"):
		return "transport_error"
	// "invalid json" / "not json" match independently so the runner's own
	// Reason strings (literal "invalid JSON" at the two emit sites) bucket
	// here even when neither Reason nor OutputSample contains the word
	// "output". The "output" + "mismatch" conjunction stays as a separate
	// match for the schema-mismatch flavor of failure.
	case strings.Contains(hay, "invalid json") || strings.Contains(hay, "not json") ||
		(strings.Contains(hay, "output") && strings.Contains(hay, "mismatch")):
		return "output_mismatch"
	case t.ExitCode != 0:
		return "exit_nonzero"
	}
	return "other"
}

// happy_path and json_fidelity share one declared-success set with verify so
// both gates honor the same typed-exit contract. Declared non-zero codes
// count as coverage only when they carry a structured outcome, not an error.
func liveDogfoodSuccessExitCodes(command liveDogfoodCommand) map[int]bool {
	if command.Annotations != nil {
		if raw := strings.TrimSpace(command.Annotations[typedExitCodesAnnotation]); raw != "" {
			if codes, ok := parseTypedExitCodesAnnotation(raw); ok {
				codes[0] = true
				return codes
			}
		}
	}
	if codes, ok := parseExitCodesFromHelp(command.Help); ok {
		codes[0] = true
		return codes
	}
	return map[int]bool{0: true}
}

func liveDogfoodDeclaredNonzeroExitReason(exitCode int) string {
	return fmt.Sprintf("declared non-zero exit %d", exitCode)
}

func liveDogfoodStructuredOutcome(run liveDogfoodRun) bool {
	if run.stdoutJSONCheck {
		return run.stdoutJSONValid && run.stdoutStructuredOutcome
	}
	return liveDogfoodStructuredOutcomeData([]byte(run.stdout))
}

func liveDogfoodStructuredOutcomeData(data []byte) bool {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(data, &body); err != nil || len(body) == 0 {
		return false
	}
	if len(body["error"]) != 0 || string(body["success"]) == "false" {
		return false
	}
	if result, ok := body["results"]; ok {
		body = nil
		if err := json.Unmarshal(result, &body); err != nil || len(body) == 0 {
			return false
		}
	}
	return len(body["error"]) == 0 && string(body["success"]) != "false"
}

// resolveLiveDogfoodAcceptanceIdentity finds the marker's api_name, run_id,
// and auth_type. Manifest on disk wins (also yields auth_type); runstate
// fills in when the manifest hasn't been written yet (the pre-promote case
// from issue #963). I/O errors other than "not found" propagate as empty
// values rather than failing the write — emitting an incomplete marker
// beats blocking dogfood, and the gate cross-check catches identity drift
// on the way to promote.
func resolveLiveDogfoodAcceptanceIdentity(cliDir string) (apiName, runID, authType string) {
	if manifest, err := ReadCLIManifest(cliDir); err == nil {
		apiName = manifest.APIName
		runID = manifest.RunID
		authType = manifest.AuthType
	}
	if apiName != "" && runID != "" {
		return apiName, runID, authType
	}
	if state, err := FindStateByWorkingDir(cliDir); err == nil {
		if apiName == "" {
			apiName = state.APIName
		}
		if runID == "" {
			runID = state.RunID
		}
	}
	return apiName, runID, authType
}

func liveDogfoodQuickCommands(commands []liveDogfoodCommand) []liveDogfoodCommand {
	const quickTarget = 6
	if len(commands) <= quickTarget {
		return commands
	}
	selected := make([]liveDogfoodCommand, 0, quickTarget)
	selectedIndex := make(map[int]bool, quickTarget)
	seenFamily := map[string]bool{}
	for i, command := range commands {
		family := liveDogfoodCommandFamily(command)
		if family != "" {
			if seenFamily[family] {
				continue
			}
			seenFamily[family] = true
		}
		selected = append(selected, command)
		selectedIndex[i] = true
		if len(selected) == quickTarget {
			return selected
		}
	}
	for i, command := range commands {
		if selectedIndex[i] {
			continue
		}
		selected = append(selected, command)
		if len(selected) == quickTarget {
			return selected
		}
	}
	return selected
}

func liveDogfoodCommandFamily(command liveDogfoodCommand) string {
	if len(command.Path) == 0 {
		return ""
	}
	return command.Path[0]
}

func normalizeLiveDogfoodLevel(level string) (string, error) {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" {
		return "full", nil
	}
	switch level {
	case phase5AcceptanceLevelQuick, phase5AcceptanceLevelFull:
		return level, nil
	default:
		return "", fmt.Errorf("invalid live dogfood level %q (expected %s)", level, strings.Join(phase5AcceptedAcceptanceLevels, " or "))
	}
}
