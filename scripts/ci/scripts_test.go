package ci_test

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCIScriptsExecutableAndSyntax(t *testing.T) {
	t.Parallel()

	scripts := []string{
		"./build-agent-release.sh",
		"./publish-agent-release.sh",
		"./test-agent-install-e2e.sh",
		"./test-agent-ping-netem.sh",
	}

	for _, script := range scripts {
		t.Run(script, func(t *testing.T) {
			t.Parallel()
			info, err := os.Stat(script)
			if err != nil {
				t.Fatalf("stat %s: %v", script, err)
			}
			if runtime.GOOS != "windows" && (info.Mode().Perm()&0o111) == 0 {
				t.Fatalf("%s must have executable permission bit set (mode=%04o)", script, info.Mode().Perm())
			}

			cmd := exec.Command("bash", "-n", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("bash -n %s failed: %v\n%s", script, err, string(out))
			}
		})
	}
}

func TestCIScriptsHelpFlag(t *testing.T) {
	t.Parallel()

	cases := []struct {
		script       string
		expectedText string
	}{
		{script: "./build-agent-release.sh", expectedText: "--version"},
		{script: "./publish-agent-release.sh", expectedText: "--tag"},
		{script: "./test-agent-install-e2e.sh", expectedText: "--release-port"},
		{script: "./test-agent-ping-netem.sh", expectedText: "--minutes"},
	}

	for _, tc := range cases {
		t.Run(tc.script, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command("bash", tc.script, "--help")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s --help exited with error: %v\n%s", tc.script, err, string(out))
			}
			if !strings.Contains(string(out), tc.expectedText) {
				t.Fatalf("%s --help output missing %q:\n%s", tc.script, tc.expectedText, string(out))
			}
		})
	}
}

func TestCIScriptsInputValidationFailures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		script string
		args   []string
		env    []string
	}{
		{
			name:   "build missing version",
			script: "./build-agent-release.sh",
			args:   nil,
		},
		{
			name:   "build version missing leading v",
			script: "./build-agent-release.sh",
			args:   []string{"--version", "0.1.0"},
		},
		{
			name:   "build version shell injection attempt",
			script: "./build-agent-release.sh",
			args:   []string{"--version", "v0.1.0;id"},
		},
		{
			name:   "build version multiline injection attempt",
			script: "./build-agent-release.sh",
			args:   []string{"--version", "v0.1.0\nv0.1.0"},
		},
		{
			name:   "build empty out-dir",
			script: "./build-agent-release.sh",
			args:   []string{"--version", "v0.1.0", "--out-dir", ""},
		},
		{
			name:   "build unknown option",
			script: "./build-agent-release.sh",
			args:   []string{"--version", "v0.1.0", "--unknown"},
		},
		{
			name:   "publish missing tag",
			script: "./publish-agent-release.sh",
			args:   nil,
		},
		{
			name:   "publish tag path traversal attempt",
			script: "./publish-agent-release.sh",
			args:   []string{"--tag", "v0.1.0/../evil"},
		},
		{
			name:   "publish unknown option",
			script: "./publish-agent-release.sh",
			args:   []string{"--tag", "v0.1.0", "--bogus"},
		},
		{
			name:   "e2e invalid version",
			script: "./test-agent-install-e2e.sh",
			args:   []string{"--version", "latest"},
		},
		{
			name:   "e2e invalid upgrade version",
			script: "./test-agent-install-e2e.sh",
			args:   []string{"--upgrade-version", "1.0.0"},
		},
		{
			name:   "e2e port out of range",
			script: "./test-agent-install-e2e.sh",
			args:   []string{"--panel-port", "70000"},
		},
		{
			name:   "e2e non-numeric release port",
			script: "./test-agent-install-e2e.sh",
			args:   []string{"--release-port", "abc"},
		},
		{
			name:   "e2e zero oauth port",
			script: "./test-agent-install-e2e.sh",
			args:   []string{"--oauth-port", "0"},
		},
		{
			name:   "e2e unknown option",
			script: "./test-agent-install-e2e.sh",
			args:   []string{"--not-a-flag"},
		},
		{
			name:   "netem missing options",
			script: "./test-agent-ping-netem.sh",
			args:   nil,
		},
		{
			name:   "netem minutes out of range",
			script: "./test-agent-ping-netem.sh",
			args:   []string{"--panel-url", "http://127.0.0.1", "--session-file", "f", "--machine-id", "m", "--minutes", "31"},
		},
		{
			name:   "netem unknown option",
			script: "./test-agent-ping-netem.sh",
			args:   []string{"--bogus"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command("bash", append([]string{tc.script}, tc.args...)...)
			cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, tc.env...)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("expected %s %v to fail with exit code 2, but exited 0:\n%s", tc.script, tc.args, string(out))
			}
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("expected *exec.ExitError for %s %v, got %v", tc.script, tc.args, err)
			}
			if exitErr.ExitCode() != 2 {
				t.Fatalf("expected %s %v to fail with exit code 2, got %d:\n%s", tc.script, tc.args, exitErr.ExitCode(), string(out))
			}
		})
	}
}

