package generator

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/mvanhorn/cli-printing-press/v4/internal/spec"
	"gopkg.in/yaml.v3"
)

// publishedAttribution holds the holder strings already rendered into a
// printed CLI tree. Reprint and regen copy these values instead of
// re-deriving them from the creator's display name, so a handle-form
// published copy does not churn on the next print.
type publishedAttribution struct {
	copyrightHolder string
	skillAuthor     string
}

var (
	publishedGoCopyrightRe   = regexp.MustCompile(`(?m)^//\s*Copyright\s+\d+\s+(.+?)\.\s+Licensed under Apache-2\.0`)
	publishedTextCopyrightRe = regexp.MustCompile(`(?m)^\s*Copyright\s+\d+\s+(.+?)\s*$`)
)

func (g *Generator) resolvePublishedAttribution() {
	if g == nil || g.Spec == nil {
		return
	}
	apiName := g.Spec.Name
	for _, dir := range []string{g.AttributionBaseDir, g.PreservedCLIDir, g.OutputDir} {
		attr := readPublishedAttribution(dir, apiName)
		if g.preservedCopyrightHolder == "" {
			g.preservedCopyrightHolder = attr.copyrightHolder
		}
		if g.preservedSkillAuthor == "" {
			g.preservedSkillAuthor = attr.skillAuthor
		}
		if g.preservedCopyrightHolder != "" && g.preservedSkillAuthor != "" {
			return
		}
	}
}

func (g *Generator) copyrightHolder() string {
	if g != nil && g.preservedCopyrightHolder != "" {
		return g.preservedCopyrightHolder
	}
	if g == nil || g.Spec == nil {
		return copyrightHolderString(spec.Person{}, "", "")
	}
	return copyrightHolderString(g.Spec.Creator, g.Spec.OwnerName, g.Spec.Owner)
}

func (g *Generator) skillAuthor() string {
	if g != nil && g.preservedSkillAuthor != "" {
		return g.preservedSkillAuthor
	}
	if g == nil || g.Spec == nil {
		return ""
	}
	return g.Spec.OwnerName
}

func readPublishedAttribution(dir, apiName string) publishedAttribution {
	if strings.TrimSpace(dir) == "" {
		return publishedAttribution{}
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return publishedAttribution{}
	}
	if publishedAttributionCrossLineage(dir, apiName) {
		return publishedAttribution{}
	}
	return publishedAttribution{
		copyrightHolder: readPublishedCopyrightHolder(dir),
		skillAuthor:     readPublishedSkillAuthor(dir),
	}
}

func publishedAttributionCrossLineage(dir, apiName string) bool {
	a := readManifestAttribution(dir)
	return crossLineage(a.APIName, apiName)
}

func readPublishedCopyrightHolder(dir string) string {
	if holder := parsePublishedGoCopyrightHolder(filepath.Join(dir, "internal", "cli", "root.go")); holder != "" {
		return holder
	}
	if holder := parsePublishedTextCopyrightHolder(filepath.Join(dir, "LICENSE")); holder != "" {
		return holder
	}
	return parsePublishedTextCopyrightHolder(filepath.Join(dir, "NOTICE"))
}

func parsePublishedGoCopyrightHolder(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if m := publishedGoCopyrightRe.FindSubmatch(data); m != nil {
		return cleanPublishedAttributionString(string(m[1]))
	}
	return ""
}

func parsePublishedTextCopyrightHolder(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if m := publishedTextCopyrightRe.FindSubmatch(data); m != nil {
		return cleanPublishedAttributionString(string(m[1]))
	}
	return ""
}

func readPublishedSkillAuthor(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return ""
	}
	front, ok := skillFrontmatter(string(data))
	if !ok {
		return ""
	}
	var parsed struct {
		Author string `yaml:"author"`
	}
	if err := yaml.Unmarshal([]byte(front), &parsed); err != nil {
		return ""
	}
	return cleanPublishedAttributionString(parsed.Author)
}

func skillFrontmatter(content string) (string, bool) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", false
	}
	rest := strings.TrimPrefix(normalized, "---\n")
	front, _, ok := strings.Cut(rest, "\n---")
	if !ok {
		return "", false
	}
	return front, true
}

func cleanPublishedAttributionString(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	cleaned := strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(cleaned)
}
