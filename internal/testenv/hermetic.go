// Package testenv makes a test binary credential-hermetic.
//
// # WHY THIS EXISTS
//
// This repository's tests shell out to real git and, through the SCM layer, to
// forge CLIs. Before this package, every one of those processes inherited the
// developer's ambient environment: the real HOME, the real global gitconfig
// with the real credential helper (Keychain / Git Credential Manager / Vault),
// the real ~/.config/gh/hosts.yml and ~/.config/glab-cli/config.yml that
// internal/scm reads directly for provider detection, the real GH_TOKEN, the
// real SSH agent, and the real gh on PATH.
//
// The consequences were not theoretical. A `go test ./...` run raised live
// credential approval prompts on the developer's machine, and the denials came
// back to the suite as ordinary failures - so a test could be reported as
// broken when the only thing that happened was that a human declined to hand a
// unit test a production token. Worse, an approval would have let a test reach
// a real forge with real credentials.
//
// # THE CONTRACT
//
// Hermetic makes it impossible for the calling test process, or any descendant
// it spawns, to discover or request a real credential:
//
//   - a fresh test-owned HOME, with XDG_CONFIG_HOME, XDG_CACHE_HOME,
//     XDG_DATA_HOME, GH_CONFIG_DIR, and GLAB_CONFIG_DIR beneath it, so no
//     real credential store is even addressable;
//   - a test-owned global gitconfig (GIT_CONFIG_GLOBAL) plus
//     GIT_CONFIG_NOSYSTEM=1, so the host's gitconfig and its credential
//     helpers are ignored;
//   - a test-owned credential helper that answers `quit=1` - it returns no
//     credential AND tells git to stop consulting further helpers, so it can
//     never delegate to the system, Keychain, GCM, or Vault;
//   - GIT_TERMINAL_PROMPT=0 and non-interactive GIT_ASKPASS / SSH_ASKPASS
//     fakes, plus batch-mode SSH with no agent, so no interactive path exists;
//   - every ambient forge token cleared;
//   - a deny-shim directory FIRST on PATH, so a test that resolves `gh`,
//     `glab`, `gh-axi`, `vault`, or a `git-credential-*` helper by name hits a
//     shim that fails loudly instead of the host's real, authenticated binary.
//     Tests that need forge behavior prepend their own fixture directory, so
//     their fake still wins; the shim only catches accidental host resolution.
//
// git itself is deliberately left resolvable: the suite genuinely needs it, and
// with an isolated HOME, an isolated gitconfig, a quitting credential helper,
// and no askpass, a real git can no longer obtain a credential.
//
// # WHAT IT DELIBERATELY DOES NOT TOUCH
//
// ANTHROPIC_API_KEY is never read, written, or unset here. Nothing in this
// repository's production code reads it, and the operator's standing rule is
// that it is not to be touched.
//
// # USAGE
//
// Call it from TestMain, before m.Run, in every package whose tests can execute
// git, a forge CLI, the daemon, or an agent:
//
//	func TestMain(m *testing.M) {
//	    defer testenv.MustHermetic()()
//	    os.Exit(m.Run())
//	}
//
// Packages whose TestMain also dispatches helper subprocesses must do that
// dispatch FIRST, so a helper process is not re-isolated on top of the
// environment its parent already handed it.
package testenv

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// rootEnv marks a process whose environment is already hermetic. A test that
// re-executes the test binary as a helper inherits the parent's isolation
// instead of building a second, divergent one.
const rootEnv = "NM_TESTENV_ROOT"

// DenyShimEnv names the marker a deny shim reports when it is executed. A test
// can look for it to prove the host binary was not the one that ran.
const DenyShimEnv = "NM_TESTENV_DENIED_COMMAND"

// deniedCommands are the executables that carry, broker, or unlock real
// credentials. They are shimmed rather than removed from PATH so an accidental
// host resolution fails loudly and identifiably instead of silently succeeding
// against a real forge.
//
// Agent CLIs (claude, codex, pi, ...) are deliberately NOT shimmed: agent
// availability is resolved through exec.LookPath by production code under test,
// and planting shims would make every agent look installed and change what those
// tests are actually asserting. No test invokes a real agent; the e2e suite uses
// its own fake-agent binary.
var deniedCommands = []string{
	"gh",
	"gh-axi",
	"glab",
	"tea",
	"vault",
	"op",
	"git-credential-manager",
	"git-credential-manager-core",
	"git-credential-osxkeychain",
	"git-credential-libsecret",
	"git-credential-store",
	"git-credential-cache",
	"git-credential-wincred",
}

