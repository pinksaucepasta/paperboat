#!/usr/bin/env python3
"""usage: tools/api_compat.py OLD_OPENAPI NEW_OPENAPI

The old-with-new test of the console and the admin panel (tools/device-smoke/skew_run.sh). An update moves the server first,
so for some minutes the previous console and admin panel talk to the new server. Both are written against
server/docs/openapi.json, so every operation the previous release documented for a signed-in browser must still

- exist, and answer with at least what the old page reads: no required field gone or optional, no other type;
- take what the old page sends: no new required field or parameter, no field or value refused that was accepted.

Prints each break and exits 1; new operations, fields and values are fine. An operation without code behind it (x-planned)
had no user and is not checked. To remove something, first stop using it and mark it "deprecated" in one release; the next
one may drop it.
"""
import json
import sys

METHODS = ("get", "post", "put", "patch", "delete")
BROWSER = {"cookieSession", "operatorCookie"}


class Doc:
    def __init__(self, data):
        self.data = data

    def resolve(self, node):
        while isinstance(node, dict) and "$ref" in node:
            target = self.data
            for part in node["$ref"].removeprefix("#/").split("/"):
                target = target[part.replace("~1", "/").replace("~0", "~")]
            node = target
        return node or {}

    def schema(self, node):
        """The schema with $ref followed and allOf merged into it."""
        node = self.resolve(node)
        if not isinstance(node, dict) or "allOf" not in node:
            return node if isinstance(node, dict) else {}
        merged = {k: v for k, v in node.items() if k != "allOf"}
        merged["properties"], merged["required"] = dict(node.get("properties", {})), list(node.get("required", []))
        for part in map(self.schema, node["allOf"]):
            merged["properties"].update(part.get("properties", {}))
            merged["required"] += part.get("required", [])
            for key, value in part.items():
                merged.setdefault(key, value)
        return merged


def types(schema):
    kind = schema.get("type")
    if kind is None:
        if "const" in schema or "enum" in schema:
            names = {bool: "boolean", str: "string", int: "integer", float: "number", type(None): "null"}
            return {names.get(type(v), "object") for v in schema.get("enum", [schema.get("const")])}
        return {"object"} if schema.get("properties") else None
    found = {kind} if isinstance(kind, str) else set(kind)
    return found | {"integer"} if "number" in found else found


def branches(doc, schema):
    for key in ("oneOf", "anyOf"):
        if key in schema:
            return [b for part in schema[key] for b in branches(doc, doc.schema(part))]
    return [schema]


def doc_deprecated(doc, schema):
    return bool(schema) and (schema.get("deprecated") or doc.schema(schema).get("deprecated"))


def compare(giver, given, taker, taken, where, seen, closed):
    """The breaks when a value of schema `given` goes to a reader of `taken`. closed: the reader refuses fields and values it
    does not know (a server does, a page does not)."""
    given, taken = giver.schema(given), taker.schema(taken)
    if (id(given), id(taken)) in seen:
        return []
    seen = seen | {(id(given), id(taken))}
    gives, takes = branches(giver, given), branches(taker, taken)
    if len(gives) > 1 or len(takes) > 1:
        out = []
        for one in gives:
            tries = [compare(giver, one, taker, other, where, seen, closed) for other in takes]
            if all(tries):
                out += min(tries, key=lambda found: (found[0].startswith(where + ": "), len(found)))  # the branch of the same type
        return out
    given, taken = gives[0], takes[0]
    have, want = types(given), types(taken)
    if want is None:
        return []
    if have is None or not have <= want:
        return [f"{where}: {' or '.join(sorted(have or {'anything'}))}, expected {' or '.join(sorted(want))}"]
    out = []
    if closed and "enum" in taken:
        lost = [v for v in given.get("enum", [given["const"]] if "const" in given else []) if v not in taken["enum"]]
        if lost or not ("enum" in given or "const" in given):
            out.append(f"{where}: no longer takes {', '.join(map(str, lost)) or 'every value'}")
    if "object" in want:
        has, needs = given.get("properties", {}), taken.get("properties", {})
        for name in taken.get("required", []):
            if name not in given.get("required", []) and not doc_deprecated(taker, needs.get(name)):
                out.append(f"{where}.{name}: " + ("may be missing" if name in has else "is missing"))
        for name, schema in has.items():
            if name in needs:
                out += compare(giver, schema, taker, needs[name], f"{where}.{name}", seen, closed)
            elif closed and taken.get("additionalProperties") is False:
                out.append(f"{where}.{name}: is refused")
    if "array" in want and "items" in given and "items" in taken:
        out += compare(giver, given["items"], taker, taken["items"], where + "[]", seen, closed)
    return out


def operations(doc):
    for path, item in doc.data["paths"].items():
        for method in METHODS:
            op = item.get(method)
            if not op or "x-planned" in op or op.get("deprecated"):
                continue
            security = op.get("security", doc.data.get("security", []))
            if any(BROWSER & set(option) for option in security):
                yield method, path, op, item


def body(doc, holder):
    return doc.resolve(holder).get("content", {}).get("application/json", {}).get("schema")


def answers(doc, op):
    found = [body(doc, r) for code, r in op.get("responses", {}).items() if code.startswith("2")]
    return {"oneOf": found} if all(found) and found else None


def key(path):  # /v1/x/{id} and /v1/x/{x_id} are one address
    return "/".join("{}" if part.startswith("{") else part for part in path.split("/"))


def parameters(doc, op, item):
    return {(p["in"], p["name"]): p for p in map(doc.resolve, item.get("parameters", []) + op.get("parameters", [])) if p["in"] != "path"}


def breaks(old_data, new_data):
    old, new = Doc(old_data), Doc(new_data)
    there = {(method, key(path)): (op, item) for path, item in new_data["paths"].items() for method, op in item.items() if method in METHODS}
    out, count = [], 0
    for method, path, op, item in operations(old):
        count += 1
        name = f"{method.upper()} {path}"
        if (method, key(path)) not in there:
            out.append(f"{name}: is gone")
            continue
        now, now_item = there[method, key(path)]
        if reads := answers(old, op):
            gives = answers(new, now)
            out += compare(new, gives, old, reads, f"{name} answer", frozenset(), False) if gives else [f"{name}: no longer answers with JSON"]
        before, after = parameters(old, op, item), parameters(new, now, now_item)
        for at, parameter in after.items():
            if parameter.get("required") and not before.get(at, {}).get("required"):
                out.append(f"{name}: needs the {at[0]} parameter {at[1]}")
            elif at in before:
                out += compare(old, before[at].get("schema", {}), new, parameter.get("schema", {}), f"{name} parameter {at[1]}", frozenset(), True)
        sent, taken = body(old, op.get("requestBody")), body(new, now.get("requestBody"))
        if sent and taken:
            out += compare(old, sent, new, taken, f"{name} request", frozenset(), True)
        elif taken and new.resolve(now["requestBody"]).get("required"):
            out.append(f"{name}: needs a request body")
    return out, count


def main(argv):
    if len(argv) != 3:
        sys.exit(__doc__)
    documents = []
    for name in argv[1:]:
        with open(name, encoding="utf-8") as file:
            documents.append(json.load(file))
    found, count = breaks(*documents)
    if not count:
        sys.exit("api-compat: the old document has no browser operation; nothing was compared")
    print(*found, sep="\n")
    print(f"api-compat: {count} operations of the previous console and admin panel, {len(found)} breaks")
    return 1 if found else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
