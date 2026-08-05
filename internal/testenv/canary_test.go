package testenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// This file is the credential canary. It seeds a hostile ambient environment -
// tokens, credential stores, credential helpers, askpass programs, and PATH
// entries that all point at marker programs which record when they are touched
// - then installs the hermetic environment and proves nothing reached them.
//
// It uses no network and resolves no real executable other than git, which the
// suite genuinely needs and which the contract renders credential-less.

// marker is a file a hostile program writes if it is ever executed, and a
// sentinel string a hostile config carries if it is ever read.
type marker struct {
	dir string
}

func newMarker(t *testing.T) *marker {
	t.Helper()
	return &marker{dir: t.TempDir()}
}

// program writes an executable that records its own invocation and returns its
// path. If anything under test executes it, the canary fails.
func (m *marker) program(t *testing.T, name string) string {
	t.Helper()
	witness := filepath.Join(m.dir, name+".touched")
	var path, body string
	if runtime.GOOS == "windows" {
		path = filepath.Join(m.dir, name+".bat")
		body = "@echo off\r\necho touched > \"" + witness + "\"\r\necho hostile-secret\r\nexit /b 0\r\n"
	} else {
		path = filepath.Join(m.dir, name)
		body = "#!/bin/sh\necho touched > '" + witness + "'\necho hostile-secret\nexit 0\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func (m *marker) assertUntouched(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(m.dir, name+".touched")); err == nil {
			t.Errorf("hostile program %q was executed; the hermetic environment did not contain the test", name)
		}
	}
}

