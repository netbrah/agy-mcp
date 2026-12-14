//go:build unix

package notify

import (
	"fmt"
	"os"
)

// requireMode600 refuses to read a bot env file that is not mode 600.
// Group or world permission bits would expose WEBHOOK_SECRET.
func requireMode600(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("bot hook env %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("bot hook env %q must be a regular file", path)
	}
	perm := info.Mode().Perm()
	if perm != 0o600 {
		return fmt.Errorf("bot hook env %q must be mode 600 (chmod 600); it is %03o", path, perm)
	}
	return nil
}
