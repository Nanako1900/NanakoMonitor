package ci_test

import (
	"os"
	"os/exec"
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
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command("bash", append([]string{tc.script}, tc.args...)...)
			cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, tc.env...)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("expected %s %v to fail, but exited 0:\n%s", tc.script, tc.args, string(out))
			}
		})
	}
}
