#!/usr/bin/env bash
# scripts/ci/test-agent-ping-netem.sh
#
# 用 tc netem 对一台在线的真实 Agent 验证 Ping 探测(AC-33、AC-35、AC-36)。
# 前提:面板已启动,且 Agent 以 root 运行在本机网络命名空间内并已上线。
# 脚本建立 3 对 veth 与网络命名空间作为探测对象,经管理接口创建临时目标,再从历史接口读取结果:
#   - 丢包链路:20 个 ICMP 目标 + 1 个不可达地址(ICMP、TCP 各一个目标)
#   - 延迟链路:ICMP、TCP 各 1 个目标
#   - 同步链路:1 个 ICMP 目标,按对端内核收到的 echo 计数测量开始与停止探测的耗时
# 退出时删除临时目标、网卡与命名空间。耗时约 5 分钟。

set -euo pipefail

usage() {
  cat <<'EOF'
Usage: ./scripts/ci/test-agent-ping-netem.sh --panel-url <url> --session-file <file> --machine-id <id> [options]

Options:
  --panel-url <url>      Panel base URL; must equal its PUBLIC_URL
  --session-file <file>  File holding an admin nanako_session cookie value
  --machine-id <id>      Machine whose agent runs on this host
  --minutes <n>          Full minutes to measure under netem, 1-30 (default: 2)
  -h, --help             Show this help message

Requires root, iproute2, python3 and the sch_netem kernel module.
EOF
}

PANEL_URL=""
SESSION_FILE=""
MACHINE_ID=""
MINUTES=2

while [ "$#" -gt 0 ]; do
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    --panel-url|--session-file|--machine-id|--minutes)
      if [ "$#" -lt 2 ]; then
        echo "error: $1 requires a value" >&2
        exit 2
      fi
      case "$1" in
        --panel-url) PANEL_URL="$2" ;;
        --session-file) SESSION_FILE="$2" ;;
        --machine-id) MACHINE_ID="$2" ;;
        --minutes) MINUTES="$2" ;;
      esac
      shift 2
      ;;
    *)
      echo "error: unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [ -z "$PANEL_URL" ] || [ -z "$SESSION_FILE" ] || [ -z "$MACHINE_ID" ]; then
  echo "error: --panel-url, --session-file and --machine-id are required" >&2
  exit 2
fi
if [[ ! "$MINUTES" =~ ^[0-9]{1,2}$ ]] || [ "$((10#$MINUTES))" -lt 1 ] || [ "$((10#$MINUTES))" -gt 30 ]; then
  echo "error: --minutes must be an integer between 1 and 30 (got '$MINUTES')" >&2
  exit 2
fi
if [ "$(uname -s)" != "Linux" ] || [ "$(id -u)" -ne 0 ]; then
  echo "error: test-agent-ping-netem.sh requires root on Linux" >&2
  exit 1
fi
for cmd in ip tc python3; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "error: required command '$cmd' not found in PATH" >&2
    exit 1
  fi
done

LINKS="loss delay sync"
PEER_PIDS=""

remove_links() {
  local link
  for link in $LINKS; do
    ip link del "nnkp-$link" 2>/dev/null || true
    ip netns del "nnkp-$link" 2>/dev/null || true
  done
}

cleanup() {
  local pid
  for pid in $PEER_PIDS; do
    kill "$pid" 2>/dev/null || true
  done
  remove_links
}
trap cleanup EXIT
remove_links

# add_link <name> <host address> <peer address>...
add_link() {
  local link="nnkp-$1" host="$2" peer
  shift 2
  ip netns add "$link"
  ip link add "$link" type veth peer name eth0 netns "$link"
  ip addr add "$host/26" dev "$link"
  ip link set "$link" up
  for peer in "$@"; do
    ip -n "$link" addr add "$peer/26" dev eth0
  done
  ip -n "$link" link set lo up
  ip -n "$link" link set eth0 up
}

# 192.0.2.0/24 为文档保留网段(TEST-NET-1),不会与真实网络冲突。192.0.2.60 故意不分配。
# shellcheck disable=SC2046
add_link loss 192.0.2.1 $(seq -f '192.0.2.%g' 2 21)
add_link delay 192.0.2.65 192.0.2.66
add_link sync 192.0.2.129 192.0.2.130

