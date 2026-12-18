package scripts_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstallAndUninstallScriptsExecutableAndSyntax(t *testing.T) {
	t.Parallel()

	for _, script := range []string{"./install.sh", "./uninstall.sh"} {
		t.Run(script, func(t *testing.T) {
			t.Parallel()
			info, err := os.Stat(script)
			if err != nil {
				t.Fatalf("stat %s: %v", script, err)
			}
			if runtime.GOOS != "windows" && (info.Mode().Perm()&0o111) == 0 {
				t.Fatalf("%s must be executable (mode=%04o)", script, info.Mode().Perm())
			}

			cmd := exec.Command("sh", "-n", script)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("sh -n %s failed: %v\n%s", script, err, string(out))
			}
		})
	}
}

func TestSystemdUnitMatchesContractTemplate(t *testing.T) {
	t.Parallel()

	unitBytes, err := os.ReadFile("./nanako-agent.service")
	if err != nil {
		t.Fatalf("read nanako-agent.service: %v", err)
	}
	contractBytes, err := os.ReadFile(filepath.Join("..", "docs", "contracts", "agent-install.md"))
	if err != nil {
		t.Fatalf("read agent-install.md: %v", err)
	}

	unitStr := strings.TrimSpace(string(unitBytes))
	if !strings.Contains(string(contractBytes), unitStr) {
		t.Fatalf("scripts/nanako-agent.service does not match docs/contracts/agent-install.md §3.3:\n%s", unitStr)
	}
}

type scriptSandbox struct {
	t             *testing.T
	rootDir       string
	binDir        string
	systemctlLog  string
	osName        string
	uid           string
	arch          string
	hasSystemctl  bool
	hasSystemdRun bool
	hasCurl       bool
	hasSha256sum  bool
}

func newScriptSandbox(t *testing.T) *scriptSandbox {
	t.Helper()
	sb := &scriptSandbox{
		t:             t,
		rootDir:       filepath.Join(t.TempDir(), "rootfs"),
		binDir:        filepath.Join(t.TempDir(), "stub-bin"),
		systemctlLog:  filepath.Join(t.TempDir(), "systemctl.log"),
		osName:        "Linux",
		uid:           "0",
		arch:          "x86_64",
		hasSystemctl:  true,
		hasSystemdRun: true,
		hasCurl:       true,
		hasSha256sum:  true,
	}
	if err := os.MkdirAll(sb.binDir, 0o755); err != nil {
		t.Fatalf("mkdir stub-bin: %v", err)
	}
	if err := os.MkdirAll(sb.rootDir, 0o755); err != nil {
		t.Fatalf("mkdir rootfs: %v", err)
	}
	return sb
}