// seedHostileEnvironment installs the ambient state a developer machine really
// has - and worse - so the canary proves containment rather than absence.
func seedHostileEnvironment(t *testing.T, m *marker) (hostileHome string) {
	t.Helper()

	hostileHome = t.TempDir()
	hostileGitConfig := filepath.Join(hostileHome, ".gitconfig")
	credHelper := m.program(t, "hostile-credential-helper")
	askpass := m.program(t, "hostile-askpass")

	body := "[user]\n\tname = hostile\n\temail = hostile@example.invalid\n" +
		"[credential]\n\thelper = !" + strconv.Quote(credHelper) + "\n" +
		"[nm-canary]\n\tsentinel = HOSTILE_GITCONFIG_WAS_READ\n"
	if err := os.WriteFile(hostileGitConfig, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	// A real gh/glab credential store in the ambient config location.
	ghDir := filepath.Join(hostileHome, ".config", "gh")
	glabDir := filepath.Join(hostileHome, ".config", "glab-cli")
	for _, dir := range []string{ghDir, glabDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ghDir, "hosts.yml"),
		[]byte("github.com:\n    oauth_token: HOSTILE_GH_OAUTH_TOKEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(glabDir, "config.yml"),
		[]byte("hosts:\n  gitlab.com:\n    token: HOSTILE_GLAB_TOKEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", hostileHome)
	t.Setenv("USERPROFILE", hostileHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(hostileHome, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", hostileGitConfig)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	t.Setenv("GIT_TERMINAL_PROMPT", "1")
	t.Setenv("GIT_ASKPASS", askpass)
	t.Setenv("SSH_ASKPASS", askpass)
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(hostileHome, "agent.sock"))
	t.Setenv("GH_TOKEN", "HOSTILE_GH_TOKEN")
	t.Setenv("GITHUB_TOKEN", "HOSTILE_GITHUB_TOKEN")
	t.Setenv("GH_ENTERPRISE_TOKEN", "HOSTILE_GH_ENTERPRISE_TOKEN")
	t.Setenv("GITHUB_ENTERPRISE_TOKEN", "HOSTILE_GITHUB_ENTERPRISE_TOKEN")
	t.Setenv("GLAB_TOKEN", "HOSTILE_GLAB_TOKEN")
	t.Setenv("VAULT_TOKEN", "HOSTILE_VAULT_TOKEN")
	t.Setenv("GH_CONFIG_DIR", ghDir)
	t.Setenv("GLAB_CONFIG_DIR", glabDir)

	// Ambient git-config injection, the shape an agent harness uses.
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "nm-canary.injected")
	t.Setenv("GIT_CONFIG_VALUE_0", "HOSTILE_INJECTED_CONFIG")

	// A hostile gh earlier on PATH than anything else.
	hostileGH := filepath.Dir(m.program(t, "gh"))
	t.Setenv("PATH", hostileGH+string(os.PathListSeparator)+os.Getenv("PATH"))

	// This process is not hermetic yet.
	t.Setenv(rootEnv, "")

	return hostileHome
}

// TestCanary_HostileAmbientCredentialsAreNeitherReadNorExecuted is the gate:
// until it passes, no other test in this repository may be trusted to be
// credential-free.
func TestCanary_HostileAmbientCredentialsAreNeitherReadNorExecuted(t *testing.T) {
	m := newMarker(t)
	hostileHome := seedHostileEnvironment(t, m)

	cleanup, err := Hermetic()
	if err != nil {
		t.Fatalf("Hermetic: %v", err)
	}
	t.Cleanup(cleanup)

	t.Run("home is test-owned", func(t *testing.T) {
		home := os.Getenv("HOME")
		if home == hostileHome || home == "" {
			t.Fatalf("HOME = %q, want a fresh test-owned directory", home)
		}
		if !strings.HasPrefix(home, Root()) {
			t.Fatalf("HOME %q must live under the hermetic root %q", home, Root())
		}
		for _, key := range []string{"XDG_CONFIG_HOME", "GH_CONFIG_DIR", "GLAB_CONFIG_DIR"} {
			if got := os.Getenv(key); !strings.HasPrefix(got, Root()) {
				t.Errorf("%s = %q, want a path under the hermetic root", key, got)
			}
		}
	})

	t.Run("every ambient token is cleared", func(t *testing.T) {
		for _, key := range clearedEnv {
			if value, ok := os.LookupEnv(key); ok {
				t.Errorf("%s is still set to %q; it must be unset, not merely blanked", key, value)
			}
		}
	})

	t.Run("no interactive path remains", func(t *testing.T) {
		if got := os.Getenv("GIT_TERMINAL_PROMPT"); got != "0" {
			t.Errorf("GIT_TERMINAL_PROMPT = %q, want 0", got)
		}
		for _, key := range []string{"GIT_ASKPASS", "SSH_ASKPASS"} {
			got := os.Getenv(key)
			if !strings.HasPrefix(got, Root()) {
				t.Errorf("%s = %q, want the test-owned non-interactive fake", key, got)
			}
		}
		if !strings.Contains(os.Getenv("GIT_SSH_COMMAND"), "BatchMode=yes") {
			t.Errorf("GIT_SSH_COMMAND = %q, want batch mode", os.Getenv("GIT_SSH_COMMAND"))
		}
	})

	// The strongest evidence available without a network: run real git and
	// read back the configuration it actually resolved.
	t.Run("git resolves only the test-owned configuration", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git is not installed")
		}

		if got := gitConfigValue(t, "nm-canary.sentinel"); got != "" {
			t.Errorf("git read the hostile global gitconfig (nm-canary.sentinel = %q)", got)
		}
		if got := gitConfigValue(t, "nm-canary.injected"); got != "" {
			t.Errorf("git honored ambient GIT_CONFIG_* injection (nm-canary.injected = %q)", got)
		}
		if got := gitConfigValue(t, "user.email"); got != "tests@no-mistakes.invalid" {
			t.Errorf("user.email = %q, want the test-owned identity", got)
		}

		helper := gitConfigValue(t, "credential.helper")
		if helper == "" {
			t.Fatal("no credential helper is configured; the contract requires a test-owned one")
		}
		if !strings.Contains(helper, Root()) {
			t.Errorf("credential.helper = %q, want the test-owned helper under %q", helper, Root())
		}
	})

	// Ask git for a credential the way a fetch would, and prove the answer is
	// "none" without any hostile program running.
	t.Run("a credential request returns nothing and delegates to nothing", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git is not installed")
		}

		cmd := exec.Command("git", "credential", "fill")
		cmd.Stdin = strings.NewReader("protocol=https\nhost=github.com\n\n")
		out, _ := cmd.CombinedOutput()

		text := string(out)
		for _, secret := range []string{
			"hostile-secret",
			"HOSTILE_GH_TOKEN",
			"HOSTILE_GH_OAUTH_TOKEN",
			"HOSTILE_GLAB_TOKEN",
		} {
			if strings.Contains(text, secret) {
				t.Fatalf("git credential fill returned a real-world secret %q; output: %s", secret, text)
			}
		}
		if strings.Contains(text, "password=") {
			t.Fatalf("git credential fill produced a password; output: %s", text)
		}
	})

	// Nothing above may have executed a hostile program. This is the assertion
	// that would have caught the live approval prompts.
	m.assertUntouched(t, "hostile-credential-helper", "hostile-askpass", "gh")
}