if ! tc qdisc add dev nnkp-sync root netem delay 0ms 2>/dev/null; then
  # GitHub 的 Ubuntu runner 默认不带 sch_netem;只在 CI 中自动安装。
  if [ "${CI:-}" = "true" ] && command -v apt-get >/dev/null 2>&1; then
    apt-get update -qq
    apt-get install -y -qq "linux-modules-extra-$(uname -r)" >/dev/null
  fi
  modprobe sch_netem || true
  tc qdisc add dev nnkp-sync root netem delay 0ms
fi
tc qdisc del dev nnkp-sync root

ip netns exec nnkp-delay python3 -m http.server 8080 --bind 192.0.2.66 >/dev/null 2>&1 &
PEER_PIDS="$PEER_PIDS $!"
# 仅用于从 /proc/<pid>/net/snmp 读取该命名空间的 ICMP 计数。
ip netns exec nnkp-sync sleep 3600 &
SYNC_PID=$!
PEER_PIDS="$PEER_PIDS $SYNC_PID"

python3 - "$PANEL_URL" "$SESSION_FILE" "$MACHINE_ID" "$((10#$MINUTES))" "$SYNC_PID" <<'PY'
import json
import subprocess
import sys
import time
import urllib.request

panel_url, session_file, machine_id, minutes, sync_pid = sys.argv[1:6]
panel_url, minutes = panel_url.rstrip("/"), int(minutes)
cookie = "nanako_session=" + open(session_file, encoding="utf-8").read().strip()
created = []


def api(method, path, body=None):
    req = urllib.request.Request(
        f"{panel_url}/api/v1/admin{path}",
        method=method,
        data=None if body is None else json.dumps(body).encode(),
        headers={"Cookie": cookie, "Origin": panel_url, "Content-Type": "application/json"},
    )
    with urllib.request.urlopen(req, timeout=15) as resp:
        raw = resp.read()
    return json.loads(raw) if raw else None


def add_target(name, address, port=None):
    target = api("POST", "/ping-targets", {
        "name": name, "type": "tcp" if port else "icmp", "address": address, "port": port,
        "scope": "selected", "machine_ids": [machine_id],
    })
    created.append(target["id"])
    return target["id"]


def check(ok, message):
    print(("PASS  " if ok else "FAIL  ") + message, flush=True)
    if not ok:
        failures.append(message)


def sleep_until(ts):
    time.sleep(max(0, ts - time.time()))