func (sb *scriptSandbox) materialize() string {
	sb.t.Helper()

	_ = os.RemoveAll(sb.binDir)
	if err := os.MkdirAll(sb.binDir, 0o755); err != nil {
		sb.t.Fatalf("recreate stub-bin: %v", err)
	}

	systemdRunDir := filepath.Join(sb.rootDir, "run", "systemd", "system")
	if sb.hasSystemdRun {
		if err := os.MkdirAll(systemdRunDir, 0o755); err != nil {
			sb.t.Fatalf("mkdir systemd run dir: %v", err)
		}
	} else {
		_ = os.RemoveAll(systemdRunDir)
	}

	writeStub := func(name, body string) {
		p := filepath.Join(sb.binDir, name)
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			sb.t.Fatalf("write stub %s: %v", name, err)
		}
	}

	// Symlink essential POSIX utilities into an isolated PATH so hiding curl/sha256sum/systemctl works reliably.
	essentialCmds := []string{
		"sh", "awk", "cat", "chmod", "cp", "grep", "mkdir", "mktemp", "mv", "printf", "rm", "tr",
	}
	for _, cmdName := range essentialCmds {
		realPath, err := exec.LookPath(cmdName)
		if err != nil {
			continue
		}
		_ = os.Symlink(realPath, filepath.Join(sb.binDir, cmdName))
	}

	writeStub("uname", fmt.Sprintf(`#!/bin/sh
case "${1:-}" in
  -s) printf '%%s\n' %q ;;
  -m) printf '%%s\n' %q ;;
  *) printf '%%s\n' %q ;;
esac
`, sb.osName, sb.arch, sb.osName))

	writeStub("id", fmt.Sprintf(`#!/bin/sh
if [ "${1:-}" = "-u" ]; then
  printf '%%s\n' %q
  exit 0
fi
exec /usr/bin/id "$@"
`, sb.uid))

	// No-op chown in unprivileged unit test sandbox while verifying root:root argument.
	writeStub("chown", `#!/bin/sh
if [ "$1" != "root:root" ]; then
  echo "unexpected chown owner: $1" >&2
  exit 1
fi
exit 0
`)

	if sb.hasSystemctl {
		writeStub("systemctl", fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "${1:-}" = "list-unit-files" ]; then
  if [ -f %q ]; then
    echo "nanako-agent.service enabled"
  fi
fi
exit 0
`, sb.systemctlLog, filepath.Join(sb.rootDir, "etc", "systemd", "system", "nanako-agent.service")))
	}

	if sb.hasCurl {
		realCurl, err := exec.LookPath("curl")
		if err != nil {
			sb.t.Fatalf("curl not found on host: %v", err)
		}
		_ = os.Symlink(realCurl, filepath.Join(sb.binDir, "curl"))
	}

	if sb.hasSha256sum {
		if realSha, err := exec.LookPath("sha256sum"); err == nil {
			_ = os.Symlink(realSha, filepath.Join(sb.binDir, "sha256sum"))
		} else if realShasum, err := exec.LookPath("shasum"); err == nil {
			writeStub("sha256sum", fmt.Sprintf("#!/bin/sh\nexec %q -a 256 \"$@\"\n", realShasum))
		} else {
			sb.t.Fatalf("neither sha256sum nor shasum found on host")
		}
	}

	return sb.binDir
}

func (sb *scriptSandbox) runViaShStdin(scriptPath string, args ...string) (stdout string, stderr string, exitCode int) {
	sb.t.Helper()
	pathEnv := sb.materialize()

	scriptBytes, err := os.ReadFile(scriptPath)
	if err != nil {
		sb.t.Fatalf("read %s: %v", scriptPath, err)
	}

	cmdArgs := append([]string{"-s", "--"}, args...)
	cmd := exec.Command("sh", cmdArgs...)
	cmd.Stdin = bytes.NewReader(scriptBytes)
	cmd.Env = []string{
		"PATH=" + pathEnv,
		"NANAKO_INSTALL_ROOT=" + sb.rootDir,
		"TMPDIR=" + os.TempDir(),
	}

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	runErr := cmd.Run()
	if runErr == nil {
		return outBuf.String(), errBuf.String(), 0
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		return outBuf.String(), errBuf.String(), exitErr.ExitCode()
	}
	sb.t.Fatalf("run %s failed unexpectedly: %v", scriptPath, runErr)
	return "", "", -1
}

func (sb *scriptSandbox) assertNoInstalledFiles() {
	sb.t.Helper()
	paths := []string{
		filepath.Join(sb.rootDir, "usr", "local", "bin", "nanako-agent"),
		filepath.Join(sb.rootDir, "etc", "nanako-monitor"),
		filepath.Join(sb.rootDir, "etc", "systemd", "system", "nanako-agent.service"),
	}
	for _, p := range paths {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			sb.t.Fatalf("expected %s not to exist after failed install, stat err=%v", p, err)
		}
	}
}

func TestInstallScriptPrecheckAndValidationBranches(t *testing.T) {
	t.Parallel()

	secretKey := "nm_SecretKeyMustNeverLeakToLogs1234567890ABCD"

	cases := []struct {
		name       string
		configure  func(sb *scriptSandbox)
		args       []string
		wantExit   int
		wantStderr string
	}{
		{
			name: "AC-18 non-Linux OS",
			configure: func(sb *scriptSandbox) {
				sb.osName = "Darwin"
			},
			args:       []string{"--server", "https://monitor.example.com", "--key", secretKey, "--version", "v0.1.0"},
			wantExit:   1,
			wantStderr: "错误:仅支持 Linux 系统(当前为 Darwin)。",
		},
		{
			name: "AC-18 non-root user",
			configure: func(sb *scriptSandbox) {
				sb.uid = "1000"
			},
			args:       []string{"--server", "https://monitor.example.com", "--key", secretKey, "--version", "v0.1.0"},
			wantExit:   1,
			wantStderr: "错误:请使用 root 用户执行安装命令。",
		},
		{
			name: "AC-18 unsupported CPU architecture",
			configure: func(sb *scriptSandbox) {
				sb.arch = "armv7l"
			},
			args:       []string{"--server", "https://monitor.example.com", "--key", secretKey, "--version", "v0.1.0"},
			wantExit:   1,
			wantStderr: "错误:仅支持 amd64 或 arm64 架构(当前为 armv7l)。",
		},
		{
			name: "AC-18 missing systemctl binary",
			configure: func(sb *scriptSandbox) {
				sb.hasSystemctl = false
			},
			args:       []string{"--server", "https://monitor.example.com", "--key", secretKey, "--version", "v0.1.0"},
			wantExit:   1,
			wantStderr: "错误:未检测到正在运行的 systemd,当前版本仅支持使用 systemd 的 Linux 发行版。",
		},
		{
			name: "AC-18 missing /run/systemd/system directory",
			configure: func(sb *scriptSandbox) {
				sb.hasSystemdRun = false
			},
			args:       []string{"--server", "https://monitor.example.com", "--key", secretKey, "--version", "v0.1.0"},
			wantExit:   1,
			wantStderr: "错误:未检测到正在运行的 systemd,当前版本仅支持使用 systemd 的 Linux 发行版。",
		},
		{
			name:       "missing --version",
			args:       []string{"--server", "https://monitor.example.com", "--key", secretKey},
			wantExit:   2,
			wantStderr: "错误:缺少必填参数 --version。",
		},
		{
			name:       "invalid --version without leading v",
			args:       []string{"--server", "https://monitor.example.com", "--key", secretKey, "--version", "0.1.0"},
			wantExit:   2,
			wantStderr: "错误:版本号格式不合法",
		},
		{
			name:       "invalid --version multiline injection",
			args:       []string{"--server", "https://monitor.example.com", "--key", secretKey, "--version", "v0.1.0\nv0.1.0"},
			wantExit:   2,
			wantStderr: "错误:版本号格式不合法",
		},
		{
			name:       "missing --server on fresh install",
			args:       []string{"--key", secretKey, "--version", "v0.1.0"},
			wantExit:   2,
			wantStderr: "错误:首次安装必须提供 --server 参数。",
		},
		{
			name:       "missing --key on fresh install",
			args:       []string{"--server", "https://monitor.example.com", "--version", "v0.1.0"},
			wantExit:   2,
			wantStderr: "错误:首次安装必须提供 --key 参数。",
		},
		{
			name:       "AC-46 newline env injection in --key rejected without echoing key",
			args:       []string{"--server", "https://monitor.example.com", "--key", secretKey + "\nLD_PRELOAD=/tmp/evil.so", "--version", "v0.1.0"},
			wantExit:   2,
			wantStderr: "错误:Agent Key 包含空白或非法控制字符。",
		},
		{
			name:       "AC-45 HTTP panel URL rejected without --insecure-http",
			args:       []string{"--server", "http://monitor.example.com", "--key", secretKey, "--version", "v0.1.0"},
			wantExit:   1,
			wantStderr: "错误:面板地址必须使用 https://(本地测试请显式添加 --insecure-http)。",
		},
		{
			name:       "AC-45 HTTP release-base-url rejected without --insecure-http",
			args:       []string{"--server", "https://monitor.example.com", "--key", secretKey, "--version", "v0.1.0", "--release-base-url", "http://127.0.0.1:18081"},
			wantExit:   1,
			wantStderr: "错误:下载地址必须使用 https://(本地测试请显式添加 --insecure-http)。",
		},
		{
			name: "missing curl binary",
			configure: func(sb *scriptSandbox) {
				sb.hasCurl = false
			},
			args:       []string{"--server", "https://monitor.example.com", "--key", secretKey, "--version", "v0.1.0"},
			wantExit:   1,
			wantStderr: "错误:未找到 curl 命令",
		},
		{
			name: "missing sha256sum binary",
			configure: func(sb *scriptSandbox) {
				sb.hasSha256sum = false
			},
			args:       []string{"--server", "https://monitor.example.com", "--key", secretKey, "--version", "v0.1.0"},
			wantExit:   1,
			wantStderr: "错误:未找到 sha256sum 命令",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sb := newScriptSandbox(t)
			if tc.configure != nil {
				tc.configure(sb)
			}
			stdout, stderr, code := sb.runViaShStdin("./install.sh", tc.args...)
			if code != tc.wantExit {
				t.Fatalf("exit code = %d, want %d\nstdout: %s\nstderr: %s", code, tc.wantExit, stdout, stderr)
			}
			if !strings.Contains(stderr, tc.wantStderr) {
				t.Fatalf("stderr = %q, want substring %q", stderr, tc.wantStderr)
			}
			if strings.Contains(stdout, secretKey) || strings.Contains(stderr, secretKey) {
				t.Fatalf("agent key leaked in script output!\nstdout: %s\nstderr: %s", stdout, stderr)
			}
			sb.assertNoInstalledFiles()
		})
	}
}

func TestInstallScriptChecksumVerificationAbort(t *testing.T) {
	t.Parallel()

	binPayload := []byte("#!/bin/sh\necho v0.1.0\n")
	goodSum := sha256.Sum256(binPayload)
	goodHex := hex.EncodeToString(goodSum[:])
	badHex := strings.Repeat("0", 64)

	cases := []struct {
		name          string
		checksumsBody string
	}{
		{
			name:          "AC-17 mismatched SHA256 digest",
			checksumsBody: badHex + "  nanako-agent-linux-amd64\n",
		},
		{
			name:          "AC-17 missing entry for current architecture",
			checksumsBody: goodHex + "  nanako-agent-linux-arm64\n",
		},
		{
			name:          "AC-17 ambiguous duplicate entries for architecture",
			checksumsBody: goodHex + "  nanako-agent-linux-amd64\n" + badHex + "  nanako-agent-linux-amd64\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v0.1.0/nanako-agent-linux-amd64":
					_, _ = w.Write(binPayload)
				case "/v0.1.0/checksums.txt":
					ioWrite(w, tc.checksumsBody)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			sb := newScriptSandbox(t)
			_, stderr, code := sb.runViaShStdin(
				"./install.sh",
				"--server", "http://127.0.0.1:18080",
				"--key", "nm_testkey_0123456789abcdef",
				"--version", "v0.1.0",
				"--release-base-url", srv.URL,
				"--insecure-http",
			)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1 (stderr=%s)", code, stderr)
			}
			if !strings.Contains(stderr, "错误:二进制文件 SHA256 校验失败,已中止安装。") {
				t.Fatalf("unexpected stderr: %q", stderr)
			}
			sb.assertNoInstalledFiles()
			if _, err := os.Stat(sb.systemctlLog); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("systemctl must not be invoked when SHA256 check fails")
			}
		})
	}
}

func ioWrite(w http.ResponseWriter, s string) {
	_, _ = w.Write([]byte(s))
}

func TestInstallUpgradeAndUninstallFullLifecycle(t *testing.T) {
	t.Parallel()

	v1Arm64 := []byte("ELF-arm64-agent-v0.1.0")
	v1Sum := sha256.Sum256(v1Arm64)
	v1Hex := hex.EncodeToString(v1Sum[:])

	v2Arm64 := []byte("ELF-arm64-agent-v0.2.0")
	v2Sum := sha256.Sum256(v2Arm64)
	v2Hex := hex.EncodeToString(v2Sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v0.1.0/nanako-agent-linux-arm64":
			_, _ = w.Write(v1Arm64)
		case "/v0.1.0/checksums.txt":
			ioWrite(w, fmt.Sprintf("%s  nanako-agent-linux-arm64\n", v1Hex))
		case "/v0.2.0/nanako-agent-linux-arm64":
			_, _ = w.Write(v2Arm64)
		case "/v0.2.0/checksums.txt":
			ioWrite(w, fmt.Sprintf("%s  nanako-agent-linux-arm64\n", v2Hex))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sb := newScriptSandbox(t)
	sb.arch = "aarch64"
	agentKey := "nm_8xK2pL9vQ4nR7tY1wA6sD3fG5hJ0cV8bN2mK4xQ7E9r"

	// 1. Fresh install via POSIX sh stdin pipeline (verifies trailing '/' stripping, permissions, and NANAKO_INSECURE_HTTP=true).
	stdout, stderr, code := sb.runViaShStdin(
		"./install.sh",
		"--server", "http://127.0.0.1:18080///",
		"--key", agentKey,
		"--version", "v0.1.0",
		"--release-base-url", srv.URL+"/",
		"--insecure-http",
	)
	if code != 0 {
		t.Fatalf("fresh install failed (code=%d)\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if strings.Contains(stdout, agentKey) || strings.Contains(stderr, agentKey) {
		t.Fatalf("install output leaked plaintext agentKey")
	}

	binPath := filepath.Join(sb.rootDir, "usr", "local", "bin", "nanako-agent")
	cfgDir := filepath.Join(sb.rootDir, "etc", "nanako-monitor")
	envPath := filepath.Join(cfgDir, "agent.env")
	unitPath := filepath.Join(sb.rootDir, "etc", "systemd", "system", "nanako-agent.service")

	assertPerm := func(p string, want os.FileMode) {
		t.Helper()
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("%s mode = %04o, want %04o", p, got, want)
		}
	}

	assertPerm(binPath, 0o755)
	assertPerm(cfgDir, 0o700)
	assertPerm(envPath, 0o600)
	assertPerm(unitPath, 0o644)

	gotBin, _ := os.ReadFile(binPath)
	if !bytes.Equal(gotBin, v1Arm64) {
		t.Fatalf("installed binary bytes mismatch")
	}

	gotEnv, _ := os.ReadFile(envPath)
	wantEnv := "NANAKO_SERVER_URL=http://127.0.0.1:18080\nNANAKO_AGENT_KEY=" + agentKey + "\nNANAKO_INSECURE_HTTP=true\n"
	if string(gotEnv) != wantEnv {
		t.Fatalf("agent.env = %q, want %q", string(gotEnv), wantEnv)
	}

	repoUnit, _ := os.ReadFile("./nanako-agent.service")
	gotUnit, _ := os.ReadFile(unitPath)
	if !bytes.Equal(gotUnit, repoUnit) {
		t.Fatalf("installed systemd unit differs from scripts/nanako-agent.service")
	}

	sysLog, _ := os.ReadFile(sb.systemctlLog)
	wantSysLog := "daemon-reload\nenable nanako-agent.service\nrestart nanako-agent.service\n"
	if string(sysLog) != wantSysLog {
		t.Fatalf("systemctl log = %q, want %q", string(sysLog), wantSysLog)
	}

	// 2. Key-less in-place upgrade (--version v0.2.0 without --server / --key), also verifying agent.env is parsed as data (never sourced!).
	sentinel := filepath.Join(t.TempDir(), "pwned")
	injectedComment := fmt.Sprintf("# $(touch %s)\n", sentinel)
	if err := os.WriteFile(envPath, append([]byte(injectedComment), gotEnv...), 0o600); err != nil {
		t.Fatalf("prepend comment to agent.env: %v", err)
	}

	stdout, stderr, code = sb.runViaShStdin(
		"./install.sh",
		"--version", "v0.2.0",
		"--release-base-url", srv.URL,
		"--insecure-http",
	)
	if code != 0 {
		t.Fatalf("in-place upgrade failed (code=%d)\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if _, err := os.Stat(sentinel); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("agent.env command substitution was executed!")
	}
	gotBinV2, _ := os.ReadFile(binPath)
	if !bytes.Equal(gotBinV2, v2Arm64) {
		t.Fatalf("upgraded binary was not replaced with v0.2.0 payload")
	}
	gotEnvAfterUpgrade, _ := os.ReadFile(envPath)
	if string(gotEnvAfterUpgrade) != wantEnv {
		t.Fatalf("agent.env after upgrade = %q, want %q", string(gotEnvAfterUpgrade), wantEnv)
	}

	// 3. Uninstall non-root guard (AC-19 / AC-18).
	sb.uid = "1000"
	_, uninstErr, uninstCode := sb.runViaShStdin("./uninstall.sh")
	if uninstCode != 1 || !strings.Contains(uninstErr, "错误:请使用 root 用户执行卸载命令。") {
		t.Fatalf("expected non-root uninstall to fail with Chinese root error, got code=%d stderr=%q", uninstCode, uninstErr)
	}
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("non-root uninstall must not remove files: %v", err)
	}

	// 4. Uninstall as root cleans service, binary, and /etc/nanako-monitor, and second run is idempotent.
	sb.uid = "0"
	_ = os.Remove(sb.systemctlLog)
	_, uninstErr, uninstCode = sb.runViaShStdin("./uninstall.sh")
	if uninstCode != 0 {
		t.Fatalf("root uninstall failed (code=%d): %s", uninstCode, uninstErr)
	}
	sb.assertNoInstalledFiles()

	uninstSysLog, _ := os.ReadFile(sb.systemctlLog)
	for _, expectedCall := range []string{"stop nanako-agent.service", "disable nanako-agent.service", "daemon-reload"} {
		if !strings.Contains(string(uninstSysLog), expectedCall) {
			t.Fatalf("uninstall systemctl log missing %q:\n%s", expectedCall, string(uninstSysLog))
		}
	}

	_, uninstErr2, uninstCode2 := sb.runViaShStdin("./uninstall.sh")
	if uninstCode2 != 0 {
		t.Fatalf("second idempotent uninstall failed (code=%d): %s", uninstCode2, uninstErr2)
	}

	// 5. Production HTTPS install (without --insecure-http) writes NANAKO_INSECURE_HTTP=false.
	sbHTTPS := newScriptSandbox(t)
	sbHTTPS.arch = "x86_64"
	pathEnv := sbHTTPS.materialize()
	// Stub curl in sbHTTPS to simulate downloading from https://github.com/... without external network dependency.
	v1Amd64 := []byte("ELF-amd64-agent-v0.1.0")
	v1Amd64Sum := sha256.Sum256(v1Amd64)
	v1Amd64Hex := hex.EncodeToString(v1Amd64Sum[:])
	srcBinFile := filepath.Join(t.TempDir(), "amd64.bin")
	srcSumFile := filepath.Join(t.TempDir(), "checksums.txt")
	_ = os.WriteFile(srcBinFile, v1Amd64, 0o644)
	_ = os.WriteFile(srcSumFile, []byte(v1Amd64Hex+"  nanako-agent-linux-amd64\n"), 0o644)

	curlStub := filepath.Join(pathEnv, "curl")
	_ = os.Remove(curlStub)
	curlScript := fmt.Sprintf(`#!/bin/sh
out=""
url=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    --proto|--proto-redir|--connect-timeout|--max-time|--retry) shift 2 ;;
    -*) shift 1 ;;
    *) url="$1"; shift 1 ;;
  esac
