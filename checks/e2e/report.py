"""Plays two clients against a running Mbongo and checks the report finds exactly their mistakes.

An MTN client makes the mistakes on purpose; an Airtel client makes none. Needs MBONGO_URL and
MBONGO_ADMIN_TOKEN, and a free port for the callback receiver (CALLBACK_PORT, 18181 by default).
Uses only the standard library.
"""

import base64
import http.server
import json
import os
import sys
import threading
import time
import urllib.error
import urllib.request
import uuid

BASE = os.environ["MBONGO_URL"].rstrip("/")
ADMIN = {"Authorization": "Bearer " + os.environ["MBONGO_ADMIN_TOKEN"]}
PORT = int(os.environ.get("CALLBACK_PORT", "18181"))
RECEIVER = f"http://127.0.0.1:{PORT}"
MTN_PHONE, AIRTEL_PHONE = "242068800001", "055880001"
failures = []


def check(name, ok, detail=""):
    print(("PASS " if ok else "FAIL ") + name + (" " + str(detail) if detail else ""))
    if not ok:
        failures.append(name)


class Receiver(http.server.BaseHTTPRequestHandler):
    def take(self):
        self.rfile.read(int(self.headers.get("Content-Length") or 0))
        self.send_response(500 if self.path.startswith("/fail") else 200)
        self.end_headers()

    do_PUT = do_POST = take

    def log_message(self, *args):
        pass


def call(method, path, headers=None, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(BASE + path, data=data, method=method,
                                 headers={"Content-Type": "application/json", **(headers or {})})
    try:
        with urllib.request.urlopen(req, timeout=20) as r:
            raw = r.read()
            return r.status, json.loads(raw) if raw.strip() else None
    except urllib.error.HTTPError as e:
        raw = e.read()
        return e.code, json.loads(raw) if raw.strip() else None
    except OSError as e:  # the answer a fault drops
        return 0, str(e)


def admin(method, path, body=None):
    return call(method, path, ADMIN, body)


def findings(client):
    return sorted(f["check"] for f in client["findings"])


def mtn_client():
    _, sub = admin("POST", "/_mbongo/mtn/subscriptions", {"product": "collection", "partner": "acme"})
    _, u = admin("POST", "/_mbongo/mtn/api-users", {"subscriptionKey": sub["subscriptionKey"],
                                                     "providerCallbackHost": "127.0.0.1",
                                                     "targetEnvironment": "mtncongo"})
    user, key = u["apiUser"], u["apiKey"]
    status, _ = admin("POST", "/_mbongo/customers", {"operator": "mtn", "phone": MTN_PHONE, "currency": "XAF",
                                                      "balance": "50000"})
    check("mtn customer created", status == 201, status)
    basic = base64.b64encode(f"{user}:{key}".encode()).decode()
    _, t = call("POST", "/collection/token/", {"Authorization": "Basic " + basic,
                                               "Ocp-Apim-Subscription-Key": sub["subscriptionKey"]})
    headers = {"Authorization": "Bearer " + t["access_token"], "X-Target-Environment": "mtncongo",
               "Ocp-Apim-Subscription-Key": sub["subscriptionKey"]}

    def pay(ref, order, callback=None):
        h = {**headers, "X-Reference-Id": ref}
        if callback:
            h["X-Callback-Url"] = callback
        return call("POST", "/collection/v1_0/requesttopay", h, {
            "amount": "1000", "currency": "XAF", "externalId": order, "payerMessage": "m", "payeeNote": "n",
            "payer": {"partyIdType": "MSISDN", "partyId": MTN_PHONE}})[0]

    a, b, c = (str(uuid.uuid4()) for _ in range(3))
    check("mtn payment taken", pay(a, "o-1", RECEIVER + "/fail") == 202)
    admin("POST", f"/_mbongo/mtn/{user}/requests/{a}/approve")
    admin("POST", "/_mbongo/rules", {"operator": "mtn", "operation": "requesttopay", "fault": "answer_lost",
                                     "times": 1})
    check("mtn answer lost", pay(b, "o-2") == 0)
    check("mtn sent again", pay(c, "o-2") == 202)
    for ref in (b, c):
        admin("POST", f"/_mbongo/mtn/{user}/requests/{ref}/approve")
    status, body = call("GET", f"/collection/v1_0/requesttopay/{c}", headers)
    check("mtn status asked", status == 200 and body["status"] == "SUCCESSFUL", body)
    return user


def airtel_client():
    _, app = admin("POST", "/_mbongo/airtel/apps", {"name": "Acme Airtel", "callbackUrl": RECEIVER + "/ok"})
    status, _ = admin("POST", "/_mbongo/customers", {"operator": "airtel", "phone": AIRTEL_PHONE, "currency": "XAF",
                                                      "balance": "5000"})
    check("airtel customer created", status == 201, status)
    _, t = call("POST", "/auth/oauth2/token", None, {"client_id": app["clientId"], "grant_type": "client_credentials",
                                                     "client_secret": app["clientSecret"]})
    h = {"Authorization": "Bearer " + t["access_token"], "X-Country": "CG", "X-Currency": "XAF"}
    status, _ = call("POST", "/merchant/v1/payments/", h, {"reference": "Order 9", "subscriber": {"msisdn": AIRTEL_PHONE},
                                                          "transaction": {"amount": 400, "id": "order-9"}})
    check("airtel payment taken", status == 200)
    admin("POST", f"/_mbongo/airtel/{app['clientId']}/payments/order-9/approve")
    time.sleep(1)
    st = call("GET", "/standard/v1/payments/order-9", h)[1]["data"]["transaction"]
    check("airtel status asked", st["status"] == "TS", st)
    _, refund = call("POST", "/standard/v1/payments/refund", h, {"transaction": {"airtel_money_id": st["airtel_money_id"]}})
    check("airtel refunded", refund["status"]["success"], refund)
    return app["clientId"]


def main():
    threading.Thread(target=http.server.ThreadingHTTPServer(("127.0.0.1", PORT), Receiver).serve_forever,
                     daemon=True).start()
    status, run = admin("POST", "/_mbongo/report/runs")
    check("run started", status == 200 or status == 201, run)

    user = mtn_client()
    app = airtel_client()
    time.sleep(1)  # callbacks are sent in the background

    status, rep = admin("GET", "/_mbongo/report")
    check("report answered", status == 200 and rep["run"]["id"] == run["id"], rep.get("run"))
    clients = {c["client"]: c for c in rep["clients"]}
    mtn, airtel = clients.get(user), clients.get(app)
    check("mtn client reported", mtn is not None)
    check("airtel client reported", airtel is not None)
    if mtn:
        want = ["callback_failing", "lost_answer_new_reference", "money_unconfirmed", "money_unconfirmed",
                "order_paid_twice"]
        check("mtn mistakes found, and only those", findings(mtn) == want, findings(mtn))
    if airtel:
        check("airtel client clean", findings(airtel) == [], findings(airtel))
    check("totals", rep["errors"] == 5 and rep["warnings"] == 0, f"{rep['errors']} errors {rep['warnings']} warnings")

    admin("POST", "/_mbongo/report/runs")
    _, fresh = admin("GET", "/_mbongo/report")
    check("a new run starts clean", fresh["errors"] == 0 and not fresh["clients"], fresh["run"])

    print("ALL PASS" if not failures else "SOME FAILED")
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
