package hookscripts

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func assertPerm(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s perm = %#o, want %#o", path, got, want)
	}
}

func assertNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s not to exist, stat err = %v", path, err)
	}
}

func TestInstallFresh(t *testing.T) {
	root := t.TempDir()
	hooksFile := filepath.Join(root, "config", "hooks.json")
	dir := filepath.Join(root, "agy-bot-hook")

	res, err := Install(InstallOptions{
		HooksFile: hooksFile,
		Dir:       dir,
	})
	if err != nil {
		t.Fatalf("Install fresh: %v", err)
	}

	if res.HooksFile != hooksFile {
		t.Errorf("HooksFile = %q, want %q", res.HooksFile, hooksFile)
	}
	if res.Dir != dir {
		t.Errorf("Dir = %q, want %q", res.Dir, dir)
	}
	if res.BackupFile != "" {
		t.Errorf("BackupFile = %q, want empty on fresh install", res.BackupFile)
	}
	if res.EnvFile != "" || res.EnvCreated {
		t.Errorf("EnvFile=%q EnvCreated=%v, want empty/false when Bot is empty", res.EnvFile, res.EnvCreated)
	}
	if res.DryRun {
		t.Errorf("DryRun = true, want false")
	}

	notifyPath := filepath.Join(dir, NotifyScriptName)
	steerPath := filepath.Join(dir, SteerScriptName)
	wantScripts := []string{notifyPath, steerPath}
	if !slices.Equal(res.ScriptsWritten, wantScripts) {
		t.Errorf("ScriptsWritten = %v, want %v", res.ScriptsWritten, wantScripts)
	}

	assertPerm(t, dir, 0o700)
	assertPerm(t, filepath.Dir(hooksFile), 0o700)
	assertPerm(t, notifyPath, 0o755)
	assertPerm(t, steerPath, 0o755)
	assertPerm(t, hooksFile, 0o600)

	gotNotify, err := os.ReadFile(notifyPath)
	if err != nil {
		t.Fatalf("read notify.sh: %v", err)
	}
	if !bytes.Equal(gotNotify, Notify) {
		t.Errorf("notify.sh contents do not match embedded Notify")
	}
	gotSteer, err := os.ReadFile(steerPath)
	if err != nil {
		t.Fatalf("read steer.sh: %v", err)
	}
	if !bytes.Equal(gotSteer, Steer) {
		t.Errorf("steer.sh contents do not match embedded Steer")
	}

	gotHooks, err := os.ReadFile(hooksFile)
	if err != nil {
		t.Fatalf("read hooks.json: %v", err)
	}
	if string(gotHooks) != res.MergedHooksJSON {
		t.Errorf("hooks.json on disk differs from res.MergedHooksJSON")
	}
	if !strings.HasSuffix(res.MergedHooksJSON, "\n") {
		t.Errorf("MergedHooksJSON missing trailing newline")
	}

	var parsed map[string]map[string][]hookCommand
	if err := json.Unmarshal(gotHooks, &parsed); err != nil {
		t.Fatalf("unmarshal hooks.json: %v", err)
	}
	if len(parsed) != 2 {
		t.Fatalf("expected 2 top-level keys, got %d: %v", len(parsed), parsed)
	}

	notifyEntries := parsed[NotifyHookKey]["Stop"]
	if len(notifyEntries) != 1 ||
		notifyEntries[0].Type != "command" ||
		notifyEntries[0].Command != notifyPath ||
		notifyEntries[0].Timeout != NotifyTimeout {
		t.Errorf("unexpected %s entry: %+v", NotifyHookKey, parsed[NotifyHookKey])
	}

	steerEntries := parsed[SteerHookKey]["PreInvocation"]
	if len(steerEntries) != 1 ||
		steerEntries[0].Type != "command" ||
		steerEntries[0].Command != steerPath ||
		steerEntries[0].Timeout != SteerTimeout {
		t.Errorf("unexpected %s entry: %+v", SteerHookKey, parsed[SteerHookKey])
	}
}

