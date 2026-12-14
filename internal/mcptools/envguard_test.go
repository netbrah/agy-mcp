package mcptools

import (
	"os"
	"testing"
)

// TestMain drops the bot hook variables before any test runs. A test that
// spawns agy, a supervisor or a hook script would otherwise pass the owner's
// real AGY_BOT_HOOK_ENV (and so the real webhook URL and secret) or a real
// AGYBOT_JOB_DIR to it, and a hook could post to the live bot. Tests that need
// either variable set it themselves, pointing at temp files and httptest
// servers.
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
