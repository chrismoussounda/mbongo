"""Calls every admin route on a running Mbongo and checks each answer against docs/openapi.json.

Each status must be documented for its route, and each body must match its schema with no field
the spec leaves out. Needs MBONGO_URL and MBONGO_ADMIN_TOKEN, a fresh database, and jsonschema.
"""

import base64
import json
import os
import pathlib
import sys
import urllib.error
import urllib.request
import uuid

from jsonschema import Draft202012Validator
from referencing import Registry, Resource
from referencing.jsonschema import DRAFT202012

base = os.environ["MBONGO_URL"].rstrip("/")
admin = os.environ["MBONGO_ADMIN_TOKEN"]
spec = json.loads((pathlib.Path(__file__).parents[2] / "docs" / "openapi.json").read_text())


def closed(node):
    if isinstance(node, dict):
        if node.get("type") == "object" and "properties" in node:
            node["additionalProperties"] = False
        for v in node.values():
            closed(v)
    elif isinstance(node, list):
        for v in node:
            closed(v)


closed(spec)
registry = Registry().with_resource("spec", Resource.from_contents(spec, default_specification=DRAFT202012))
resolver = registry.resolver(base_uri="spec")


def resolve(node):
    while "$ref" in node:
        node = resolver.lookup("spec" + node["$ref"]).contents
    return node


def call(method, path, body=None, token=admin, headers=None):
    data = None if body is None else (body if isinstance(body, bytes) else json.dumps(body).encode())
    req = urllib.request.Request(base + path, data=data, method=method, headers=headers or {})
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req) as r:
            return r.status, r.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()


checked, failed = 0, 0


def check(method, template, path, wanted, body=None, token=admin):
    global checked, failed
    status, raw = call(method, path, body, token)
    resp = spec["paths"][template][method.lower()]["responses"].get(str(status))
    problem = None
    if status != wanted:
        problem = f"status {status}, wanted {wanted}: {raw[:120]!r}"
    elif resp is None:
        problem = f"status {status} not documented"
    else:
        resp = resolve(resp)
        if "content" not in resp:
            if raw.strip():
                problem = f"undocumented body {raw[:80]!r}"
        else:
            schema = resp["content"]["application/json"]["schema"]
            v = Draft202012Validator(schema, registry=registry, _resolver=resolver)
            errors = list(v.iter_errors(json.loads(raw)))
            if errors:
                problem = "; ".join(e.message for e in errors[:3])
    checked += 1
    failed += bool(problem)
    print(f"{'FAIL' if problem else 'ok  '} {method} {template} -> {status}" + (f"  {problem}" if problem else ""))
    return json.loads(raw) if raw.strip() else None


S, U, C = "/_mbongo/mtn/subscriptions", "/_mbongo/mtn/api-users", "/_mbongo/customers"
sub = check("POST", S, S, 201, {"product": "collection"})["subscriptionKey"]
check("POST", S, S, 400, {"product": "nope"})
check("POST", S, S, 401, {"product": "collection"}, token=None)
u = check("POST", U, U, 201, {"subscriptionKey": sub, "providerCallbackHost": "acme.example", "targetEnvironment": "mtncongo"})
check("POST", U, U, 400, {"subscriptionKey": "nope", "targetEnvironment": "mtncongo"})
check("POST", C, C, 201, {"operator": "mtn", "phone": "242061234567", "currency": "XAF", "balance": "5000"})
check("POST", C, C, 409, {"operator": "mtn", "phone": "242061234567", "currency": "XAF"})
check("POST", C, C, 400, {"operator": "orange", "phone": "1", "currency": "XAF"})
F = "/_mbongo/mtn/{user}/fund"
check("POST", F, f"/_mbongo/mtn/{u['apiUser']}/fund", 200, {"amount": "250000"})
check("POST", F, f"/_mbongo/mtn/{u['apiUser']}/fund", 400, {"amount": "-1"})
check("POST", F, "/_mbongo/mtn/nobody/fund", 401, {"amount": "1"}, token="wrong")

basic = base64.b64encode(f"{u['apiUser']}:{u['apiKey']}".encode()).decode()
_, raw = call("POST", "/collection/token/", b"", token=None, headers={"Authorization": "Basic " + basic, "Ocp-Apim-Subscription-Key": sub})
at = json.loads(raw)["access_token"]
ref = str(uuid.uuid4())
status, raw = call("POST", "/collection/v1_0/requesttopay", {"amount": "100", "currency": "XAF", "externalId": "1",
    "payer": {"partyIdType": "MSISDN", "partyId": "242061234567"}, "payerMessage": "m", "payeeNote": "n"}, token=at,
    headers={"Ocp-Apim-Subscription-Key": sub, "X-Reference-Id": ref, "X-Target-Environment": "mtncongo", "Content-Type": "application/json"})