// clearedEnv are the ambient variables that hand a process a real credential,
// a real credential store, or a real identity. They are removed outright rather
// than overwritten, so a client that distinguishes "empty" from "unset" also
// sees nothing.
var clearedEnv = []string{
	// GitHub clients.
	"GH_TOKEN",
	"GITHUB_TOKEN",
	"GH_ENTERPRISE_TOKEN",
	"GITHUB_ENTERPRISE_TOKEN",
	"GH_HOST",
	// GitLab clients.
	"GLAB_TOKEN",
	"GITLAB_TOKEN",
	"GITLAB_ACCESS_TOKEN",
	// Bitbucket / Azure DevOps.
	"BITBUCKET_TOKEN",
	"BITBUCKET_USERNAME",
	"BITBUCKET_APP_PASSWORD",
	"AZURE_DEVOPS_EXT_PAT",
	"SYSTEM_ACCESSTOKEN",
	// Generic credential brokers.
	"VAULT_TOKEN",
	"VAULT_ADDR",
	// Ambient identity and interactive unlock paths.
	"SSH_AUTH_SOCK",
	"GIT_ASKPASS_REQUIRE",
	"GPG_TTY",
	// Agent-harness git-config injection (issue #362). A harness passes
	// safe.bareRepository=explicit this way; a test that wants it re-sets it
	// with t.Setenv.
	"GIT_CONFIG_COUNT",
}

// MustHermetic is the TestMain one-liner form of Hermetic. It aborts the test
// binary if the environment cannot be made hermetic, because continuing would
// run the suite against real credentials - exactly what this package exists to
// prevent.
func MustHermetic() func() {
	cleanup, err := Hermetic()
	if err != nil {
		fmt.Fprintf(os.Stderr, "testenv: refusing to run tests without a hermetic credential environment: %v\n", err)
		os.Exit(1)
	}
	return cleanup
}

// Hermetic installs the credential-hermetic environment into the current
// process and returns a cleanup function. It is safe to call more than once
// per process: a process that is already hermetic keeps the environment it has
// and gets a no-op cleanup.
func Hermetic() (func(), error) {
	if existing := os.Getenv(rootEnv); existing != "" {
		if info, err := os.Stat(existing); err == nil && info.IsDir() {
			return func() {}, nil
		}
	}

	root, err := os.MkdirTemp("", "nm-testenv-")
	if err != nil {
		return nil, fmt.Errorf("create hermetic root: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(root) }

	if err := install(root); err != nil {
		cleanup()
		return nil, err
	}
	return cleanup, nil
}

// Root returns the hermetic root of the current process, or "" when the
// process is not hermetic.
func Root() string { return os.Getenv(rootEnv) }

// Home returns the isolated HOME of the current process, or "" when the
// process is not hermetic.
func Home() string {
	root := Root()
	if root == "" {
		return ""
	}
	return filepath.Join(root, "home")
}

func install(root string) error {
	home := filepath.Join(root, "home")
	config := filepath.Join(home, ".config")
	shims := filepath.Join(root, "deny-bin")
	for _, dir := range []string{home, config, shims} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}

	helper, err := writeCredentialHelper(root)
	if err != nil {
		return err
	}
	askpass, err := writeAskpass(root)
	if err != nil {
		return err
	}
	gitconfig := filepath.Join(root, "gitconfig")
	if err := writeGitConfig(gitconfig, helper); err != nil {
		return err
	}
	if err := writeDenyShims(shims); err != nil {
		return err
	}

	// Ambient git-config injection uses GIT_CONFIG_COUNT plus an indexed pair
	// per entry; clearing only the count would leave the pairs behind for a
	// child that sets its own count.
	clearIndexedGitConfig()
	for _, key := range clearedEnv {
		if err := os.Unsetenv(key); err != nil {
			return fmt.Errorf("unset %s: %w", key, err)
		}
	}

	set := map[string]string{
		rootEnv: root,

		"HOME":                home,
		"XDG_CONFIG_HOME":     config,
		"XDG_CACHE_HOME":      filepath.Join(home, ".cache"),
		"XDG_DATA_HOME":       filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME":      filepath.Join(home, ".local", "state"),
		"GH_CONFIG_DIR":       filepath.Join(config, "gh"),
		"GLAB_CONFIG_DIR":     filepath.Join(config, "glab-cli"),
		"CODEX_HOME":          filepath.Join(home, ".codex"),
		"GIT_CONFIG_GLOBAL":   gitconfig,
		"GIT_CONFIG_SYSTEM":   filepath.Join(root, "gitconfig-system-none"),
		"GIT_CONFIG_NOSYSTEM": "1",

		// No interactive path may exist, on any layer.
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_ASKPASS":         askpass,
		"SSH_ASKPASS":         askpass,
		"SSH_ASKPASS_REQUIRE": "never",
		"GCM_INTERACTIVE":     "never",
		"GIT_SSH_COMMAND": "ssh -o BatchMode=yes -o PasswordAuthentication=no " +
			"-o KbdInteractiveAuthentication=no -o PreferredAuthentications=publickey " +
			"-o IdentityAgent=none -o StrictHostKeyChecking=yes",
	}
	if runtime.GOOS == "windows" {
		// Windows resolves the user profile from USERPROFILE, and Go's
		// os.UserHomeDir follows it there.
		set["USERPROFILE"] = home
	}
	for key, value := range set {
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("set %s: %w", key, err)
		}
	}

	return prependPath(shims)
}

