"""Sends the same raw MTN calls to Mbongo and to MTN's sandbox and fails on any difference in their answers.

Compares each answer's HTTP status, content type, the shape of its body (every key and its type, nested
ones included) and the values a client acts on (status, reason, code, message, currency...). MTN's
sandbox does not always give the same answer twice, so a differing call is asked again up to twice and
matches if any answer does. Differences Mbongo makes on purpose are listed in KNOWN with the reason
(see docs/mtn.md), and do not fail the run.

Needs MBONGO_URL and MBONGO_ADMIN_TOKEN, and the sandbox subscription keys: MTN_COLLECTION_KEY and
MTN_DISBURSEMENT_KEY, or MTN_SANDBOX_ENV naming a file that holds them. Keys are never printed.
Uses only the standard library.
"""

import base64
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request
import uuid

SANDBOX = "https://sandbox.momodeveloper.mtn.com"
SETTLE_SECONDS = 30
FAILS, REJECTS, EXPIRES, ORDINARY, PENDING = "46733123450", "46733123451", "46733123452", "46733123453", "46733123454"

# Values compared as they are; any other value is compared by type only.
COMPARED = {"status", "reason", "code", "message", "currency", "amount", "partyIdType", "partyId", "externalId",
            "payerMessage", "payeeNote", "referenceId", "token_type", "targetEnvironment", "providerCallbackHost",
            "result", "error", "error_description", "statusCode"}

# Why Mbongo answers differently on purpose, by case.
KNOWN = {
    f"collection requesttopay {ORDINARY} settled":
        "MTN's sandbox leaves other numbers pending; Mbongo approves them so the happy path stays testable",
    f"disbursement transfer {ORDINARY} settled":
        "MTN's sandbox leaves a transfer pending; Mbongo pays it out so the happy path stays testable",
    f"collection requesttopay {PENDING} settled":
        "MTN's sandbox sometimes turns it SUCCESSFUL after a while; Mbongo keeps it CREATED so waiting stays testable",
    "call with the other product's token":
        "MTN's sandbox takes a payout token on a collection call; Mbongo keeps a token to its own product",
    "requesttopay with a payer that is not an MSISDN":
        "MTN's sandbox takes and pays an EMAIL payer; Mbongo's wallets and phone prompts are phone numbers",
    "requesttopay with amount with three decimals":
        "MTN's sandbox takes 1.555 EUR; Mbongo refuses more decimals than the currency has",
    "collection balance": "MTN's sandbox answers 200, 404 or 500 at random; Mbongo always answers 200",
    "disbursement balance": "MTN's sandbox answers 200, 404 or 500 at random; Mbongo always answers 200",
}

results = []


def load_keys():
    keys = {k: os.environ.get(k) for k in ("MTN_COLLECTION_KEY", "MTN_DISBURSEMENT_KEY")}
    path = os.environ.get("MTN_SANDBOX_ENV")
    if path:
        with open(path, encoding="utf-8") as f:
            for line in f:
                m = re.match(r"^(MTN_COLLECTION_KEY|MTN_DISBURSEMENT_KEY)=(.*)$", line.strip())
                if m and not keys[m.group(1)]:
                    keys[m.group(1)] = m.group(2).strip().strip('"')
    missing = [k for k, v in keys.items() if not v]
    if missing:
        sys.exit("missing " + ", ".join(missing))
    return keys["MTN_COLLECTION_KEY"], keys["MTN_DISBURSEMENT_KEY"]


def call(method, url, headers=None, body=None, raw=None):
    """Returns (status, content type without parameters, parsed body)."""
    data = raw if raw is not None else (json.dumps(body).encode() if body is not None else
                                         (b"" if method == "POST" else None))
    h = dict(headers or {})
    if body is not None:
        h["Content-Type"] = "application/json"
    req = urllib.request.Request(url, data=data, method=method, headers=h)
    for attempt in range(3):
        try:
            with urllib.request.urlopen(req, timeout=30) as r:
                status, ctype, text = r.status, r.headers.get("Content-Type"), r.read().decode()
        except urllib.error.HTTPError as e:
            status, ctype, text = e.code, e.headers.get("Content-Type"), e.read().decode()
        # The sandbox's gateway can hold a call without ever answering; that is its answer.
        except (urllib.error.URLError, TimeoutError, ConnectionError):
            return None, None, "<no answer>"
        # The sandbox's gateway answers 503 under load; that says nothing about the call.
        if status != 503 or attempt == 2:
            break
        time.sleep(3)
    ctype = ctype.split(";")[0].strip() if ctype else None
    if ctype == "text/html":
        body = "<html page>" if "Request Rejected" not in text else "<Request Rejected page>"
    else:
        try:
            body = json.loads(text) if text.strip() else None
        except ValueError:
            body = "<not json>"
    return status, ctype, body


