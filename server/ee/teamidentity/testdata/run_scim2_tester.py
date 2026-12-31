"""Runs scim2-tester against ADDRESS with TOKEN and prints every check that is not simply passed. Exit 1: the standard is violated.
A recommendation that is not followed is printed and does not fail. The tester stops early, without an error, at a server whose
description it cannot use: people and groups must have been created, read, changed and deleted. Started by TestPostgresSCIMProofScim2Tester."""

import collections
import sys

from httpx2 import Client
from scim2_client.engines.httpx2 import SyncSCIMClient
from scim2_tester import check_server
from scim2_tester.utils import Outcome

address, token = sys.argv[1:]
with Client(base_url=address, headers={"Authorization": f"Bearer {token}"}, timeout=30) as http:
    results = list(check_server(SyncSCIMClient(http), seed=1))
for result in results:
    if result.status.outcome is not Outcome.PASSED:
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
sys.exit(1 if counts["FAILED"] or missing else 0)