func TestInstallMergeAndBackup(t *testing.T) {
	root := t.TempDir()
	hooksFile := filepath.Join(root, "hooks.json")
	dir := filepath.Join(root, "scripts")

	initial := `{
  "custom-user-hook": {
    "Stop": [
      {
        "type": "command",
        "command": "/usr/local/bin/custom.sh",
        "timeout": 30
      }
    ],
    "extra": true
  },
  "agy-sub-notify": {
    "Stop": [
      {
        "type": "command",
        "command": "/old/notify.sh",
        "timeout": 5
      }
    ]
  }
}
`
	if err := os.WriteFile(hooksFile, []byte(initial), 0o640); err != nil {
		t.Fatalf("seed hooks.json: %v", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(hooksFile, 0o640); err != nil {
			t.Fatalf("chmod seeded hooks.json: %v", err)
		}
	}

	res, err := Install(InstallOptions{
		HooksFile: hooksFile,
		Dir:       dir,
	})
	if err != nil {
		t.Fatalf("Install merge: %v", err)
	}

	if res.BackupFile == "" {
		t.Fatalf("expected BackupFile to be set when overwriting existing hooks.json")
	}
	if !strings.HasPrefix(res.BackupFile, hooksFile+".bak-") {
		t.Errorf("BackupFile = %q, want prefix %q", res.BackupFile, hooksFile+".bak-")
	}
	assertPerm(t, res.BackupFile, 0o600)
	assertPerm(t, hooksFile, 0o640)

	backupBytes, err := os.ReadFile(res.BackupFile)
	if err != nil {
		t.Fatalf("read backup file: %v", err)
	}
	if string(backupBytes) != initial {
		t.Errorf("backup contents mismatch:\ngot:\n%s\nwant:\n%s", string(backupBytes), initial)
	}

	mergedBytes, err := os.ReadFile(hooksFile)
	if err != nil {
		t.Fatalf("read merged hooks.json: %v", err)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(mergedBytes, &top); err != nil {
		t.Fatalf("unmarshal merged hooks.json: %v", err)
	}
	if len(top) != 3 {
		t.Fatalf("expected 3 top-level keys, got %d", len(top))
	}

	// Verify unrelated custom-user-hook was preserved intact.
	var custom map[string]any
	if err := json.Unmarshal(top["custom-user-hook"], &custom); err != nil {
		t.Fatalf("unmarshal custom-user-hook: %v", err)
	}
	if custom["extra"] != true {
		t.Errorf("custom-user-hook extra field lost: %+v", custom)
	}
	stops, ok := custom["Stop"].([]any)
	if !ok || len(stops) != 1 {
		t.Fatalf("custom-user-hook Stop lost: %+v", custom)
	}
	stopObj, ok := stops[0].(map[string]any)
	if !ok || stopObj["command"] != "/usr/local/bin/custom.sh" {
		t.Errorf("custom-user-hook command changed: %+v", stopObj)
	}

	// Verify agy-sub-notify was updated to the new dir and timeout.
	var notifyGroup notifyHookGroup
	if err := json.Unmarshal(top[NotifyHookKey], &notifyGroup); err != nil {
		t.Fatalf("unmarshal %s: %v", NotifyHookKey, err)
	}
	wantNotify := filepath.Join(dir, NotifyScriptName)
	if len(notifyGroup.Stop) != 1 || notifyGroup.Stop[0].Command != wantNotify || notifyGroup.Stop[0].Timeout != NotifyTimeout {
		t.Errorf("updated %s = %+v, want command=%q timeout=%d", NotifyHookKey, notifyGroup, wantNotify, NotifyTimeout)
	}
}

func TestInstallWhitespaceOnlyExistingFile(t *testing.T) {
	root := t.TempDir()
	hooksFile := filepath.Join(root, "hooks.json")
	dir := filepath.Join(root, "scripts")

	if err := os.WriteFile(hooksFile, []byte("  \n\t \n"), 0o600); err != nil {
		t.Fatalf("seed empty hooks.json: %v", err)
	}

	res, err := Install(InstallOptions{
		HooksFile: hooksFile,
		Dir:       dir,
	})
	if err != nil {
		t.Fatalf("Install on whitespace-only hooks.json: %v", err)
	}
	if res.BackupFile == "" {
		t.Errorf("expected backup of existing whitespace-only file")
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(res.MergedHooksJSON), &top); err != nil {
		t.Fatalf("unmarshal merged JSON: %v", err)
	}
	if _, ok := top[NotifyHookKey]; !ok {
		t.Errorf("missing %s in merged JSON", NotifyHookKey)
	}
	if _, ok := top[SteerHookKey]; !ok {
		t.Errorf("missing %s in merged JSON", SteerHookKey)
	}
}

func TestInstallIdempotent(t *testing.T) {
	root := t.TempDir()
	hooksFile := filepath.Join(root, "hooks.json")
	dir := filepath.Join(root, "scripts")

	if err := os.WriteFile(hooksFile, []byte(`{"zeta":{"Stop":[{"type":"command","command":"/bin/true"}]}}`), 0o600); err != nil {
		t.Fatalf("seed hooks.json: %v", err)
	}

	res1, err := Install(InstallOptions{HooksFile: hooksFile, Dir: dir})
	if err != nil {
		t.Fatalf("first Install: %v", err)
	}
	firstBytes, err := os.ReadFile(hooksFile)
	if err != nil {
		t.Fatalf("read hooks.json after first install: %v", err)
	}

	res2, err := Install(InstallOptions{HooksFile: hooksFile, Dir: dir})
	if err != nil {
		t.Fatalf("second Install: %v", err)
	}
	secondBytes, err := os.ReadFile(hooksFile)
	if err != nil {
		t.Fatalf("read hooks.json after second install: %v", err)
	}

	if !bytes.Equal(firstBytes, secondBytes) {
		t.Fatalf("hooks.json changed between first and second install:\nfirst:\n%s\nsecond:\n%s", firstBytes, secondBytes)
	}
	if res1.MergedHooksJSON != res2.MergedHooksJSON {
		t.Fatalf("MergedHooksJSON differs between first and second install")
	}
}

func TestInstallRerunWritesNoBackup(t *testing.T) {
	root := t.TempDir()
	hooksFile := filepath.Join(root, "hooks.json")
	dir := filepath.Join(root, "scripts")
	if err := os.WriteFile(hooksFile, []byte("{"+string(rune(34))+"zeta"+string(rune(34))+":{}}"), 0o600); err != nil {
		t.Fatalf("seed hooks.json: %v", err)
	}
	res1, err := Install(InstallOptions{HooksFile: hooksFile, Dir: dir})
	if err != nil {
		t.Fatalf("first Install: %v", err)
	}
	if res1.BackupFile == "" {
		t.Fatalf("first Install should back up the changed hooks.json")
	}
	res2, err := Install(InstallOptions{HooksFile: hooksFile, Dir: dir})
	if err != nil {
		t.Fatalf("second Install: %v", err)
	}
	if res2.BackupFile != "" {
		t.Fatalf("second Install wrote backup %q, want none when hooks.json is unchanged", res2.BackupFile)
	}
	baks, _ := filepath.Glob(hooksFile + ".bak-*")
	if len(baks) != 1 {
		t.Fatalf("backup files = %d, want 1", len(baks))
	}
	for _, name := range []string{NotifyScriptName, SteerScriptName} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("script %s missing after rerun: %v", name, err)
		}
	}
}

