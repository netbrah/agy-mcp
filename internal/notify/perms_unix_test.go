//go:build unix

package notify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadEnvRejectsLooseMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bot.env")
	if err := os.WriteFile(path, []byte("WEBHOOK_URL=https://hooks.example/a\nWEBHOOK_SECRET=s\nBOT=b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadEnv(path)
	if err == nil || !strings.Contains(err.Error(), "mode 600") {
		t.Fatalf("LoadEnv = %v, want a mode 600 error", err)
	}
}

func TestResolveIdentityRejectsLooseMode(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".config", "agy-bot-hook", "alpha.env")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("BOT=alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveIdentity(home, func(k string) string {
		if k == EnvAgyBot {
			return "alpha"
		}
		return ""
	})
	if err == nil || !strings.Contains(err.Error(), "mode 600") {
		t.Fatalf("ResolveIdentity = %v, want a mode 600 error", err)
	}
}
