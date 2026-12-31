"""Runs scim2-tester against ADDRESS with TOKEN and prints every check that is not simply passed. Exit 1: the standard is violated.
A recommendation that is not followed is printed and does not fail. The tester stops early, without an error, at a server whose
description it cannot use: people and groups must have been created, read, changed and deleted. Started by TestPostgresSCIMProofScim2Tester."""

import collections
import sys

from httpx2 import Client
from scim2_client.engines.httpx2 import SyncSCIMClient
from scim2_tester import check_server
from scim2_tester.utils import Outcome

# Where this server differs on purpose. Anything else that fails is a fault.
EXPLAINED = {
    # Reading is by GET, with filters and attributes. The other way, POST to /.search, is refused; RFC 7644, section 3.4.2.1, allows
    # that for a search over all kinds at once.
    **{f"search_with_{which}[{kind}]": "no POST /.search" for which in ("attributes", "excluded_attributes") for kind in ("User", "Group")},
    # Taken as "active", a deactivated person would be let back into the team by a request that names no value.
    "check_remove_attribute[User][active]": "active without a value stays what it is",
}

address, token = sys.argv[1:]
with Client(base_url=address, headers={"Authorization": f"Bearer {token}"}, timeout=30) as http:
    results = list(check_server(SyncSCIMClient(http), seed=1))
faults = 0
for result in results:
    if result.status.outcome is Outcome.FAILED and result.id in EXPLAINED:
        print(f"EXPLAINED {result.id}: {EXPLAINED[result.id]}")
    elif result.status.outcome is not Outcome.PASSED:
        faults += result.status.outcome is Outcome.FAILED
        print(f"{result.status.name} {result.id}: {result.reason} {str(result.data)[:600] if result.data is not None else ''}")
counts = collections.Counter(result.status.outcome.name for result in results)
print(f"{len(results)} checks: {dict(counts)}")
done = collections.Counter((r.resource_type, tag) for r in results if r.status.outcome is Outcome.PASSED for tag in r.tags)
missing = []
for kind in ("User", "Group"):
    parts = {tag: done[kind, tag] for tag in ("crud:create", "crud:read", "crud:update", "crud:delete", "patch:add", "patch:replace", "patch:remove")}
    print(f"{kind} passed: {parts}")
    missing += [f"{kind} {tag}" for tag, passed in parts.items() if not passed]
if missing:
    print("never passed:", ", ".join(missing))
print(f"{faults} faults")
sys.exit(1 if faults or missing else 0)
