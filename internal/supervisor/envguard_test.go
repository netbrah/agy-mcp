package supervisor

import (
	"os"
	"testing"
)

// TestMain drops the bot hook variables before any test runs. The supervisor
// starts agy with config.AgyEnv(os.Environ()) plus AGYBOT_JOB_DIR, so a test
// supervisor would otherwise hand the owner's real AGY_BOT_HOOK_ENV (the live
// webhook URL and secret) to whatever it spawns, and a hook could post to the
// live bot. Tests that need either variable set it themselves, pointing at temp
// files and httptest servers.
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
