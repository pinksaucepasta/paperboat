import json
import os
import tempfile

# The selftests' own development targets, with made-up machines: never the operator's.
os.environ['PB_DEV_TARGETS_FILE'] = os.path.join(tempfile.mkdtemp(prefix='e2e-selftest-targets-'), 'targets.json')
with open(os.environ['PB_DEV_TARGETS_FILE'], 'w') as targets:
    json.dump({'live_hosts': ['lane', 'desk', 'ctl', 'edge'], 'build_hosts': ['lane2'],
               'rehearsal_edges': ['eu-1', 'us-west-1', 'edge1']}, targets)

# The boards of the fakes list linuxpool hosts.
os.environ.setdefault('E2E_LINUX_POOL', 'linuxpool')

# The Linux host queue of the real runs on this machine is not the selftests'.
os.environ['E2E_HOST_BUDGET'] = os.path.join(tempfile.mkdtemp(prefix='e2e-selftest-budget-'), 'linux-budget.json')

# Free runners are started by the pool scripts (fixtures/poolwatch.py, pool.start_one): no selftest may reach them.
# A test that exercises it points this at its own fake scripts.
os.environ['E2E_POOL_SCRIPTS'] = '/nonexistent/selftests-never-start-a-runner'
os.environ['E2E_ON_DEMAND_DIR'] = tempfile.mkdtemp(prefix='e2e-selftest-on-demand-')
