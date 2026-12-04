"""Sends every MTN route to Mbongo and to MTN's sandbox with one thing changed at a time, and fails on any
difference in their answers.

mtn.py follows a client's path with chosen cases; this script covers the rest by building them: each header a
route takes is left out, sent empty and sent wrong, and each body field is left out, sent empty, of another type
and at its edge values. Answers are compared as in mtn.py, asking the sandbox again up to twice.

Needs the same settings as mtn.py. Uses only the standard library.
"""

import base64
import json
import os
import sys
import time
import uuid

import mtn
from mtn import ORDINARY, PENDING, SANDBOX, Side, check, mbongo_keys, load_keys

# Why Mbongo answers differently on purpose, by case.
KNOWN = {
    **{f"{op} payer partyIdType EMAIL": "MTN's sandbox takes an EMAIL party; Mbongo's wallets are phone numbers"
       for op in ("requesttopay",)},
    **{f"{op} amount 1.555": "MTN's sandbox takes 1.555 EUR; Mbongo refuses more decimals than the currency has"
       for op in ("requesttopay", "transfer", "deposit", "refund")},
    **{f"refund amount {what}": "MTN's sandbox refunds more than was paid; Mbongo stops at the amount paid"
       for what in ("number", "exponent", "huge", "leading zeros")},
    **{f"{op} {who} partyId {what}": "MTN's sandbox takes any id; Mbongo's wallets are phone numbers of 6 to 15 digits"
       for op, who in (("requesttopay", "payer"), ("transfer", "payee"), ("deposit", "payee"))
       for what in ("with plus", "too long")},
}

# Random: a made-up but guessable one may belong to someone else in the shared sandbox.
WRONG_UUID = str(uuid.uuid4())
SETTLE_SECONDS = 150


def without(h, key):
    return {k: v for k, v in h.items() if k != key}


def header_variants(h, key, wrong):
    """The call's headers with key left out, sent empty and sent with each wrong value."""
    out = {"missing": without(h, key), "empty": {**h, key: ""}}
    for name, value in wrong.items():
        out[name] = {**h, key: value}
    return out


def field_variants(body, path, values):
    """The body with the field at path left out, and set to each value."""
    def set_at(b, value, drop=False):
        b = json.loads(json.dumps(b))
        target = b
        for p in path[:-1]:
            target = target[p]
        if drop:
            target.pop(path[-1], None)
        else:
            target[path[-1]] = value
        return b
    out = {"missing": set_at(body, None, drop=True)}
    for name, value in values.items():
        out[name] = set_at(body, value)
    return out


TEXT = {"empty": "", "number": 7, "null": None, "161 characters": "x" * 161, "spaces": "   "}
AMOUNTS = {"empty": "", "number": 100, "zero": "0", "negative": "-5", "not a number": "abc", "1.5": "1.5",
           "1.555": "1.555", "leading space": " 100", "exponent": "1e2", "huge": "999999999999999",
           "leading zeros": "0100", "comma": "1,5"}
CURRENCIES = {"empty": "", "number": 978, "lower case": "eur", "XAF": "XAF", "unknown": "ABC"}
PARTY_TYPES = {"empty": "", "lower case": "msisdn", "EMAIL": "EMAIL", "PARTY_CODE": "PARTY_CODE", "unknown": "FOO",
               "number": 1}
PARTY_IDS = {"empty": "", "letters": "abc", "with plus": "+" + ORDINARY, "number": int(ORDINARY),
             "too long": "4" * 30, "spaces": " " + ORDINARY}