func TestInstallDryRun(t *testing.T) {
	t.Run("fresh", func(t *testing.T) {
		root := t.TempDir()
		hooksFile := filepath.Join(root, "nested", "hooks.json")
		dir := filepath.Join(root, "scripts")

		res, err := Install(InstallOptions{
			Bot:       "grok-main",
			HooksFile: hooksFile,
			Dir:       dir,
			DryRun:    true,
		})
		if err != nil {
			t.Fatalf("Install dry-run: %v", err)
		}

		if !res.DryRun {
			t.Errorf("DryRun = false, want true")
		}
		if res.HooksFile != hooksFile || res.Dir != dir {
			t.Errorf("paths = (%q, %q), want (%q, %q)", res.HooksFile, res.Dir, hooksFile, dir)
		}
		wantEnv := filepath.Join(dir, "grok-main.env")
		if res.EnvFile != wantEnv {
			t.Errorf("EnvFile = %q, want %q", res.EnvFile, wantEnv)
		}
		if res.EnvCreated {
			t.Errorf("EnvCreated = true on dry-run, want false")
		}
		if len(res.ScriptsWritten) != 0 || res.BackupFile != "" {
			t.Errorf("unexpected writes reported on dry-run: scripts=%v backup=%q", res.ScriptsWritten, res.BackupFile)
		}
		if !strings.Contains(res.MergedHooksJSON, NotifyHookKey) || !strings.Contains(res.MergedHooksJSON, SteerHookKey) {
			t.Errorf("MergedHooksJSON missing hook keys: %s", res.MergedHooksJSON)
		}

		assertNotExist(t, dir)
		assertNotExist(t, filepath.Dir(hooksFile))
		assertNotExist(t, hooksFile)
		assertNotExist(t, wantEnv)
	})

	t.Run("existing_hooks_untouched", func(t *testing.T) {
		root := t.TempDir()
		hooksFile := filepath.Join(root, "hooks.json")
		dir := filepath.Join(root, "scripts")
		orig := `{"keep-me":{"Stop":[]}}`
		if err := os.WriteFile(hooksFile, []byte(orig), 0o600); err != nil {
			t.Fatalf("seed hooks.json: %v", err)
		}

		res, err := Install(InstallOptions{
			HooksFile: hooksFile,
			Dir:       dir,
			DryRun:    true,
		})
		if err != nil {
			t.Fatalf("Install dry-run on existing file: %v", err)
		}
		if !strings.Contains(res.MergedHooksJSON, "keep-me") {
			t.Errorf("dry-run MergedHooksJSON dropped existing entry: %s", res.MergedHooksJSON)
		}

		after, err := os.ReadFile(hooksFile)
		if err != nil {
			t.Fatalf("read hooks.json: %v", err)
		}
		if string(after) != orig {
			t.Errorf("dry-run modified existing hooks.json: got %q, want %q", string(after), orig)
		}
		assertNotExist(t, dir)

		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatalf("readdir root: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "hooks.json" {
			t.Errorf("dry-run created extra files in root: %v", entries)
		}
	})
}

