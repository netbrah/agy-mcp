package manager

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// checkDir reports why path is not usable as a directory agy can run in or be
// granted: it does not exist, is not a directory, or cannot be inspected. It
// returns "" when path is an existing directory. The messages are shared by the
// start-time validation (validateWorkspace) and the exit-127 diagnosis
// (cwdProblem) so the two name the same fault the same way.
func checkDir(path string) string {
	info, err := os.Stat(path)
	switch {
	case err == nil && info.IsDir():
		return ""
	case err == nil:
		return "is not a directory"
	case errors.Is(err, fs.ErrNotExist):
		return "does not exist"
	default:
		return fmt.Sprintf("cannot be inspected (%v)", err)
	}
}

// validateWorkspace refuses a start whose cwd or --add-dir entry is not an
// existing directory. Without it agy is spawned with cmd.Dir pointing nowhere,
// the exec fails, and the supervisor records exit 127, which reads as a bad agy
// path although the binary was fine. Failing here costs nothing (no job dir, no
// process) and names the real cause.
//
// cwd is the request's cwd as the caller wrote it, and normalizedCwd its
// canonical form (what agy runs in). A relative dirs entry is resolved against
// normalizedCwd, which is how agy resolves it. Each message shows the path as
// the caller wrote it. An empty dirs entry names no directory and is skipped,
// as dirsInclude and buildAgyArgs treat it.
func validateWorkspace(cwd, normalizedCwd string, dirs []string) error {
	if p := checkDir(normalizedCwd); p != "" {
		return fmt.Errorf("cwd %s: %s", p, cwd)
	}
	for _, d := range dirs {
		if d == "" {
			continue
		}
		resolved := d
		if !filepath.IsAbs(d) && !rootRelative(d) {
			resolved = joinAsWritten(normalizedCwd, d)
		}
		if p := checkDir(resolved); p != "" {
			return fmt.Errorf("add-dir %s: %s", p, d)
		}
	}
	return nil
}

// cwdProblem explains, for an exit-127 diagnosis, why a job's recorded cwd could
// not host agy: "" when the directory is fine (or unrecorded), otherwise a
// sentence such as "cwd does not exist: /x". It is the same check validateWorkspace
// makes, applied after the fact to cover a directory removed between the start
// and the spawn and jobs recorded before the start-time check existed.
func cwdProblem(cwd string) string {
	if cwd == "" {
		return ""
	}
	if p := checkDir(cwd); p != "" {
		return fmt.Sprintf("cwd %s: %s", p, cwd)
	}
	return ""
}