def main():
    mb_url, mb_token = os.environ["MBONGO_URL"], os.environ["MBONGO_ADMIN_TOKEN"]
    col_key, dis_key = load_keys()
    sides = [Side("mbongo", mb_url, *mbongo_keys(mb_url, mb_token)), Side("sandbox", SANDBOX, col_key, dis_key)]
    for s in sides:
        for product in ("collection", "disbursement"):
            s.users[product] = str(uuid.uuid4())
            s.call("POST", "/v1_0/apiuser", {**s.sub(product), "X-Reference-Id": s.users[product]},
                   {"providerCallbackHost": "example.com"})
            status, _, body = s.call("POST", f"/v1_0/apiuser/{s.users[product]}/apikey", s.sub(product))
            if status != 201:
                sys.exit(f"{s.name} {product} api key: HTTP {status}")
            s.secrets[product] = body["apiKey"]
            status, _, body = s.call("POST", f"/{product}/token/", s.basic(product))
            if status != 200:
                sys.exit(f"{s.name} {product} token: HTTP {status}")
            s.tokens[product] = body["access_token"]

    # A refund needs a payment both sides have paid: Mbongo pays the ordinary number, the sandbox the pending one.
    paid = {}
    for s, number in zip(sides, (ORDINARY, PENDING)):
        paid[s.name] = str(uuid.uuid4())
        s.call("POST", "/collection/v1_0/requesttopay", {**s.bearer("collection"), "X-Reference-Id": paid[s.name]},
               mtn.payment("requesttopay", number))
    started = time.time()

    print("-- API users")
    ref_wrong = {"not a UUID": "nope", "upper case": str(uuid.uuid4()).upper()}
    for what in ("missing", "empty", "wrong"):
        check(f"create api user, subscription key {what}", sides, lambda s, what=what: s.call(
            "POST", "/v1_0/apiuser", {**header_variants(s.sub("collection"), "Ocp-Apim-Subscription-Key",
                                                        {"wrong": "0" * 32})[what], "X-Reference-Id": str(uuid.uuid4())},
            {"providerCallbackHost": "example.com"}))
    for what in ("missing", "empty", *ref_wrong):
        check(f"create api user, X-Reference-Id {what}", sides, lambda s, what=what: s.call(
            "POST", "/v1_0/apiuser", header_variants({**s.sub("collection"), "X-Reference-Id": str(uuid.uuid4())},
                                                     "X-Reference-Id", ref_wrong)[what],
            {"providerCallbackHost": "example.com"}))
    for what, body in field_variants({"providerCallbackHost": "example.com"}, ["providerCallbackHost"],
                                     {**TEXT, "a URL": "https://example.com/cb"}).items():
        check(f"create api user, providerCallbackHost {what}", sides, lambda s, body=body: s.call(
            "POST", "/v1_0/apiuser", {**s.sub("collection"), "X-Reference-Id": str(uuid.uuid4())}, body))
    check("create api user, no body", sides, lambda s: s.call(
        "POST", "/v1_0/apiuser", {**s.sub("collection"), "X-Reference-Id": str(uuid.uuid4())}))
    for what, user in {"not a UUID": "nope", "unknown": WRONG_UUID}.items():
        check(f"get api user {what}", sides, lambda s, user=user: s.call("GET", f"/v1_0/apiuser/{user}",
                                                                          s.sub("collection")))
        check(f"api key for api user {what}", sides, lambda s, user=user: s.call(
            "POST", f"/v1_0/apiuser/{user}/apikey", s.sub("collection")))
    check("get api user, upper case", sides, lambda s: s.call(
        "GET", f"/v1_0/apiuser/{s.users['collection'].upper()}", s.sub("collection")))
    for what in ("missing", "empty", "wrong"):
        check(f"get api user, subscription key {what}", sides, lambda s, what=what: s.call(
            "GET", f"/v1_0/apiuser/{s.users['collection']}",
            header_variants(s.sub("collection"), "Ocp-Apim-Subscription-Key", {"wrong": "0" * 32})[what]))
        check(f"api key, subscription key {what}", sides, lambda s, what=what: s.call(
            "POST", f"/v1_0/apiuser/{s.users['disbursement']}/apikey",
            header_variants(s.sub("disbursement"), "Ocp-Apim-Subscription-Key", {"wrong": "0" * 32})[what]))

    print("-- Tokens")
    for product in ("collection", "disbursement"):
        def auth(s, what, product=product):
            wrong = {"not base64": "Basic ***", "bearer": "Bearer x", "basic alone": "Basic",
                     "no colon": "Basic " + base64.b64encode(s.users[product].encode()).decode()}
            return header_variants(s.basic(product), "Authorization", wrong)[what]
        for what in ("missing", "empty", "not base64", "bearer", "basic alone", "no colon"):
            check(f"{product} token, Authorization {what}", sides, lambda s, what=what, auth=auth: s.call(
                "POST", f"/{product}/token/", auth(s, what)))
        for what in ("missing", "empty", "wrong"):
            check(f"{product} token, subscription key {what}", sides, lambda s, what=what, product=product: s.call(
                "POST", f"/{product}/token/",
                header_variants(s.basic(product), "Ocp-Apim-Subscription-Key", {"wrong": "0" * 32})[what]))

    def bearer_variants(s, product, extra=None):
        h = {**s.bearer(product), **(extra or {})}
        out = {}
        for key, wrong in (("Ocp-Apim-Subscription-Key", {"wrong": "0" * 32}),
                           ("Authorization", {"wrong": "Bearer nope", "basic": s.basic(product)["Authorization"],
                                              "bearer alone": "Bearer "}),
                           ("X-Target-Environment", {"wrong": "mtncongo", "another country": "mtnuganda", "unknown": "foo", "upper case": "SANDBOX"})):
            for what, v in header_variants(h, key, wrong).items():
                out[f"{key} {what}"] = v
        return out

    names = list(bearer_variants(sides[0], "collection"))

    print("-- Balances and account holders")
    for product in ("collection", "disbursement"):
        for what in names:
            check(f"{product} balance, {what}", sides, lambda s, what=what, product=product: s.call(
                "GET", f"/{product}/v1_0/account/balance", bearer_variants(s, product)[what]))
    for kind in ("msisdn", "MSISDN", "email", "party_code", "foo"):
        for what, number in {"ordinary": ORDINARY, "letters": "abc", "with plus": "+" + ORDINARY}.items():
            check(f"account holder {kind} {what}", sides, lambda s, kind=kind, number=number: s.call(
                "GET", f"/collection/v1_0/accountholder/{kind}/{number}/active", s.bearer("collection")))
    for what in names:
        check(f"account holder, {what}", sides, lambda s, what=what: s.call(
            "GET", f"/collection/v1_0/accountholder/msisdn/{ORDINARY}/active", bearer_variants(s, "collection")[what]))

    print("-- Payments")
    # The sandbox doesn't always pay the pending number; then only the refund cases are left out.
    while True:
        states = [s.call("GET", f"/collection/v1_0/requesttopay/{paid[s.name]}", s.bearer("collection"))[2]
                  for s in sides]
        settled = all(isinstance(b, dict) and b.get("status") == "SUCCESSFUL" for b in states)
        if settled or time.time() - started > SETTLE_SECONDS:
            break
        time.sleep(5)

    ops = {
        "requesttopay": ("collection", lambda s: mtn.payment("requesttopay", ORDINARY)),
        "transfer": ("disbursement", lambda s: mtn.payment("transfer", ORDINARY)),
        "deposit": ("disbursement", lambda s: mtn.payment("deposit", ORDINARY)),
        "refund": ("disbursement", lambda s: {"amount": "1", "currency": "EUR", "externalId": "parity-refund",
                                              "payerMessage": "parity", "payeeNote": "parity",
                                              "referenceIdToRefund": paid[s.name]}),
    }
    if not settled:
        print(f"SKIP  refund cases: the payment to refund was not paid on both sides: {states}")
        del ops["refund"]
    for op, (product, base) in ops.items():
        path = f"/{product}/v1_0/{op}"
        party = "payer" if op == "requesttopay" else "payee"
        check(f"{op} as sent", sides, lambda s, product=product, path=path, base=base: s.call(
            "POST", path, mtn.new_ref(s.bearer(product)), base(s)))
        for what in names:
            check(f"{op}, {what}", sides, lambda s, what=what, product=product, path=path, base=base: s.call(
                "POST", path, mtn.new_ref(bearer_variants(s, product)[what]), base(s)))
        ref_variants = {"missing": None, "empty": "", "not a UUID": "nope", "upper case": "upper"}
        for what, ref in ref_variants.items():
            def by_ref(s, ref=ref, product=product, path=path, base=base):
                h = s.bearer(product)
                if ref == "upper":
                    h["X-Reference-Id"] = str(uuid.uuid4()).upper()
                elif ref is not None:
                    h["X-Reference-Id"] = ref
                return s.call("POST", path, h, base(s))
            check(f"{op}, X-Reference-Id {what}", sides, by_ref)
        for what, url in {"empty": "", "not a URL": "nope", "http": "http://example.com/cb",
                          "the user's host": "https://example.com/cb", "another host": "https://other.example.org/cb"
                          }.items():
            check(f"{op}, X-Callback-Url {what}", sides, lambda s, url=url, product=product, path=path, base=base: s.call(
                "POST", path, {**mtn.new_ref(s.bearer(product)), "X-Callback-Url": url}, base(s)))
        # urllib sends a form type when none is given, so a missing type can't be checked from here.
        for what, ctype in {"form": "application/x-www-form-urlencoded", "text": "text/plain",
                            "with charset": "application/json; charset=utf-8"}.items():
            def typed(s, ctype=ctype, product=product, path=path, base=base):
                h = {**mtn.new_ref(s.bearer(product)), "Content-Type": ctype}
                return s.call("POST", path, h, raw=json.dumps(base(s)).encode())
            check(f"{op}, Content-Type {what}", sides, typed)
        for what, raw in {"empty": b"", "not JSON": b"{", "an array": b"[]", "null": b"null", "a string": b'"x"',
                          "an empty object": b"{}"}.items():
            check(f"{op}, body {what}", sides, lambda s, raw=raw, product=product, path=path: s.call(
                "POST", path, {**mtn.new_ref(s.bearer(product)), "Content-Type": "application/json"}, raw=raw))

        fields = [(["amount"], AMOUNTS), (["currency"], CURRENCIES), (["externalId"], TEXT),
                  (["payerMessage"], TEXT), (["payeeNote"], TEXT)]
        if op == "refund":
            fields.append((["referenceIdToRefund"], {"empty": "", "not a UUID": "nope", "unknown": WRONG_UUID,
                                                     "number": 7}))
        else:
            fields += [([party], {"empty object": {}, "null": None, "a string": "x"}),
                       ([party, "partyIdType"], PARTY_TYPES), ([party, "partyId"], PARTY_IDS)]
        for field, values in fields:
            label = " ".join(field)
            for what in ("missing", *values):
                def changed(s, field=field, values=values, what=what, product=product, path=path, base=base):
                    return s.call("POST", path, mtn.new_ref(s.bearer(product)),
                                  field_variants(base(s), field, values)[what])
                check(f"{op} {label} {what}", sides, changed)
        check(f"{op} with an extra field", sides, lambda s, product=product, path=path, base=base: s.call(
            "POST", path, mtn.new_ref(s.bearer(product)), {**base(s), "extra": "x"}))

    print("-- Statuses")
    for op, (product, base) in ops.items():
        ref = {}
        for s in sides:
            ref[s.name] = str(uuid.uuid4())
            s.call("POST", f"/{product}/v1_0/{op}", {**s.bearer(product), "X-Reference-Id": ref[s.name]}, base(s))
        for what in names:
            check(f"{op} status, {what}", sides, lambda s, what=what, product=product, op=op, ref=ref: s.call(
                "GET", f"/{product}/v1_0/{op}/{ref[s.name]}", bearer_variants(s, product)[what]))
        for what, r in {"not a UUID": lambda s: "nope", "unknown": lambda s: WRONG_UUID,
                        "upper case": lambda s: ref[s.name].upper()}.items():
            check(f"{op} status, reference {what}", sides, lambda s, r=r, product=product, op=op: s.call(
                "GET", f"/{product}/v1_0/{op}/{r(s)}", s.bearer(product)))
    for op, (product, _) in ops.items():
        other = "disbursement" if product == "collection" else "collection"
        check(f"{op} status with the other product's path", sides, lambda s, op=op, other=other: s.call(
            "GET", f"/{other}/v1_0/{op}/{WRONG_UUID}", s.bearer(other)))

    counts = {t: mtn.results.count(t) for t in ("MATCH", "KNOWN", "DIFF")}
    print(f"\n{counts['MATCH']} match, {counts['KNOWN']} known differences, {counts['DIFF']} unexpected differences")
    return 1 if counts["DIFF"] else 0


if __name__ == "__main__":
    mtn.KNOWN.update(KNOWN)
    sys.exit(main())
