//go:build !unix

package manager

import "os"

// rejectLooseHookEnv is a no-op off POSIX, where mode 600 is not a file mode.
func rejectLooseHookEnv(os.FileInfo) error { return nil }
