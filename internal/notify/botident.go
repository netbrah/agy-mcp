package notify

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

const (
	// EnvAgyBot is the per-bot name. Every install of the plugin sets its own
	// value. It selects ~/.config/agy-bot-hook/<AGY_BOT>.env.
	EnvAgyBot = "AGY_BOT"

	// EnvHookFile is the explicit env-file path. When set it wins over EnvAgyBot.
	EnvHookFile = "AGY_BOT_HOOK_ENV"

	// EnvHookFromProcess is "1" when no env file was selected and webhook
	// delivery should read WEBHOOK_URL, WEBHOOK_SECRET, and BOT from the
	// process environment. It is set only by ApplyProcessIdentity, never by a
	// caller that merely happens to have WEBHOOK_URL exported.
	EnvHookFromProcess = "AGY_BOT_HOOK_FROM_ENV"

	botHookDir = "agy-bot-hook"
)

// Identity is the per-bot webhook source for this process.
// Path is set when an env file is selected. FromEnv is set when AGY_BOT names
// a file that is not on disk and WEBHOOK_URL is present. Both empty means no
// webhook is configured, which is not an error.
type Identity struct {
	Path    string
	FromEnv bool
	Env     Env
}

// ResolveIdentity selects the per-bot webhook source.
//
// Order:
//  1. AGY_BOT_HOOK_ENV, when set, is the env file. It must exist and, on POSIX,
//     be mode 600.
//  2. Otherwise AGY_BOT names ~/.config/agy-bot-hook/<AGY_BOT>.env under home.
//     When that file exists it must be mode 600 and becomes the selected path.
//  3. When AGY_BOT is set and the file is absent, WEBHOOK_URL, WEBHOOK_SECRET,
//     and BOT (BOT defaults to AGY_BOT) are the fallback. They are not written
//     to disk.
//
// A value that is still an unexpanded ${NAME} placeholder is treated as unset,
// so a client that does not substitute plugin variables does not look for a
// file named ${AGY_BOT}.env. Ambient WEBHOOK_URL without AGY_BOT is ignored.
func ResolveIdentity(home string, getenv func(string) string) (Identity, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	hook := ignoreUnexpanded(getenv(EnvHookFile))
	bot := ignoreUnexpanded(getenv(EnvAgyBot))
	if hook != "" {
		if err := requireMode600(hook); err != nil {
			return Identity{}, err
		}
		return Identity{Path: hook}, nil
	}
	if bot == "" {
		return Identity{}, nil
	}
	if err := validateBotName(bot); err != nil {
		return Identity{}, err
	}
	if home == "" {
		return Identity{}, fmt.Errorf("AGY_BOT is %q but the home directory is unknown", bot)
	}
	path := filepath.Join(home, ".config", botHookDir, bot+".env")
	info, err := os.Stat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return Identity{}, fmt.Errorf("bot hook env %q must be a regular file", path)
		}
		if err := requireMode600(path); err != nil {
			return Identity{}, err
		}
		return Identity{Path: path}, nil
	}
	if !os.IsNotExist(err) {
		return Identity{}, fmt.Errorf("bot hook env %q: %w", path, err)
	}
	url := ignoreUnexpanded(getenv("WEBHOOK_URL"))
	if url == "" {
		return Identity{}, nil
	}
	name := ignoreUnexpanded(getenv("BOT"))
	if name == "" {
		name = bot
	}
	return Identity{
		FromEnv: true,
		Env: Env{
			WebhookURL:    url,
			WebhookSecret: ignoreUnexpanded(getenv("WEBHOOK_SECRET")),
			Bot:           name,
		},
	}, nil
}

// ApplyProcessIdentity resolves the per-bot webhook source and exports it for
// the rest of the process. A selected file is exported as AGY_BOT_HOOK_ENV.
// A fallback to environment variables sets AGY_BOT_HOOK_FROM_ENV=1 and BOT
// when BOT was empty. An env file that is not mode 600 returns an error and
// the caller must refuse to start.
func ApplyProcessIdentity() error {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	id, err := ResolveIdentity(home, os.Getenv)
	if err != nil {
		return err
	}
	if id.Path != "" {
		if err := os.Setenv(EnvHookFile, id.Path); err != nil {
			return err
		}
		return os.Unsetenv(EnvHookFromProcess)
	}
	if id.FromEnv {
		if err := os.Unsetenv(EnvHookFile); err != nil {
			return err
		}
		if err := os.Setenv(EnvHookFromProcess, "1"); err != nil {
			return err
		}
		if id.Env.Bot != "" && ignoreUnexpanded(os.Getenv("BOT")) == "" {
			if err := os.Setenv("BOT", id.Env.Bot); err != nil {
				return err
			}
		}
		return nil
	}
	return os.Unsetenv(EnvHookFromProcess)
}

// EnvFromProcess reads the fallback webhook settings. Unexpanded ${NAME}
// placeholders are dropped so they are never posted as a URL or a signing key.
func EnvFromProcess() Env {
	bot := ignoreUnexpanded(os.Getenv("BOT"))
	if bot == "" {
		bot = ignoreUnexpanded(os.Getenv(EnvAgyBot))
	}
	return Env{
		WebhookURL:    ignoreUnexpanded(os.Getenv("WEBHOOK_URL")),
		WebhookSecret: ignoreUnexpanded(os.Getenv("WEBHOOK_SECRET")),
		Bot:           bot,
	}
}

func validateBotName(bot string) error {
	if bot == "." || bot == ".." {
		return fmt.Errorf("AGY_BOT %q must be a single file name, not %q", bot, bot)
	}
	for _, r := range bot {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return fmt.Errorf("AGY_BOT %q must be a single name of letters, digits, '.', '_' or '-', not a path", bot)
		}
	}
	return nil
}

// ignoreUnexpanded trims space and treats a whole value of ${NAME} as unset.
func ignoreUnexpanded(v string) string {
	v = strings.TrimSpace(v)
	if len(v) < 4 || !strings.HasPrefix(v, "${") || !strings.HasSuffix(v, "}") {
		return v
	}
	inner := v[2 : len(v)-1]
	if inner == "" {
		return v
	}
	for _, r := range inner {
		if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return v
		}
	}
	return ""
}
