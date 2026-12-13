import os
import tempfile

# A Blacksmith VM costs money: no selftest may reach the real runner tool through this path. A test that exercises it
# points this at its own fake.
os.environ['E2E_BLACKSMITH_TOOL'] = '/nonexistent/selftests-never-take-a-paid-runner'

# The Linux host queue of the real runs on this machine is not the selftests'.
os.environ['E2E_HOST_BUDGET'] = os.path.join(tempfile.mkdtemp(prefix='e2e-selftest-budget-'), 'linux-budget.json')

# Free runners are started on demand by the pool scripts (fixtures/pool.py start_runners): no selftest may reach them.
# A test that exercises it points this at its own fake scripts.
os.environ['E2E_POOL_SCRIPTS'] = '/nonexistent/selftests-never-start-a-runner'
os.environ['E2E_ON_DEMAND_DIR'] = tempfile.mkdtemp(prefix='e2e-selftest-on-demand-')
