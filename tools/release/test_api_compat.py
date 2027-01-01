"""api_compat.py: what an old console or admin panel calls must still be there.
Run: python3 tools/release/test_api_compat.py"""
import copy
import json
import pathlib
import unittest

import api_compat

ROOT = pathlib.Path(__file__).resolve().parents[2]
BASE = {
    "security": [{"cookieSession": []}],
    "components": {"schemas": {
        "Machine": {"type": "object", "required": ["id", "state"], "properties": {
            "id": {"type": "string"}, "state": {"enum": ["on", "off"]}, "seen": {"type": ["string", "null"]}, "parent": {"$ref": "#/components/schemas/Machine"}}},
        "Change": {"type": "object", "additionalProperties": False, "required": ["name"], "properties": {
            "name": {"type": "string"}, "mode": {"enum": ["a", "b"]}}},
    }},
    "paths": {
        "/v1/machines/{id}": {
            "get": {"parameters": [{"in": "query", "name": "all", "schema": {"type": "boolean"}}],
                    "responses": {"200": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Machine"}}}}}},
            "put": {"requestBody": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Change"}}}},
                    "responses": {"204": {}}}},
        "/v1/admin/x": {"get": {"security": [{"operatorCookie": []}], "responses": {"204": {}}}},
        "/v1/agent": {"get": {"security": [{"bearerAccess": []}], "responses": {"204": {}}}},
        "/v1/planned": {"get": {"x-planned": "step 1", "responses": {"204": {}}}},
        "/v1/old": {"get": {"deprecated": True, "responses": {"204": {}}}},
    },
}


def changed(change):
    new = copy.deepcopy(BASE)
    change(new, new["components"]["schemas"]["Machine"], new["components"]["schemas"]["Change"], new["paths"])
    return api_compat.breaks(BASE, new)[0]


class APICompat(unittest.TestCase):
    def test_what_the_previous_pages_need_must_stay(self):
        for name, (change, want) in {
            "operation gone": (lambda d, m, c, p: p.pop("/v1/machines/{id}"), "GET /v1/machines/{id}: is gone"),
            "admin operation gone": (lambda d, m, c, p: p.pop("/v1/admin/x"), "GET /v1/admin/x: is gone"),
            "field gone": (lambda d, m, c, p: (m["properties"].pop("id"), m["required"].remove("id")), "answer.id: is missing"),
            "field optional": (lambda d, m, c, p: m["required"].remove("id"), "answer.id: may be missing"),
            "other type": (lambda d, m, c, p: m["properties"].update(id={"type": "integer"}), "answer.id: integer, expected string"),
            "now null": (lambda d, m, c, p: m["properties"].update(id={"type": ["string", "null"]}), "answer.id: null or string, expected string"),
            "no JSON": (lambda d, m, c, p: p["/v1/machines/{id}"]["get"].update(responses={"204": {}}), "no longer answers with JSON"),
            "new required field": (lambda d, m, c, p: (c["properties"].update(why={"type": "string"}), c["required"].append("why")), "request.why: is missing"),
            "sent field refused": (lambda d, m, c, p: c["properties"].pop("mode"), "request.mode: is refused"),
            "sent value refused": (lambda d, m, c, p: c["properties"].update(mode={"enum": ["a"]}), "request.mode: no longer takes b"),
            "new parameter": (lambda d, m, c, p: p["/v1/machines/{id}"]["get"]["parameters"].append({"in": "query", "name": "team", "required": True}), "needs the query parameter team"),
        }.items():
            with self.subTest(name):
                self.assertIn(want, "\n".join(changed(change)))

    def test_additions_and_what_no_page_uses_are_fine(self):
        for name, change in {
            "nothing": lambda d, m, c, p: None,
            "new field and value": lambda d, m, c, p: (m["properties"].update(more={"type": "string"}), m["required"].append("more"), m["properties"]["state"]["enum"].append("asleep")),
            "never null again": lambda d, m, c, p: m["properties"].update(seen={"type": "string"}),
            "new optional request field": lambda d, m, c, p: c["properties"].update(why={"type": "string"}),
            "machine, planned and deprecated operations": lambda d, m, c, p: [p.pop(x) for x in ("/v1/agent", "/v1/planned", "/v1/old")],
            "renamed path parameter": lambda d, m, c, p: p.update({"/v1/machines/{machine_id}": p.pop("/v1/machines/{id}")}),
        }.items():
            with self.subTest(name):
                self.assertEqual(changed(change), [])

    def test_this_repositorys_api_works_with_itself(self):
        document = json.loads((ROOT / "server/docs/openapi.json").read_text())
        found, count = api_compat.breaks(document, document)
        self.assertEqual(found, [])
        self.assertGreater(count, 300)


if __name__ == "__main__":
    unittest.main()
