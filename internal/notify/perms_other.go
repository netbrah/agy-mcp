//go:build !unix

package notify

import (
	"fmt"
	"os"
)

// requireMode600 on non-POSIX systems checks that the path is a regular file.
// Unix permission bits are not meaningful here; the mode 600 contract is
// enforced on POSIX (perms_unix.go).
func requireMode600(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("bot hook env %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("bot hook env %q must be a regular file", path)
	}
	return nil
}