class Side:
    def __init__(self, name, base, collection_key, disbursement_key):
        self.name, self.base = name, base.rstrip("/")
        self.keys = {"collection": collection_key, "disbursement": disbursement_key}
        self.users, self.secrets, self.tokens, self.refs = {}, {}, {}, {}

    def call(self, method, path, headers=None, body=None, raw=None):
        return call(method, self.base + path, headers, body, raw)

    def sub(self, product):
        return {"Ocp-Apim-Subscription-Key": self.keys[product]}

    def basic(self, product, key=None, user=None):
        raw = f"{user or self.users[product]}:{self.secrets[product] if key is None else key}".encode()
        return {**self.sub(product), "Authorization": "Basic " + base64.b64encode(raw).decode()}

    def bearer(self, product, env="sandbox", token=None):
        h = {**self.sub(product), "Authorization": "Bearer " + (token or self.tokens[product])}
        if env is not None:
            h["X-Target-Environment"] = env
        return h


def mbongo_keys(base, token):
    admin = {"Authorization": "Bearer " + token}
    partner = "parity-" + uuid.uuid4().hex[:8]
    out = []
    for product in ("collection", "disbursement"):
        status, _, body = call("POST", base.rstrip("/") + "/_mbongo/mtn/subscriptions", admin,
                               {"product": product, "partner": partner})
        if status != 201:
            sys.exit(f"Mbongo subscription: HTTP {status}")
        out.append(body["subscriptionKey"])
    return out


def shape(v, refs=()):
    """The answer with every value a client does not act on replaced by its type."""
    if isinstance(v, dict):
        return {k: (value_of(x, refs) if k in COMPARED and not isinstance(x, (dict, list)) else shape(x, refs))
                for k, x in sorted(v.items())}
    if isinstance(v, list):
        return [shape(x, refs) for x in v]
    if isinstance(v, str) and v.startswith("<"):
        return v
    return type(v).__name__


def value_of(v, refs):
    if v in refs:
        return "<the reference>"
    if isinstance(v, str) and re.fullmatch(r"[0-9a-f]{8}-[0-9a-f-]{27}", v):
        return "<uuid>"
    return v


def same(name, mbongo, sandbox, again=None, refs=()):
    """Compares one answer from each side; again() asks the sandbox once more."""
    a = [mbongo[0], mbongo[1], shape(mbongo[2], refs)]
    tries = [sandbox]
    while again and len(tries) < 3 and [tries[-1][0], tries[-1][1], shape(tries[-1][2], refs)] != a:
        time.sleep(1)
        tries.append(again())
    shaped = [[t[0], t[1], shape(t[2], refs)] for t in tries]
    if a in shaped:
        note = f" (sandbox answered {len(tries)} times before matching)" if len(tries) > 1 else ""
        results.append("MATCH")
        print(f"MATCH {name}{note}")
        return
    tag = "KNOWN" if name in KNOWN else "DIFF"
    results.append(tag)
    print(f"{tag:5} {name}" + (f"  ({KNOWN[name]})" if name in KNOWN else ""))
    print(f"      mbongo:  {json.dumps(a)}")
    for s in shaped:
        print(f"      sandbox: {json.dumps(s)}")


def check(name, sides, fn, retry=True):
    mbongo, sandbox = sides
    same(name, fn(mbongo), fn(sandbox), (lambda: fn(sandbox)) if retry else None)


def payment(op, number, currency="EUR", **extra):
    party = "payer" if op == "requesttopay" else "payee"
    return {"amount": "100", "currency": currency, "externalId": f"parity-{op}-{number}",
            party: {"partyIdType": "MSISDN", "partyId": number}, "payerMessage": "parity", "payeeNote": "parity",
            **extra}


def new_ref(h):
    return {**h, "X-Reference-Id": str(uuid.uuid4())}


