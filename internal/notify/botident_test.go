package notify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveIdentityFileAndFallback(t *testing.T) {
	home := t.TempDir()
	botEnv := filepath.Join(home, ".config", "agy-bot-hook", "alpha.env")
	if err := os.MkdirAll(filepath.Dir(botEnv), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(botEnv, []byte("WEBHOOK_URL=https://hooks.example/a\nWEBHOOK_SECRET=s\nBOT=alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("agy bot selects the mode 600 file", func(t *testing.T) {
		id, err := ResolveIdentity(home, func(k string) string {
			if k == EnvAgyBot {
				return "alpha"
			}
			return ""
		})
		if err != nil {
			t.Fatal(err)
		}
		if id.Path != botEnv || id.FromEnv {
			t.Fatalf("identity = %+v, want path %s", id, botEnv)
		}
	})

	t.Run("explicit path wins over agy bot", func(t *testing.T) {
		other := filepath.Join(t.TempDir(), "other.env")
		if err := os.WriteFile(other, []byte("BOT=other\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		id, err := ResolveIdentity(home, func(k string) string {
			switch k {
			case EnvHookFile:
				return other
			case EnvAgyBot:
				return "alpha"
			default:
				return ""
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if id.Path != other {
			t.Fatalf("path = %q, want %q", id.Path, other)
		}
	})

	t.Run("missing file falls back to env vars", func(t *testing.T) {
		id, err := ResolveIdentity(home, func(k string) string {
			switch k {
			case EnvAgyBot:
				return "beta"
			case "WEBHOOK_URL":
				return "https://hooks.example/b"
			case "WEBHOOK_SECRET":
				return "secret"
			default:
				return ""
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if id.Path != "" || !id.FromEnv {
			t.Fatalf("identity = %+v, want env fallback", id)
		}
		if id.Env.WebhookURL != "https://hooks.example/b" || id.Env.WebhookSecret != "secret" || id.Env.Bot != "beta" {
			t.Fatalf("env = %+v", id.Env)
		}
	})

	t.Run("missing file and no webhook url is not an error", func(t *testing.T) {
		id, err := ResolveIdentity(home, func(k string) string {
			if k == EnvAgyBot {
				return "gamma"
			}
			return ""
		})
		if err != nil {
			t.Fatal(err)
		}
		if id.Path != "" || id.FromEnv {
			t.Fatalf("identity = %+v, want empty", id)
		}
	})

	t.Run("ambient webhook url without agy bot is ignored", func(t *testing.T) {
		id, err := ResolveIdentity(home, func(k string) string {
			if k == "WEBHOOK_URL" {
				return "https://hooks.example/nope"
			}
			return ""
		})
		if err != nil {
			t.Fatal(err)
		}
		if id.Path != "" || id.FromEnv {
			t.Fatalf("identity = %+v, want empty", id)
		}
	})

	t.Run("unexpanded placeholder is unset", func(t *testing.T) {
		id, err := ResolveIdentity(home, func(k string) string {
			if k == EnvAgyBot {
				return "${AGY_BOT}"
			}
			return ""
		})
		if err != nil {
			t.Fatal(err)
		}
		if id.Path != "" || id.FromEnv {
			t.Fatalf("identity = %+v, want empty for an unexpanded placeholder", id)
		}
	})

	t.Run("path separator in bot name", func(t *testing.T) {
		_, err := ResolveIdentity(home, func(k string) string {
			if k == EnvAgyBot {
				return "a/b"
			}
			return ""
		})
		if err == nil || !strings.Contains(err.Error(), "single name") {
			t.Fatalf("err = %v, want a single-name error", err)
		}
	})
}

func TestApplyProcessIdentityExportsFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(home, ".config", "agy-bot-hook", "alpha.env")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("BOT=alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvAgyBot, "alpha")
	t.Setenv(EnvHookFile, "")
	t.Setenv(EnvHookFromProcess, "1")
	if err := ApplyProcessIdentity(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv(EnvHookFile); got != path {
		t.Fatalf("AGY_BOT_HOOK_ENV = %q, want %q", got, path)
	}
	if os.Getenv(EnvHookFromProcess) != "" {
		t.Fatalf("AGY_BOT_HOOK_FROM_ENV = %q, want unset", os.Getenv(EnvHookFromProcess))
	}
}

func TestEnvFromProcessDropsPlaceholders(t *testing.T) {
	t.Setenv("WEBHOOK_URL", "${WEBHOOK_URL}")
	t.Setenv("WEBHOOK_SECRET", "kept")
	t.Setenv("BOT", "")
	t.Setenv(EnvAgyBot, "zeta")
	got := EnvFromProcess()
	if got.WebhookURL != "" || got.WebhookSecret != "kept" || got.Bot != "zeta" {
		t.Fatalf("EnvFromProcess = %+v", got)
	}
}
