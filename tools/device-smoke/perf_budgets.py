"""Data-plane performance budgets per selected path, checked by perf_dataplane.py (PLAN 3b).

Each entry is metric: (kind, bound) where kind 'max' fails above the bound and 'min' below it.
A path without an entry fails the check; the 'cli' entry applies to every path. Bounds come from the first two device runs (Linux test machine,
two containers on one Docker bridge, dev-f9e28273, 2026-10-23: exec median 4.8 / 2.9 s, max
12.6 / 3.9 s, send 57 / 68 Mbit/s, scp 61 / 40 Mbit/s, rsync 70 / 91 small files/s) with
headroom for noise; they catch regressions. Exec latency is dominated by per-operation access sessions (PLAN 3b design note).
"""
BUDGETS = {
    # perf_idle.py: one machine, 10 min idle, all pb processes: per idle machine <= 1% of one core and <= 5 MB/h of API
    # bytes; requests are budgeted under 'idle_server'.
    'idle': {
        'cpu_percent': ('max', 1),
        'wakeups_per_s': ('max', 600),
        'tls_mb_per_hour': ('max', 5),
    },
    # tools/loadtest/idle_api_requests.sh: the machine's requests in the server's log over the same idle interval (staging
    # only; the machine cannot count its own API calls). <= 0.1 req/s.
    'idle_server': {
        'api_requests_per_s': ('max', 0.1),
    },
    # tools/loadtest/request_mix.py: requests per machine per 10 min by path, on staging. 'request_mix' is an idle machine;
    # 'stream_open' adds one open native stream (at most one signed config fetch and one JWKS fetch over 10 min absent
    # changes, so revocation arrives by push). Bounds without a stated limit are a measured value rounded down.
    'request_mix': {
        '/v1/machine-services': ('max', 20),
        '/v1/runtime/carrier-attachment': ('max', 25),
        '/v1/runtime-observations': ('max', 40),
        '/v1/machine-peer-network/config': ('max', 10),
        '/v1/peer-network/config': ('max', 10),
        'total': ('max', 60),
    },
    'stream_open': {
        '/v1/machine-peer-network/config': ('max', 1),
        '/v1/peer-network/config': ('max', 1),
        '/v1/jwks': ('max', 1),
    },
    # Checked on every path: local commands answer from the binary and the daemon snapshot.
    'cli': {
        'cli_start_ms': ('max', 50),
        'status_ms': ('max', 300),
    },
    'direct': {
        'exec_true_median_ms': ('max', 7000),
        'exec_true_max_ms': ('max', 20000),
        'send_mbit_s': ('min', 30),
        'scp_mbit_s': ('min', 25),
        'rsync_small_files_s': ('min', 35),
    },
}

# Windows starts pb.exe slower than the 50 ms Linux/macOS bound (process creation and package init), so its bound is higher.
WINDOWS_CLI = {'cli_start_ms': ('max', 200)}


def cli_budget(windows):
    return BUDGETS['cli'] | WINDOWS_CLI if windows else BUDGETS['cli']