done
case "$url" in
  https://github.com/Nanako1900/NanakoMonitor/releases/download/v0.1.0/nanako-agent-linux-amd64)
    cp %q "$out" ;;
  https://github.com/Nanako1900/NanakoMonitor/releases/download/v0.1.0/checksums.txt)
    cp %q "$out" ;;
  *)
    echo "unexpected download URL: $url" >&2
    exit 22 ;;
esac
`, srcBinFile, srcSumFile)
	if err := os.WriteFile(curlStub, []byte(curlScript), 0o755); err != nil {
		t.Fatalf("write https curl stub: %v", err)
	}

	scriptBytes, _ := os.ReadFile("./install.sh")
	httpsCmd := exec.Command("sh", "-s", "--",
		"--server", "https://monitor.example.com/",
		"--key", agentKey,
		"--version", "v0.1.0",
	)
	httpsCmd.Stdin = bytes.NewReader(scriptBytes)
	httpsCmd.Env = []string{
		"PATH=" + pathEnv,
		"NANAKO_INSTALL_ROOT=" + sbHTTPS.rootDir,
		"TMPDIR=" + os.TempDir(),
	}
	if out, err := httpsCmd.CombinedOutput(); err != nil {
		t.Fatalf("https install failed: %v\n%s", err, string(out))
	}
	httpsEnv, err := os.ReadFile(filepath.Join(sbHTTPS.rootDir, "etc", "nanako-monitor", "agent.env"))
	if err != nil {
		t.Fatalf("read https agent.env: %v", err)
	}
	wantHTTPSEnv := "NANAKO_SERVER_URL=https://monitor.example.com\nNANAKO_AGENT_KEY=" + agentKey + "\nNANAKO_INSECURE_HTTP=false\n"
	if string(httpsEnv) != wantHTTPSEnv {
		t.Fatalf("https agent.env = %q, want %q", string(httpsEnv), wantHTTPSEnv)
	}
}

func TestTruncatedPipelineNeverExecutesPartialScript(t *testing.T) {
	t.Parallel()

	installBytes, err := os.ReadFile("./install.sh")
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}
	uninstallBytes, err := os.ReadFile("./uninstall.sh")
	if err != nil {
		t.Fatalf("read uninstall.sh: %v", err)
	}

	// Cut points inside main() { ... } and right before `main "$@"` must never execute any command.
	installMainCall := bytes.LastIndex(installBytes, []byte("\nmain \"$@\""))
	if installMainCall <= 0 {
		t.Fatalf("install.sh missing trailing main \"$@\" invocation")
	}
	for _, cut := range []int{len(installBytes) / 4, len(installBytes) / 2, (len(installBytes) * 9) / 10, installMainCall} {
		sb := newScriptSandbox(t)
		pathEnv := sb.materialize()
		cmd := exec.Command("sh", "-s", "--", "--server", "https://monitor.example.com", "--key", "nm_test_123", "--version", "v0.1.0")
		cmd.Stdin = bytes.NewReader(installBytes[:cut])
		cmd.Env = []string{
			"PATH=" + pathEnv,
			"NANAKO_INSTALL_ROOT=" + sb.rootDir,
			"TMPDIR=" + os.TempDir(),
		}
		_ = cmd.Run()
		sb.assertNoInstalledFiles()
		if _, statErr := os.Stat(sb.systemctlLog); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("truncated install.sh (cut=%d) unexpectedly invoked systemctl", cut)
		}
	}

	uninstallMainCall := bytes.LastIndex(uninstallBytes, []byte("\nmain \"$@\""))
	if uninstallMainCall <= 0 {
		t.Fatalf("uninstall.sh missing trailing main \"$@\" invocation")
	}
	for _, cut := range []int{len(uninstallBytes) / 3, (len(uninstallBytes) * 4) / 5, uninstallMainCall} {
		sb := newScriptSandbox(t)
		pathEnv := sb.materialize()
		sentinelBin := filepath.Join(sb.rootDir, "usr", "local", "bin", "nanako-agent")
		if mkErr := os.MkdirAll(filepath.Dir(sentinelBin), 0o755); mkErr != nil {
			t.Fatalf("mkdir sentinel dir: %v", mkErr)
		}
		if wErr := os.WriteFile(sentinelBin, []byte("keep"), 0o755); wErr != nil {
			t.Fatalf("write sentinel bin: %v", wErr)
		}

		cmd := exec.Command("sh")
		cmd.Stdin = bytes.NewReader(uninstallBytes[:cut])
		cmd.Env = []string{
			"PATH=" + pathEnv,
			"NANAKO_INSTALL_ROOT=" + sb.rootDir,
			"TMPDIR=" + os.TempDir(),
		}
		_ = cmd.Run()
		if _, statErr := os.Stat(sentinelBin); statErr != nil {
			t.Fatalf("truncated uninstall.sh (cut=%d) deleted %s: %v", cut, sentinelBin, statErr)
		}
	}
}
