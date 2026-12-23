package generator

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

var (
	govulncheckANSIRE      = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	govulncheckVulnHeader  = regexp.MustCompile(`(?m)^Vulnerability #\d+:`)
	govulncheckFixedInRE   = regexp.MustCompile(`(?i)Fixed in:\s+(\S+)`)
	govulncheckFoundInRE   = regexp.MustCompile(`(?i)Found in:\s+(\S+)`)
	govulncheckModuleRE    = regexp.MustCompile(`(?i)Module:\s+(\S+)`)
	govulncheckGoVersionRE = regexp.MustCompile(`(?i)(?:^|@)go(\d+\.\d+(?:\.\d+)?)`)
)

type govulncheckFinding struct {
	stdlib  bool
	fixedIn string
}

func govulncheckFailureText(output string, err error) string {
	parts := make([]string, 0, 2)
	if err != nil {
		parts = append(parts, err.Error())
	}
	if strings.TrimSpace(output) != "" && (err == nil || !strings.Contains(err.Error(), output)) {
		parts = append(parts, output)
	}
	return strings.Join(parts, "\n")
}

func staleStdlibFloorDiagnostic(outputDir, govulncheckOutput string) string {
	findings := parseGovulncheckFindings(govulncheckOutput)
	if !staleStdlibFloorFindings(findings, librarySafeGoDirective, moduleGoDirective(outputDir)) {
		return ""
	}
	fixedIn := highestFixedGoVersion(findings)
	return fmt.Sprintf("this cli-printing-press binary stamps a stale Go floor (go %s); govulncheck reported standard-library findings fixed in go %s. Upgrade the cli-printing-press binary, or cure go.mod and run `cli-printing-press validate --dir <cli>`", librarySafeGoDirective, fixedIn)
}

func staleStdlibFloorFindings(findings []govulncheckFinding, stampedFloor, moduleGo string) bool {
	if len(findings) == 0 || strings.TrimSpace(stampedFloor) == "" {
		return false
	}
	if moduleGo != "" && compareGoVersions(moduleGo, stampedFloor) > 0 {
		return false
	}
	for _, finding := range findings {
		if !finding.stdlib || finding.fixedIn == "" {
			return false
		}
		if compareGoVersions(finding.fixedIn, stampedFloor) <= 0 {
			return false
		}
	}
	return true
}

func parseGovulncheckFindings(output string) []govulncheckFinding {
	text := govulncheckANSIRE.ReplaceAllString(output, "")
	indexes := govulncheckVulnHeader.FindAllStringIndex(text, -1)
	if len(indexes) == 0 {
		return nil
	}
	findings := make([]govulncheckFinding, 0, len(indexes))
	for i, idx := range indexes {
		end := len(text)
		if i+1 < len(indexes) {
			end = indexes[i+1][0]
		}
		findings = append(findings, parseGovulncheckFindingBlock(text[idx[0]:end]))
	}
	return findings
}

func parseGovulncheckFindingBlock(block string) govulncheckFinding {
	finding := govulncheckFinding{stdlib: govulncheckBlockIsStdlib(block)}
	if match := govulncheckFixedInRE.FindStringSubmatch(block); len(match) == 2 {
		finding.fixedIn = govulncheckFixedGoVersion(match[1])
	}
	return finding
}

func govulncheckBlockIsStdlib(block string) bool {
	lower := strings.ToLower(block)
	if strings.Contains(lower, "standard library") {
		return true
	}
	if match := govulncheckModuleRE.FindStringSubmatch(block); len(match) == 2 {
		module := strings.ToLower(strings.TrimSpace(match[1]))
		return module == "stdlib" || module == "std"
	}
	if match := govulncheckFoundInRE.FindStringSubmatch(block); len(match) == 2 {
		found := strings.ToLower(match[1])
		return strings.HasPrefix(found, "stdlib@") || strings.Contains(found, "@go")
	}
	return false
}

func govulncheckFixedGoVersion(fixedIn string) string {
	fixedIn = strings.TrimSpace(fixedIn)
	if fixedIn == "" || strings.EqualFold(fixedIn, "n/a") {
		return ""
	}
	if match := govulncheckGoVersionRE.FindStringSubmatch(fixedIn); len(match) == 2 {
		return match[1]
	}
	return ""
}

func highestFixedGoVersion(findings []govulncheckFinding) string {
	highest := ""
	for _, finding := range findings {
		if finding.fixedIn == "" {
			continue
		}
		if highest == "" || compareGoVersions(finding.fixedIn, highest) > 0 {
			highest = finding.fixedIn
		}
	}
	return highest
}

func moduleGoDirective(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return ""
	}
	mod, err := modfile.Parse("go.mod", data, nil)
	if err != nil || mod.Go == nil {
		return ""
	}
	return strings.TrimSpace(mod.Go.Version)
}

func compareGoVersions(a, b string) int {
	return semver.Compare(canonicalGoSemver(a), canonicalGoSemver(b))
}

func canonicalGoSemver(version string) string {
	version = strings.TrimPrefix(strings.TrimSpace(version), "go")
	version = strings.TrimPrefix(version, "v")
	if version == "" {
		return ""
	}
	parts := strings.Split(version, ".")
	for len(parts) < 3 {
		parts = append(parts, "0")
	}
	return "v" + strings.Join(parts[:3], ".")
}
