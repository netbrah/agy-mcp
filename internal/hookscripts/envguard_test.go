package hookscripts

import (
	"os"
	"testing"
)

// TestMain drops the bot hook variables before any test runs. These tests run
// the hook scripts (and, under AGY_SMOKE=1, the real agy, which also loads the
// user's global hooks); inheriting the owner's real AGY_BOT_HOOK_ENV or
// AGYBOT_JOB_DIR could make a hook post to the live bot or touch a real job.
// Tests set AGYBOT_JOB_DIR themselves, to temp dirs only.
func TestMain(m *testing.M) {
	_ = os.Unsetenv("AGY_BOT_HOOK_ENV")
	_ = os.Unsetenv("AGYBOT_JOB_DIR")
	os.Exit(m.Run())
}

// TestEnvGuardUnsetsHookVars fails if TestMain stops clearing the variables
// while the environment running the tests has them set.
func TestEnvGuardUnsetsHookVars(t *testing.T) {
	for _, k := range []string{"AGY_BOT_HOOK_ENV", "AGYBOT_JOB_DIR"} {
		if _, ok := os.LookupEnv(k); ok {
			t.Errorf("%s is set inside the tests", k)
		}
	}
}