def next_minute():
    return (int(time.time()) // 60 + 1) * 60


def records(buckets):
    """Waits until every target has a record for each bucket; returns {target_id: [record, ...]}."""
    deadline = time.monotonic() + 30
    while True:
        out = {}
        for t in api("GET", f"/machines/{machine_id}/ping?range=1h")["targets"]:
            s = t["series"]
            rows = [{k: s[k][i] for k in s} for i, ts in enumerate(s["timestamps"]) if ts in buckets]
            if t["target_id"] in created and len(rows) == len(buckets):
                out[t["target_id"]] = rows
        if len(out) == len(created):
            return out
        if time.monotonic() > deadline:
            raise SystemExit(f"FAIL  only {len(out)} of {len(created)} targets reported minutes {buckets}")
        time.sleep(0.5)


def loss_pct(rows):
    return 100 * sum(r["loss_count"] for r in rows) / sum(r["sent_count"] for r in rows)


def avg_rtt(rows):
    got = [(r["avg_rtt_ms"], r["sent_count"] - r["loss_count"]) for r in rows if r["avg_rtt_ms"] is not None]
    return sum(v * n for v, n in got) / sum(n for _, n in got)


def echoes_received():
    with open(f"/proc/{sync_pid}/net/snmp", encoding="ascii") as f:
        names, values = [line.split() for line in f if line.startswith("Icmp:")]
    return int(values[names.index("InEchos")])


def first_echo_after(action):
    """Runs action and returns the seconds until the next echo arrives at the peer."""
    before, start = echoes_received(), time.monotonic()
    result = action()
    while echoes_received() == before:
        if time.monotonic() - start > 30:
            raise SystemExit("FAIL  the agent did not start probing within 30 s")
        time.sleep(0.005)
    return time.monotonic() - start, result


def last_echo_after(action):
    """Runs action and returns the seconds until the last echo arrived, watching for 5 s."""
    count, start, last = echoes_received(), time.monotonic(), 0.0
    action()
    while time.monotonic() - start < 5:
        now = echoes_received()
        if now != count:
            count, last = now, time.monotonic() - start
        time.sleep(0.005)
    return last


failures = []
try:
    print("==> Target changes on an online agent (AC-33)", flush=True)
    took, sync_target = first_echo_after(lambda: add_target("netem-sync", "192.0.2.130"))
    check(took <= 10, f"create  -> first probe after {took:.2f} s")
    path = f"/ping-targets/{sync_target}"
    took = last_echo_after(lambda: api("PATCH", path, {"enabled": False}))
    check(took <= 2, f"disable -> last probe after {took:.2f} s")
    took, _ = first_echo_after(lambda: api("PATCH", path, {"enabled": True}))
    check(took <= 10, f"enable  -> first probe after {took:.2f} s")
    took = last_echo_after(lambda: api("DELETE", path))
    check(took <= 2, f"delete  -> last probe after {took:.2f} s")
    created.remove(sync_target)

    lossy = [add_target(f"netem-loss-{i}", f"192.0.2.{i}") for i in range(2, 22)]
    delayed = {"icmp": add_target("netem-delay", "192.0.2.66"), "tcp": add_target("netem-delay-tcp", "192.0.2.66", 8080)}
    unreachable = {"icmp": add_target("netem-down", "192.0.2.60"), "tcp": add_target("netem-down-tcp", "192.0.2.60", 8080)}

    baseline_at = next_minute()
    print(f"==> Baseline minute, starting in {baseline_at - time.time():.0f} s", flush=True)
    sleep_until(baseline_at + 61)
    baseline = records([baseline_at])
    subprocess.run("tc qdisc add dev nnkp-loss root netem loss 20%".split(), check=True)
    subprocess.run("tc qdisc add dev nnkp-delay root netem delay 100ms".split(), check=True)

    start = next_minute()
    print(f"==> netem applied (loss 20%, delay 100ms), measuring {minutes} full minute(s)", flush=True)
    sleep_until(start + 60 * minutes + 1)
    result = records([start + 60 * i for i in range(minutes)])

    # A backward wall clock step of more than 1 s (seen in local VMs) repeats a second and adds a probe, hence
    # the tolerance of 1. Every record is checked on its own so that one bad target cannot hide in an average.
    sent = [r["sent_count"] for rows in result.values() for r in rows]
    check(all(59 <= n <= 61 for n in sent), f"probes per target and minute: {min(sent)}-{max(sent)} in {len(sent)} records (AC-34)")
    before = [r for t in lossy for r in baseline[t]]
    after = [r for t in lossy for r in result[t]]
    check(loss_pct(before) == 0, f"loss without netem: {loss_pct(before):.2f}%")
    check(15 <= loss_pct(after) <= 25, f"loss with netem loss 20%: {loss_pct(after):.2f}% of {sum(r['sent_count'] for r in after)} probes (AC-35)")
    for kind, t in delayed.items():
        b, a = avg_rtt(baseline[t]), avg_rtt(result[t])
        check(90 <= a - b <= 110, f"{kind} latency with netem delay 100ms: {b:.2f} -> {a:.2f} ms, +{a - b:.2f} ms (AC-35)")
    for kind, t in unreachable.items():
        rows = baseline[t] + result[t]
        check(
            loss_pct(rows) == 100 and all(r["avg_rtt_ms"] is None for r in rows),
            f"{kind} unreachable target: {len(rows)} minutes reported, {loss_pct(rows):.0f}% loss, latency null (AC-36)",
        )
finally:
    for target_id in created:
        api("DELETE", f"/ping-targets/{target_id}")

if failures:
    raise SystemExit(f"{len(failures)} check(s) failed")
print("==> Agent ping netem PASSED (AC-33, AC-35, AC-36)")
PY