func TestInstallBotEnvFile(t *testing.T) {
	root := t.TempDir()
	hooksFile := filepath.Join(root, "hooks.json")
	dir := filepath.Join(root, "scripts")

	res1, err := Install(InstallOptions{
		Bot:       "bot_1.prod-a",
		HooksFile: hooksFile,
		Dir:       dir,
	})
	if err != nil {
		t.Fatalf("Install with bot: %v", err)
	}

	wantEnvPath := filepath.Join(dir, "bot_1.prod-a.env")
	if res1.EnvFile != wantEnvPath {
		t.Fatalf("EnvFile = %q, want %q", res1.EnvFile, wantEnvPath)
	}
	if !res1.EnvCreated {
		t.Fatalf("EnvCreated = false on first install, want true")
	}
	assertPerm(t, wantEnvPath, 0o600)

	gotEnv, err := os.ReadFile(wantEnvPath)
	if err != nil {
		t.Fatalf("read env file: %v", err)
	}
	wantContent := "WEBHOOK_URL=\nWEBHOOK_SECRET=\nBOT=bot_1.prod-a\n"
	if string(gotEnv) != wantContent {
		t.Errorf("env file content = %q, want %q", string(gotEnv), wantContent)
	}

	// Simulate owner populating secrets; re-running Install must not overwrite
	// the file or leak secrets into InstallResult JSON.
	secretContent := "WEBHOOK_URL=https://example.invalid/hook\nWEBHOOK_SECRET=top-secret-value-999\nBOT=bot_1.prod-a\n"
	if err := os.WriteFile(wantEnvPath, []byte(secretContent), 0o600); err != nil {
		t.Fatalf("write populated env file: %v", err)
	}

	res2, err := Install(InstallOptions{
		Bot:       "bot_1.prod-a",
		HooksFile: hooksFile,
		Dir:       dir,
	})
	if err != nil {
		t.Fatalf("second Install with existing env: %v", err)
	}
	if res2.EnvFile != wantEnvPath {
		t.Errorf("second EnvFile = %q, want %q", res2.EnvFile, wantEnvPath)
	}
	if res2.EnvCreated {
		t.Errorf("second EnvCreated = true, want false when env file already exists")
	}

	afterEnv, err := os.ReadFile(wantEnvPath)
	if err != nil {
		t.Fatalf("read env file after second install: %v", err)
	}
	if string(afterEnv) != secretContent {
		t.Fatalf("existing env file was overwritten: got %q, want %q", string(afterEnv), secretContent)
	}

	resJSON, err := json.Marshal(res2)
	if err != nil {
		t.Fatalf("marshal InstallResult: %v", err)
	}
	if strings.Contains(string(resJSON), "top-secret-value-999") {
		t.Fatalf("InstallResult JSON leaked secret: %s", string(resJSON))
	}
}