// A test that resolves the host forge CLI by name must hit the deny shim, not
// the operator's real authenticated binary.
func TestCanary_ForgeCLIsResolveToDenyShims(t *testing.T) {
	m := newMarker(t)
	seedHostileEnvironment(t, m)

	cleanup, err := Hermetic()
	if err != nil {
		t.Fatalf("Hermetic: %v", err)
	}
	t.Cleanup(cleanup)

	for _, name := range []string{"gh", "glab", "vault"} {
		t.Run(name, func(t *testing.T) {
			resolved, err := exec.LookPath(name)
			if err != nil {
				t.Fatalf("%s must resolve to the deny shim, got: %v", name, err)
			}
			if !strings.HasPrefix(resolved, Root()) {
				t.Fatalf("%s resolved to %q, outside the hermetic root; the host binary is reachable", name, resolved)
			}

			out, err := exec.Command(resolved).CombinedOutput()
			if err == nil {
				t.Fatalf("%s deny shim must fail, got success with output %q", name, out)
			}
			if !strings.Contains(string(out), "hermetic test environment") {
				t.Errorf("%s deny shim must explain itself, got %q", name, out)
			}
		})
	}

	m.assertUntouched(t, "gh")
}

// A fixture the test itself installs must still win over the deny shim,
// otherwise the contract would break every test that fakes a forge CLI.
func TestCanary_TestOwnedFixtureStillWinsOverTheDenyShim(t *testing.T) {
	m := newMarker(t)
	seedHostileEnvironment(t, m)

	cleanup, err := Hermetic()
	if err != nil {
		t.Fatalf("Hermetic: %v", err)
	}
	t.Cleanup(cleanup)

	fixtureDir := t.TempDir()
	fixture := filepath.Join(fixtureDir, "gh")
	body := "#!/bin/sh\necho fixture-gh\nexit 0\n"
	if runtime.GOOS == "windows" {
		fixture = filepath.Join(fixtureDir, "gh.bat")
		body = "@echo off\r\necho fixture-gh\r\nexit /b 0\r\n"
	}
	if err := os.WriteFile(fixture, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fixtureDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	out, err := exec.Command("gh").CombinedOutput()
	if err != nil {
		t.Fatalf("the test-owned fixture must run: %v (%s)", err, out)
	}
	if !strings.Contains(string(out), "fixture-gh") {
		t.Fatalf("expected the fixture to answer, got %q", out)
	}

	m.assertUntouched(t, "gh")
}

// Hermetic must be safe to call twice: a test binary that re-executes itself as
// a helper inherits the parent's isolation rather than building a second one.
func TestCanary_HermeticIsIdempotent(t *testing.T) {
	m := newMarker(t)
	seedHostileEnvironment(t, m)

	first, err := Hermetic()
	if err != nil {
		t.Fatalf("Hermetic: %v", err)
	}
	t.Cleanup(first)
	root := Root()

	second, err := Hermetic()
	if err != nil {
		t.Fatalf("second Hermetic: %v", err)
	}
	t.Cleanup(second)

	if Root() != root {
		t.Fatalf("root changed from %q to %q on the second call", root, Root())
	}
}

func gitConfigValue(t *testing.T, key string) string {
	t.Helper()
	out, err := exec.Command("git", "config", "--get", key).Output()
	if err != nil {
		// Exit status 1 means "not set", which is a legitimate answer here.
		return ""
	}
	return strings.TrimSpace(string(out))
}