// clearIndexedGitConfig removes GIT_CONFIG_KEY_n / GIT_CONFIG_VALUE_n pairs
// left by an agent harness. The count is cleared separately with the rest of
// the ambient variables.
func clearIndexedGitConfig() {
	count, err := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	if err != nil || count < 0 {
		count = 0
	}
	// Scan a fixed window past the declared count too: a harness that lowered
	// the count leaves higher-indexed pairs in place for a child to pick up.
	for i := 0; i < count+16; i++ {
		_ = os.Unsetenv(fmt.Sprintf("GIT_CONFIG_KEY_%d", i))
		_ = os.Unsetenv(fmt.Sprintf("GIT_CONFIG_VALUE_%d", i))
	}
}

func prependPath(dir string) error {
	path := os.Getenv("PATH")
	if path == "" {
		return os.Setenv("PATH", dir)
	}
	return os.Setenv("PATH", dir+string(os.PathListSeparator)+path)
}

// writeGitConfig writes the only global gitconfig the suite may see. The
// credential.helper list is reset to empty first, which discards anything the
// system or a parent tried to contribute, and then set to the quitting helper.
func writeGitConfig(path, helper string) error {
	body := fmt.Sprintf(`# Generated by internal/testenv. The test suite must never reach a real
# credential store; see that package's doc comment.
[user]
	name = no-mistakes tests
	email = tests@no-mistakes.invalid
[credential]
	helper =
	helper = !%q
[credential "https://github.com"]
	helper =
	helper = !%q
[protocol]
	allow = always
`, helper, helper)
	return os.WriteFile(path, []byte(body), 0o600)
}

// writeCredentialHelper writes a helper that answers `quit=1`. That is git's
// documented instruction to stop asking: no further helper is consulted and no
// terminal prompt follows, so the helper can neither return a credential nor
// delegate to one.
func writeCredentialHelper(root string) (string, error) {
	return writeScript(root, "nm-no-credentials", `# Refuse, and tell git to stop looking. Never delegates.
if [ "$1" = "get" ]; then
	printf 'quit=1\n'
fi
exit 0
`, `@echo off
if "%1"=="get" echo quit=1
exit /b 0
`)
}

// writeAskpass writes a non-interactive askpass that produces no secret and
// fails, so git and ssh treat the credential as unavailable instead of asking
// a human.
func writeAskpass(root string) (string, error) {
	return writeScript(root, "nm-no-askpass", `echo "no-mistakes tests run without credentials" >&2
exit 1
`, `@echo off
echo no-mistakes tests run without credentials 1>&2
exit /b 1
`)
}

func writeDenyShims(dir string) error {
	for _, name := range deniedCommands {
		body := fmt.Sprintf(`echo "%s: blocked by the hermetic test environment (internal/testenv); a test resolved the host binary instead of its own fixture" >&2
exit 127
`, name)
		batBody := fmt.Sprintf(`@echo off
echo %s: blocked by the hermetic test environment (internal/testenv) 1>&2
exit /b 127
`, name)
		if _, err := writeScriptAt(dir, name, body, batBody); err != nil {
			return err
		}
	}
	return nil
}

// writeScript writes an executable helper into <root>/bin and returns its path.
func writeScript(root, name, shBody, batBody string) (string, error) {
	dir := filepath.Join(root, "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", dir, err)
	}
	return writeScriptAt(dir, name, shBody, batBody)
}

func writeScriptAt(dir, name, shBody, batBody string) (string, error) {
	if runtime.GOOS == "windows" {
		path := filepath.Join(dir, name+".bat")
		if err := os.WriteFile(path, []byte(batBody), 0o700); err != nil {
			return "", fmt.Errorf("write %s: %w", path, err)
		}
		return path, nil
	}
	path := filepath.Join(dir, name)
	body := "#!/bin/sh\n" + shBody
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	return path, nil
}

// WriteScopedGitConfig writes a guarded global gitconfig into dir and returns
// its path, for a test harness that needs its OWN global git configuration.
//
// Why this exists: Hermetic points GIT_CONFIG_GLOBAL at one file for the whole
// test binary, which is correct for the credential boundary but wrong for a
// harness that writes per-test global settings with `git config --global`.
// Those writes would all land in the single shared file and leak between tests -
// the e2e harness registers `url.<file://tmp>.insteadOf` rewrites that way, and
// a stale rewrite from an earlier test points at a temp directory that no longer
// exists, so a later test's fetch fails.
//
// The returned config carries the same credential guard as the process-wide one,
// so scoping it per test never widens the boundary: the helper still answers
// quit=1 and never delegates.
func WriteScopedGitConfig(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", dir, err)
	}
	helper, err := writeCredentialHelper(dir)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "gitconfig")
	if err := writeGitConfig(path, helper); err != nil {
		return "", err
	}
	return path, nil
}

// PathWithoutShims is for the rare test that must observe the PATH the suite
// was started with. It exists so such a test states that intent explicitly
// rather than reaching for os.Getenv("PATH") and quietly losing the shims.
func PathWithoutShims() string {
	root := Root()
	if root == "" {
		return os.Getenv("PATH")
	}
	shims := filepath.Join(root, "deny-bin")
	parts := strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == shims {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, string(os.PathListSeparator))
}
