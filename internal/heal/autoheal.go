package heal

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/mvanhorn/cli-printing-press/v4/internal/cartridge"
	"github.com/mvanhorn/cli-printing-press/v4/internal/compiler"
)

const defaultAutoHealTimeout = 25 * time.Second

// AutoHeal performs a single bounded, read-only re-capture of target cartridge c
// via Ardia or OpenCode Chrome, applies a surgical patch onto cmdName (refusing
// mutation escalation or unpinned authenticated host hops), re-pins lock.json,
// and returns the reloaded patched cartridge.
func AutoHeal(ctx context.Context, c *cartridge.Cartridge, cmdName, backend string) (*cartridge.Cartridge, *PatchResult, error) {
	if c == nil {
		return nil, nil, errors.New("cartridge is required")
	}
	cmd, ok := c.Commands[cmdName]
	if !ok {
		return nil, nil, fmt.Errorf("unknown command %q on cartridge %q", cmdName, c.Name)
	}
	if c.IsMutating(cmdName) {
		return nil, nil, fmt.Errorf("refusing to auto-heal mutating command %s.%s", c.Name, cmdName)
	}

	targetURL := resolveAutoHealURL(c, cmd)
	if targetURL == "" {
		return nil, nil, fmt.Errorf("cannot determine capture URL for %s.%s", c.Name, cmdName)
	}
	parsed, err := url.Parse(targetURL)
	if err != nil || parsed.Hostname() == "" || !c.HostAllowed(parsed.Hostname()) {
		return nil, nil, fmt.Errorf("auto-heal capture URL %q is outside trust.allowed_hosts", targetURL)
	}

	healCtx, cancel := context.WithTimeout(ctx, defaultAutoHealTimeout)
	defer cancel()

	var compiled *compiler.CompileResult
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "ardia":
		compiled, err = compiler.RecordWithArdia(healCtx, compiler.ArdiaRecordOptions{
			TargetURL:    targetURL,
			NameOverride: c.Name,
			WaitSeconds:  3,
		})
	case "browse":
		compiled, err = compiler.RecordWithOpenCodeBrowse(healCtx, compiler.BrowseRecordOptions{
			TargetURL:    targetURL,
			NameOverride: c.Name,
			WaitSeconds:  3,
		})
	default:
		compiled, err = compiler.RecordAuto(healCtx, targetURL, c.Name, 3)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("auto-heal re-capture failed: %w", err)
	}
	if compiled == nil || compiled.Cartridge == nil {
		return nil, nil, errors.New("auto-heal re-capture produced no cartridge")
	}

	patchRes, err := ApplySurgicalPatch(c, compiled.Cartridge, cmdName, "")
	if err != nil {
		return nil, nil, err
	}
	if patchRes.UpdatedPath == "" {
		return nil, patchRes, errors.New("auto-heal found no structural change to apply")
	}
	updated, err := cartridge.LoadFile(patchRes.UpdatedPath)
	if err != nil {
		return nil, patchRes, fmt.Errorf("reloading healed cartridge: %w", err)
	}
	return updated, patchRes, nil
}

// NewAutoHealCallback returns a cartridge.AutoHealFunc wired to AutoHeal for
// transparent single-shot recovery inside cartridge.Execute.
func NewAutoHealCallback(backend string) cartridge.AutoHealFunc {
	return func(ctx context.Context, c *cartridge.Cartridge, cmdName string, _ *cartridge.ExecError) (*cartridge.Cartridge, error) {
		updated, _, err := AutoHeal(ctx, c, cmdName, backend)
		return updated, err
	}
}

func resolveAutoHealURL(c *cartridge.Cartridge, cmd cartridge.CommandSpec) string {
	if strings.TrimSpace(c.Homepage) != "" {
		return strings.TrimSpace(c.Homepage)
	}
	if strings.TrimSpace(cmd.URL) != "" {
		return strings.TrimSpace(cmd.URL)
	}
	if len(cmd.Steps) > 0 {
		return strings.TrimSpace(cmd.Steps[0].URL)
	}
	return ""
}
