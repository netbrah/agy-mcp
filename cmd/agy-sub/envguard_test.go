package main

import (
	"os"
	"testing"
)

// TestMain drops the bot hook variables before any test runs. agy-sub starts
// jobs and installs hooks that read AGY_BOT_HOOK_ENV and AGYBOT_JOB_DIR (SPEC.md),
// so a test inheriting the owner's real values could start a job, or run a hook,
// that posts to the live bot. Tests that need either variable set it
// themselves, pointing at temp files and httptest servers.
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