assert status == 202, (status, raw)
p = f"/_mbongo/mtn/{u['apiUser']}/requests"
check("POST", "/_mbongo/mtn/{user}/requests/{ref}/approve", f"{p}/{ref}/approve", 204)
check("POST", "/_mbongo/mtn/{user}/requests/{ref}/approve", f"{p}/{ref}/approve", 409)
check("POST", "/_mbongo/mtn/{user}/requests/{ref}/refuse", f"{p}/{uuid.uuid4()}/refuse", 404)

A = "/_mbongo/airtel/apps"
app = check("POST", A, A, 201, {"name": "Acme", "callbackUrl": "https://acme.example/airtel"})
check("POST", A, A, 400, {})
check("POST", "/_mbongo/airtel/{client}/fund", f"/_mbongo/airtel/{app['clientId']}/fund", 200, {"amount": "250000"})
check("POST", C, C, 201, {"operator": "airtel", "phone": "055123456", "currency": "XAF", "balance": "5000"})
_, raw = call("POST", "/auth/oauth2/token", {"client_id": app["clientId"], "client_secret": app["clientSecret"],
    "grant_type": "client_credentials"}, token=None, headers={"Content-Type": "application/json"})
aat = json.loads(raw)["access_token"]
tid = "T" + uuid.uuid4().hex[:12]
status, raw = call("POST", "/merchant/v1/payments/", {"reference": "r", "subscriber": {"country": "CG", "currency": "XAF", "msisdn": "055123456"},
    "transaction": {"amount": 100, "country": "CG", "currency": "XAF", "id": tid}}, token=aat,
    headers={"X-Country": "CG", "X-Currency": "XAF", "Content-Type": "application/json"})
assert status == 200, (status, raw)
a = f"/_mbongo/airtel/{app['clientId']}/payments"
check("POST", "/_mbongo/airtel/{client}/payments/{id}/refuse", f"{a}/{tid}/refuse", 204)
check("POST", "/_mbongo/airtel/{client}/payments/{id}/approve", f"{a}/{tid}/approve", 409)
check("POST", "/_mbongo/airtel/{client}/payments/{id}/approve", f"{a}/nope/approve", 404)

R = "/_mbongo/rules"
rule = check("POST", R, R, 201, {"operator": "mtn", "fault": "slow", "operation": "requesttopay"})
check("POST", R, R, 201, {"operator": "airtel", "fault": "callback_late", "client": app["clientId"], "times": 0})
check("POST", R, R, 400, {"operator": "mtn", "fault": "ambiguous"})
check("GET", R, R, 200)
check("DELETE", "/_mbongo/rules/{id}", f"{R}/{rule['id']}", 204)
check("DELETE", "/_mbongo/rules/{id}", f"{R}/{rule['id']}", 404)
check("DELETE", "/_mbongo/rules/{id}", f"{R}/x", 400)
check("DELETE", R, R, 204)
check("GET", R, R, 401, token="wrong")

RP, RR = "/_mbongo/report", "/_mbongo/report/runs"
report = check("GET", RP, RP, 200)
found = {f["check"] for c in report["clients"] for f in c["findings"]}
if not {"money_unconfirmed", "failure_unseen"} <= found:
    failed += 1
    print(f"FAIL the report should find the payments left unconfirmed above, found {sorted(found)}")
check("GET", RP, RP + "?run=x", 400)
run = check("POST", RR, RR, 201)
check("POST", RR, RR, 201, {"operator": "mtn", "client": u["apiUser"]})
check("POST", RR, RR, 400, {"operator": "mtn", "client": "nobody"})
check("GET", RR, RR, 200)
check("GET", RP, f"{RP}?run={run['id']}", 200)
check("GET", RP, RP + "?run=9999", 404)

L = "/_mbongo/phone-links"
check("POST", L, L, 201, {"operator": "mtn", "number": "242061234567", "origin": "http://localhost:5173"})
check("POST", L, L, 400, {"operator": "mtn", "number": "242061234567", "origin": "ftp://x"})

print(f"{checked} answers checked, {failed} failed")
sys.exit(1 if failed else 0)
