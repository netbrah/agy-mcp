//go:build unix

package manager

import (
	"fmt"
	"os"
)

// rejectLooseHookEnv refuses a hook env file that is not mode 600.
func rejectLooseHookEnv(info os.FileInfo) error {
	perm := info.Mode().Perm()
	if perm != 0o600 {
		return fmt.Errorf("must be mode 600 (chmod 600); it is %03o", perm)
	}
	return nil
}
