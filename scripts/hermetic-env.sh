#!/usr/bin/env bash
# Credential pre-guard for the repository's test entrypoints.
#
# internal/testenv is the AUTHORITATIVE owner of the hermetic contract: it runs
# inside every test binary, which is where subprocesses are actually spawned,
# and TestEveryTestPackageIsCredentialHermetic proves every package installs it.
#
# This file is the belt to that pair of braces. `go test` also runs a compiler,
# a linker, and the module loader as this shell's children, and a developer can
# always type `go test ./...` for a package before its TestMain has run. Clearing
# the obvious ambient credentials at the entrypoint means the blast radius of any
# gap is a missing token, never a live one.
#
# Deliberately NOT cleared: ANTHROPIC_API_KEY. Nothing in this repository's
# production code reads it, and the operator's standing rule is not to touch it.
#
# Source this file; do not execute it.

# No interactive credential path may exist anywhere in the process tree.
export GIT_TERMINAL_PROMPT=0
export GIT_CONFIG_NOSYSTEM=1
export SSH_ASKPASS_REQUIRE=never
export GCM_INTERACTIVE=never

# Ambient forge tokens. Unset rather than blanked, so a client that
# distinguishes "empty" from "absent" also sees nothing.
unset GH_TOKEN GITHUB_TOKEN GH_ENTERPRISE_TOKEN GITHUB_ENTERPRISE_TOKEN GH_HOST
unset GLAB_TOKEN GITLAB_TOKEN GITLAB_ACCESS_TOKEN
unset BITBUCKET_TOKEN BITBUCKET_USERNAME BITBUCKET_APP_PASSWORD
unset AZURE_DEVOPS_EXT_PAT SYSTEM_ACCESSTOKEN
unset VAULT_TOKEN VAULT_ADDR

# Ambient identity and harness-injected git configuration.
unset SSH_AUTH_SOCK GPG_TTY
if [[ -n "${GIT_CONFIG_COUNT:-}" ]]; then
  for ((i = 0; i < GIT_CONFIG_COUNT + 16; i++)); do
    unset "GIT_CONFIG_KEY_${i}" "GIT_CONFIG_VALUE_${i}"
  done
fi
unset GIT_CONFIG_COUNT
