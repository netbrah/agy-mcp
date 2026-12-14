package main

import (
	"os"
	"testing"
)

// TestEnvGuardUnsetsHookVars fails if TestMain (main_test.go) stops clearing
// the bot hook variables while the environment running the tests has them set.
func TestEnvGuardUnsetsHookVars(t *testing.T) {
	for _, k := range []string{"AGY_BOT_HOOK_ENV", "AGY_BOT", "AGY_BOT_HOOK_FROM_ENV", "AGYBOT_JOB_DIR"} {
		if _, ok := os.LookupEnv(k); ok {
			t.Errorf("%s is set inside the tests", k)
		}
	}
}