def main():
    mb_url, mb_token = os.environ["MBONGO_URL"], os.environ["MBONGO_ADMIN_TOKEN"]
    col_key, dis_key = load_keys()
    sides = [Side("mbongo", mb_url, *mbongo_keys(mb_url, mb_token)), Side("sandbox", SANDBOX, col_key, dis_key)]
    mbongo, sandbox = sides

    print("-- API users")
    for product in ("collection", "disbursement"):
        def make(s, product=product):
            s.users[product] = str(uuid.uuid4())
            return s.call("POST", "/v1_0/apiuser", {**s.sub(product), "X-Reference-Id": s.users[product]},
                          {"providerCallbackHost": "example.com"})
        check(f"{product} create api user", sides, make, retry=False)
    check("api user again with its reference", sides, lambda s: s.call(
        "POST", "/v1_0/apiuser", {**s.sub("collection"), "X-Reference-Id": s.users["collection"]},
        {"providerCallbackHost": "example.com"}))
    check("api user with a bad reference", sides, lambda s: s.call(
        "POST", "/v1_0/apiuser", {**s.sub("collection"), "X-Reference-Id": "nope"},
        {"providerCallbackHost": "example.com"}))
    check("api user with a wrong subscription key", sides, lambda s: s.call(
        "POST", "/v1_0/apiuser", {"Ocp-Apim-Subscription-Key": "0" * 32, "X-Reference-Id": str(uuid.uuid4())},
        {"providerCallbackHost": "example.com"}))
    check("get api user", sides, lambda s: s.call("GET", f"/v1_0/apiuser/{s.users['collection']}",
                                                  s.sub("collection")))
    check("get unknown api user", sides, lambda s: s.call("GET", f"/v1_0/apiuser/{uuid.uuid4()}", s.sub("collection")))
    for product in ("collection", "disbursement"):
        answers = [s.call("POST", f"/v1_0/apiuser/{s.users[product]}/apikey", s.sub(product)) for s in sides]
        for s, (status, _, body) in zip(sides, answers):
            if status != 201:
                sys.exit(f"{s.name} {product} api key: HTTP {status}")
            s.secrets[product] = body["apiKey"]
        same(f"{product} create api key", *answers)

    print("-- Tokens")
    for product in ("collection", "disbursement"):
        answers = [s.call("POST", f"/{product}/token/", s.basic(product)) for s in sides]
        for s, (status, _, body) in zip(sides, answers):
            if status != 200:
                sys.exit(f"{s.name} {product} token: HTTP {status}")
            s.tokens[product] = body["access_token"]
        same(f"{product} token", *answers)
    check("token with a wrong api key", sides, lambda s: s.call(
        "POST", "/collection/token/", s.basic("collection", key="0" * 32)))
    check("token for an unknown api user", sides, lambda s: s.call(
        "POST", "/collection/token/", s.basic("collection", key="0" * 32, user=str(uuid.uuid4()))))
    check("token with an empty api key", sides, lambda s: s.call(
        "POST", "/collection/token/", s.basic("collection", key="")))
    check("token for an api user that is not a UUID", sides, lambda s: s.call(
        "POST", "/collection/token/", s.basic("collection", key="0" * 32, user="nope")))
    check("token with empty credentials", sides, lambda s: s.call(
        "POST", "/collection/token/", s.basic("collection", key="", user=" ")))
    check("token without authorization", sides, lambda s: s.call("POST", "/collection/token/", s.sub("collection")))
    check("token from the other product's subscription key", sides, lambda s: s.call(
        "POST", "/collection/token/", {**s.basic("collection"), **s.sub("disbursement")}))

    print("-- Authorization of calls")
    check("call with a wrong token", sides, lambda s: s.call(
        "GET", f"/collection/v1_0/requesttopay/{uuid.uuid4()}", s.bearer("collection", token="nope")))
    check("call without a token", sides, lambda s: s.call(
        "GET", f"/collection/v1_0/requesttopay/{uuid.uuid4()}",
        {**s.sub("collection"), "X-Target-Environment": "sandbox"}))
    # A POST, because a status call answers 404 for another API user's reference whatever the token.
    check("call with the other product's token", sides, lambda s: s.call(
        "POST", "/collection/v1_0/requesttopay", new_ref(s.bearer("collection", token=s.tokens["disbursement"])),
        payment("requesttopay", ORDINARY)))
    check("call with a wrong subscription key", sides, lambda s: s.call(
        "GET", f"/collection/v1_0/requesttopay/{uuid.uuid4()}",
        {**s.bearer("collection"), "Ocp-Apim-Subscription-Key": "0" * 32}))

    print("-- Balances and account holders")
    for product in ("collection", "disbursement"):
        check(f"{product} balance", sides, lambda s, product=product: s.call(
            "GET", f"/{product}/v1_0/account/balance", s.bearer(product)))
    check("account holder active", sides, lambda s: s.call(
        "GET", f"/collection/v1_0/accountholder/msisdn/{ORDINARY}/active", s.bearer("collection")))

    print("-- Payments")
    sent = []
    for product, op, numbers in (("collection", "requesttopay", [FAILS, REJECTS, EXPIRES, ORDINARY, PENDING]),
                                 ("disbursement", "transfer", [FAILS, EXPIRES, ORDINARY]),
                                 ("disbursement", "deposit", [FAILS, EXPIRES, ORDINARY])):
        for number in numbers:
            refs = {}

            def create(s, product=product, op=op, number=number, refs=refs):
                refs[s.name] = str(uuid.uuid4())
                return s.call("POST", f"/{product}/v1_0/{op}", {**s.bearer(product), "X-Reference-Id": refs[s.name]},
                              payment(op, number))
            check(f"{product} {op} {number} create", sides, create, retry=False)
            sent.append((product, op, number, refs))
    pending = next(r for p, op, n, r in sent if n == PENDING)
    check(f"collection requesttopay {PENDING} right away", sides, lambda s: s.call(
        "GET", f"/collection/v1_0/requesttopay/{pending[s.name]}", s.bearer("collection")), retry=False)

    rtp = "/collection/v1_0/requesttopay"
    check("requesttopay again with its reference", sides, lambda s: s.call(
        "POST", rtp, {**s.bearer("collection"), "X-Reference-Id": pending[s.name]}, payment("requesttopay", PENDING)))
    bad = {
        "a bad reference": lambda s: ({**s.bearer("collection"), "X-Reference-Id": "nope"}, payment("requesttopay", ORDINARY)),
        "XAF": lambda s: (new_ref(s.bearer("collection")), payment("requesttopay", ORDINARY, "XAF")),
        "no payer": lambda s: (new_ref(s.bearer("collection")), {"amount": "100", "currency": "EUR", "externalId": "x"}),
        "a payer that is not an MSISDN": lambda s: (new_ref(s.bearer("collection")), payment(
            "requesttopay", ORDINARY, payer={"partyIdType": "EMAIL", "partyId": "a@example.com"})),
        "amount not a number": lambda s: (new_ref(s.bearer("collection")), payment("requesttopay", ORDINARY, amount="abc")),
        "amount with decimals": lambda s: (new_ref(s.bearer("collection")), payment("requesttopay", ORDINARY, amount="1.5")),
        "amount with three decimals": lambda s: (new_ref(s.bearer("collection")), payment(
            "requesttopay", ORDINARY, amount="1.555")),
        "an empty amount":lambda s: (new_ref(s.bearer("collection")), payment("requesttopay", ORDINARY, amount="")),
        "a negative amount": lambda s: (new_ref(s.bearer("collection")), payment("requesttopay", ORDINARY, amount="-5")),
        "amount zero": lambda s: (new_ref(s.bearer("collection")), payment("requesttopay", ORDINARY, amount="0")),
        "a 161-character payer message": lambda s: (new_ref(s.bearer("collection")), payment(
            "requesttopay", ORDINARY, payerMessage="x" * 161)),
        "a callback on another host": lambda s: ({**new_ref(s.bearer("collection")),
                                                  "X-Callback-Url": "https://other.example.org/cb"},
                                                 payment("requesttopay", ORDINARY)),
        "another target environment": lambda s: (new_ref(s.bearer("collection", env="mtncongo")),
                                                  payment("requesttopay", ORDINARY)),
    }
    for what, build in bad.items():
        check(f"requesttopay with {what}", sides, lambda s, build=build: s.call("POST", rtp, *build(s)))
    check("requesttopay with a body that is not JSON", sides, lambda s: s.call(
        "POST", rtp, {**new_ref(s.bearer("collection")), "Content-Type": "application/json"}, raw=b"{"))

    check("status of an unknown reference", sides, lambda s: s.call(
        "GET", f"{rtp}/{uuid.uuid4()}", s.bearer("collection")))
    check("status without X-Target-Environment", sides, lambda s: s.call(
        "GET", f"{rtp}/{pending[s.name]}", s.bearer("collection", env=None)))
    check("status in another target environment", sides, lambda s: s.call(
        "GET", f"{rtp}/{pending[s.name]}", s.bearer("collection", env="mtncongo")))
    check("balance in another target environment", sides, lambda s: s.call(
        "GET", "/disbursement/v1_0/account/balance", s.bearer("disbursement", env="mtncongo")))

    transfer = next(r for p, op, n, r in sent if op == "transfer" and n == ORDINARY)

    def routes(env):
        return {
            "requesttopay": lambda s: s.call("POST", rtp, new_ref(s.bearer("collection", env=env)),
                                             payment("requesttopay", ORDINARY)),
            "transfer": lambda s: s.call("POST", "/disbursement/v1_0/transfer", new_ref(s.bearer("disbursement", env=env)),
                                         payment("transfer", ORDINARY)),
            "deposit": lambda s: s.call("POST", "/disbursement/v1_0/deposit", new_ref(s.bearer("disbursement", env=env)),
                                        payment("deposit", ORDINARY)),
            "refund": lambda s: s.call("POST", "/disbursement/v1_0/refund", new_ref(s.bearer("disbursement", env=env)), {
                "amount": "100", "currency": "EUR", "externalId": "parity-refund", "payerMessage": "parity",
                "payeeNote": "parity", "referenceIdToRefund": pending[s.name]}),
            "collection balance": lambda s: s.call("GET", "/collection/v1_0/account/balance",
                                                   s.bearer("collection", env=env)),
            "disbursement balance": lambda s: s.call("GET", "/disbursement/v1_0/account/balance",
                                                     s.bearer("disbursement", env=env)),
            "account holder active": lambda s: s.call("GET", f"/collection/v1_0/accountholder/msisdn/{ORDINARY}/active",
                                                      s.bearer("collection", env=env)),
            "transfer status": lambda s: s.call("GET", f"/disbursement/v1_0/transfer/{transfer[s.name]}",
                                                s.bearer("disbursement", env=env)),
        }
    # MTN's sandbox answers a header sent empty differently from one left out.
    for env, how in ((None, "without X-Target-Environment"), ("", "with an empty X-Target-Environment")):
        for what, fn in routes(env).items():
            check(f"{what} {how}", sides, fn)

    def refund(of):
        return lambda s: s.call("POST", "/disbursement/v1_0/refund", new_ref(s.bearer("disbursement")), {
            "amount": "100", "currency": "EUR", "externalId": "parity-refund", "payerMessage": "parity",
            "payeeNote": "parity", "referenceIdToRefund": of(s)})
    # Not the pending one: MTN's sandbox turns it SUCCESSFUL after about a minute and then refunds it.
    failed = next(r for p, op, n, r in sent if op == "requesttopay" and n == FAILS)
    check("refund of a failed request to pay", sides, refund(lambda s: failed[s.name]))
    check("refund of an unknown request to pay", sides, refund(lambda s: str(uuid.uuid4())))

    print("-- Statuses once settled")
    deadline = time.time() + SETTLE_SECONDS
    for product, op, number, refs in sent:
        def settled(s, product=product, op=op, refs=refs):
            while True:
                answer = s.call("GET", f"/{product}/v1_0/{op}/{refs[s.name]}", s.bearer(product))
                body = answer[2] if isinstance(answer[2], dict) else {}
                if body.get("status") not in ("PENDING", "CREATED") or time.time() > deadline:
                    return answer
                time.sleep(2)
        same(f"{product} {op} {number} settled", settled(mbongo), settled(sandbox),
             refs=(refs["mbongo"], refs["sandbox"]))

    counts = {t: results.count(t) for t in ("MATCH", "KNOWN", "DIFF")}
    print(f"\n{counts['MATCH']} match, {counts['KNOWN']} known differences, {counts['DIFF']} unexpected differences")
    return 1 if counts["DIFF"] else 0


if __name__ == "__main__":
    sys.exit(main())