func TestInstallInvalidBotName(t *testing.T) {
	badNames := []string{
		".",
		"..",
		"../evil",
		"a..b",
		"foo/bar",
		`foo\bar`,
		"bot name",
		"bot\tname",
		"bot\nname",
		"bot\x00name",
		"bot$name",
	}

	for _, name := range badNames {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			hooksFile := filepath.Join(root, "hooks.json")
			dir := filepath.Join(root, "scripts")

			if _, err := Install(InstallOptions{
				Bot:       name,
				HooksFile: hooksFile,
				Dir:       dir,
			}); err == nil {
				t.Fatalf("Install(%q) succeeded, want error", name)
			}

			assertNotExist(t, hooksFile)
			assertNotExist(t, dir)

			if _, err := Install(InstallOptions{
				Bot:       name,
				HooksFile: hooksFile,
				Dir:       dir,
				DryRun:    true,
			}); err == nil {
				t.Fatalf("Install dry-run (%q) succeeded, want error", name)
			}
		})
	}
}

func TestInstallInvalidExistingHooksJSON(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"malformed", `{"broken": `},
		{"array", `[1, 2, 3]`},
		{"null", `null`},
		{"string", `"hello"`},
		{"number", `42`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			hooksFile := filepath.Join(root, "hooks.json")
			dir := filepath.Join(root, "scripts")

			if err := os.WriteFile(hooksFile, []byte(tc.content), 0o600); err != nil {
				t.Fatalf("seed invalid hooks.json: %v", err)
			}

			if _, err := Install(InstallOptions{
				HooksFile: hooksFile,
				Dir:       dir,
			}); err == nil {
				t.Fatalf("Install on %s hooks.json succeeded, want error", tc.name)
			}

			// Existing file must remain untouched and no scripts dir or backup created.
			got, err := os.ReadFile(hooksFile)
			if err != nil {
				t.Fatalf("read hooks.json: %v", err)
			}
			if string(got) != tc.content {
				t.Errorf("invalid hooks.json was modified: got %q, want %q", string(got), tc.content)
			}
			assertNotExist(t, dir)

			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatalf("readdir root: %v", err)
			}
			if len(entries) != 1 {
				t.Errorf("expected no backup or extra files, found %d entries", len(entries))
			}
		})
	}
}

func TestDefaultPathsAndTildeExpansion(t *testing.T) {
	fakeHome := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", fakeHome)
	} else {
		t.Setenv("HOME", fakeHome)
	}

	hooksFile, dir, err := DefaultPaths()
	if err != nil {
		t.Fatalf("DefaultPaths: %v", err)
	}
	wantHooks := filepath.Join(fakeHome, ".gemini", "config", "hooks.json")
	wantDir := filepath.Join(fakeHome, ".config", "agy-bot-hook")
	if hooksFile != wantHooks {
		t.Errorf("DefaultPaths hooksFile = %q, want %q", hooksFile, wantHooks)
	}
	if dir != wantDir {
		t.Errorf("DefaultPaths dir = %q, want %q", dir, wantDir)
	}

	res, err := Install(InstallOptions{
		HooksFile: "~/custom/hooks.json",
		Dir:       "~/custom/hooks-dir",
		DryRun:    true,
	})
	if err != nil {
		t.Fatalf("Install tilde dry-run: %v", err)
	}
	if res.HooksFile != filepath.Join(fakeHome, "custom", "hooks.json") {
		t.Errorf("expanded HooksFile = %q, want under fakeHome", res.HooksFile)
	}
	if res.Dir != filepath.Join(fakeHome, "custom", "hooks-dir") {
		t.Errorf("expanded Dir = %q, want under fakeHome", res.Dir)
	}

	defRes, err := Install(InstallOptions{DryRun: true})
	if err != nil {
		t.Fatalf("Install default paths dry-run: %v", err)
	}
	if defRes.HooksFile != wantHooks || defRes.Dir != wantDir {
		t.Errorf("default paths = (%q, %q), want (%q, %q)", defRes.HooksFile, defRes.Dir, wantHooks, wantDir)
	}
}