func TestBuildAndPublishAgentReleaseScripts(t *testing.T) {
	t.Parallel()

	outDir := filepath.Join(t.TempDir(), "release-out")
	testTag := "v0.1.0-test.1"

	// 1. Positive test: build-agent-release.sh exits 0 and builds valid linux/amd64 & linux/arm64 ELF binaries + checksums.txt.
	buildCmd := exec.Command("bash", "./build-agent-release.sh", "--version", testTag, "--out-dir", outDir)
	buildOut, err := buildCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build-agent-release.sh failed: %v\n%s", err, string(buildOut))
	}

	expectedMachines := []struct {
		name    string
		machine elf.Machine
	}{
		{name: "nanako-agent-linux-amd64", machine: elf.EM_X86_64},
		{name: "nanako-agent-linux-arm64", machine: elf.EM_AARCH64},
	}

	actualDigests := make(map[string]string, 2)
	for _, exp := range expectedMachines {
		binPath := filepath.Join(outDir, exp.name)
		data, readErr := os.ReadFile(binPath)
		if readErr != nil {
			t.Fatalf("read built artifact %s: %v", binPath, readErr)
		}
		if len(data) == 0 {
			t.Fatalf("built artifact %s is empty", binPath)
		}
		if !bytes.Contains(data, []byte(testTag)) {
			t.Fatalf("built artifact %s does not embed injected version %q", exp.name, testTag)
		}

		ef, elfErr := elf.Open(binPath)
		if elfErr != nil {
			t.Fatalf("open ELF %s: %v", binPath, elfErr)
		}
		_ = ef.Close()
		if ef.Machine != exp.machine {
			t.Fatalf("%s ELF machine = %v, want %v", exp.name, ef.Machine, exp.machine)
		}

		sum := sha256.Sum256(data)
		actualDigests[exp.name] = hex.EncodeToString(sum[:])
	}

	checksumsBytes, err := os.ReadFile(filepath.Join(outDir, "checksums.txt"))
	if err != nil {
		t.Fatalf("read checksums.txt: %v", err)
	}
	wantChecksums := fmt.Sprintf(
		"%s  nanako-agent-linux-amd64\n%s  nanako-agent-linux-arm64\n",
		actualDigests["nanako-agent-linux-amd64"],
		actualDigests["nanako-agent-linux-arm64"],
	)
	if string(checksumsBytes) != wantChecksums {
		t.Fatalf("checksums.txt mismatch:\ngot:\n%s\nwant:\n%s", string(checksumsBytes), wantChecksums)
	}

	// Set up a stub gh CLI to test publish-agent-release.sh positive & overwrite-refusal branches.
	stubBinDir := t.TempDir()
	ghLogFile := filepath.Join(t.TempDir(), "gh.log")
	ghStubPath := filepath.Join(stubBinDir, "gh")
	ghStubScript := `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$FAKE_GH_LOG"
if [ "$1" = "release" ] && [ "$2" = "view" ]; then
  if [ "${FAKE_GH_RELEASE_EXISTS:-false}" = "true" ]; then
    echo '{"tagName":"'"$3"'"}'
    exit 0
  fi
  echo "release not found" >&2
  exit 1
fi
if [ "$1" = "release" ] && [ "$2" = "create" ]; then
  exit 0
fi
echo "unexpected gh invocation: $*" >&2
exit 99
`
	if err := os.WriteFile(ghStubPath, []byte(ghStubScript), 0o755); err != nil {
		t.Fatalf("write gh stub: %v", err)
	}

	basePath := stubBinDir + string(os.PathListSeparator) + os.Getenv("PATH")

	// 2. Positive test: stable tag v0.1.0 exits 0 and calls gh release create with --verify-tag --generate-notes (no --prerelease, no --clobber).
	pubCmd := exec.Command("bash", "./publish-agent-release.sh", "--tag", "v0.1.0", "--out-dir", outDir)
	pubCmd.Env = append(os.Environ(),
		"PATH="+basePath,
		"GH_TOKEN=test-token",
		"RELEASE_REPO=Nanako1900/NanakoMonitor",
		"RELEASE_TARGET=2f0d970000000000000000000000000000000000",
		"FAKE_GH_LOG="+ghLogFile,
		"FAKE_GH_RELEASE_EXISTS=false",
	)
	pubOut, err := pubCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("publish-agent-release.sh positive stable case failed: %v\n%s", err, string(pubOut))
	}
	logData, err := os.ReadFile(ghLogFile)
	if err != nil {
		t.Fatalf("read gh log: %v", err)
	}
	logStr := string(logData)
	if !strings.Contains(logStr, "release create v0.1.0") ||
		!strings.Contains(logStr, "--verify-tag") ||
		!strings.Contains(logStr, "--generate-notes") ||
		strings.Contains(logStr, "--prerelease") ||
		strings.Contains(logStr, "--clobber") {
		t.Fatalf("unexpected gh invocations for stable tag:\n%s", logStr)
	}

	// 3. Tag mismatch protection test: --tag differing from internal/version/version.go must exit 1 before calling gh.
	_ = os.Remove(ghLogFile)
	mismatchCmd := exec.Command("bash", "./publish-agent-release.sh", "--tag", "v0.2.0", "--out-dir", outDir)
	mismatchCmd.Env = append(os.Environ(),
		"PATH="+basePath,
		"GH_TOKEN=test-token",
		"RELEASE_REPO=Nanako1900/NanakoMonitor",
		"FAKE_GH_LOG="+ghLogFile,
		"FAKE_GH_RELEASE_EXISTS=false",
	)
	mismatchOut, err := mismatchCmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected publish-agent-release.sh to fail when --tag != internal/version/version.go, but exited 0:\n%s", string(mismatchOut))
	}
	var mismatchExit *exec.ExitError
	if !errors.As(err, &mismatchExit) || mismatchExit.ExitCode() != 1 {
		t.Fatalf("expected exit code 1 on version.go mismatch, got %v\n%s", err, string(mismatchOut))
	}
	if !strings.Contains(string(mismatchOut), "does not match Version 'v0.1.0' in internal/version/version.go") {
		t.Fatalf("expected mismatch reason in output, got:\n%s", string(mismatchOut))
	}
	if _, statErr := os.Stat(ghLogFile); !errors.Is(statErr, os.ErrNotExist) {
		ghCalls, _ := os.ReadFile(ghLogFile)
		t.Fatalf("gh must not be called when tag mismatches version.go, got calls:\n%s", string(ghCalls))
	}

	// 4. Positive test: prerelease tag matching internal/version/version.go passes --prerelease and exits 0.
	tempRepo := t.TempDir()
	if mkErr := os.MkdirAll(filepath.Join(tempRepo, "scripts", "ci"), 0o755); mkErr != nil {
		t.Fatalf("mkdir tempRepo scripts/ci: %v", mkErr)
	}
	if mkErr := os.MkdirAll(filepath.Join(tempRepo, "internal", "version"), 0o755); mkErr != nil {
		t.Fatalf("mkdir tempRepo internal/version: %v", mkErr)
	}
	pubScriptBytes, readErr := os.ReadFile("./publish-agent-release.sh")
	if readErr != nil {
		t.Fatalf("read publish-agent-release.sh: %v", readErr)
	}
	tempPubScript := filepath.Join(tempRepo, "scripts", "ci", "publish-agent-release.sh")
	if wErr := os.WriteFile(tempPubScript, pubScriptBytes, 0o755); wErr != nil {
		t.Fatalf("write temp publish script: %v", wErr)
	}
	tempVerGo := fmt.Sprintf("package version\n\nvar Version = %q\n", testTag)
	if wErr := os.WriteFile(filepath.Join(tempRepo, "internal", "version", "version.go"), []byte(tempVerGo), 0o644); wErr != nil {
		t.Fatalf("write temp version.go: %v", wErr)
	}

	_ = os.Remove(ghLogFile)
	preCmd := exec.Command("bash", tempPubScript, "--tag", testTag, "--out-dir", outDir)
	preCmd.Env = append(os.Environ(),
		"PATH="+basePath,
		"GH_TOKEN=test-token",
		"RELEASE_REPO=Nanako1900/NanakoMonitor",
		"FAKE_GH_LOG="+ghLogFile,
		"FAKE_GH_RELEASE_EXISTS=false",
	)
	if preOut, preErr := preCmd.CombinedOutput(); preErr != nil {
		t.Fatalf("publish-agent-release.sh prerelease matching version.go case failed: %v\n%s", preErr, string(preOut))
	}
	preLog, _ := os.ReadFile(ghLogFile)
	if !strings.Contains(string(preLog), "--prerelease") {
		t.Fatalf("expected --prerelease for tag %s, got:\n%s", testTag, string(preLog))
	}

	// 5. Overwrite protection test (NNK-23 review requirement): existing Release must fail with exit code 1 and never upload/clobber.
	_ = os.Remove(ghLogFile)
	existsCmd := exec.Command("bash", "./publish-agent-release.sh", "--tag", "v0.1.0", "--out-dir", outDir)
	existsCmd.Env = append(os.Environ(),
		"PATH="+basePath,
		"GH_TOKEN=test-token",
		"RELEASE_REPO=Nanako1900/NanakoMonitor",
		"FAKE_GH_LOG="+ghLogFile,
		"FAKE_GH_RELEASE_EXISTS=true",
	)
	existsOut, err := existsCmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected publish-agent-release.sh to fail when release already exists, but exited 0:\n%s", string(existsOut))
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("expected exit code 1 when release exists, got %v\n%s", err, string(existsOut))
	}
	existsLog, _ := os.ReadFile(ghLogFile)
	if strings.Contains(string(existsLog), "release create") || strings.Contains(string(existsLog), "release upload") {
		t.Fatalf("publish-agent-release.sh must not create or upload when release exists:\n%s", string(existsLog))
	}
}
