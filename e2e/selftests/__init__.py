import os

# A Blacksmith VM costs money: no selftest may reach the real runner tool through this path. A test that exercises it
# points this at its own fake.
os.environ['E2E_BLACKSMITH_TOOL'] = '/nonexistent/selftests-never-take-a-paid-runner'
