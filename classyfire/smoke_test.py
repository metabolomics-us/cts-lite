"""Smoke test for a running ClassyFire sidecar, exits 1 on any failure

    python smoke_test.py [BASE_URL]    (default http://127.0.0.1:8000)

Catches a wheel update that moves the internals the workers call: every expected
status must come back, and every classified molecule needs a direct parent and a
description
"""

import json
import sys
import time
import urllib.error
import urllib.request

# (name, SMILES, expected status, expected direct parent or None)
CASES = [
    ("caffeine", "CN1C=NC2=C1C(=O)N(C(=O)N2C)C", "classified", "Xanthines"),
    ("glucose", "OC[C@H]1OC(O)[C@H](O)[C@@H](O)[C@@H]1O", "classified", None),
    ("sphingomyelin", "CCCCCCCCCCCCCCCC(=O)N[C@@H](COP(=O)([O-])OCC[N+](C)(C)C)[C@@H](/C=C/CCCCCCCCCCCCC)O",
     "classified", "Sphingomyelins"),
    ("salt", "CC(=O)[O-].[Na+]", "classified", None),
    ("unparseable", "not_a_smiles", "invalid_smiles", None),
    ("empty", "", "invalid_smiles", None),
    ("mixture", "CCO.CCN", "mixture", None),
    ("water", "O", "no_carbon", None),
    ("co2", "O=C=O", "inorganic", None),
]

HEALTH_WAIT_S = 120

# The fields CTS-Lite reads: every result carries all of them, a classified one has none empty
FIELDS = ("status", "kingdom", "superclass", "class", "subclass", "direct_parent", "description")


def request(url, body=None):
    """(status, parsed JSON) of a GET, or a POST when body is given"""
    data = None if body is None else (body if isinstance(body, bytes) else json.dumps(body).encode())
    req = urllib.request.Request(url, data=data, headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=300) as resp:
            return resp.status, json.loads(resp.read())
    except urllib.error.HTTPError as err:
        return err.code, json.loads(err.read() or b"null")


def wait_healthy(base):
    deadline = time.monotonic() + HEALTH_WAIT_S
    while time.monotonic() < deadline:
        try:
            status, body = request(f"{base}/health")
            if status == 200:
                return body
        except (urllib.error.URLError, ConnectionError):
            pass
        time.sleep(1)
    sys.exit(f"FAIL: {base}/health not ready after {HEALTH_WAIT_S}s")


def main():
    base = (sys.argv[1] if len(sys.argv) > 1 else "http://127.0.0.1:8000").rstrip("/")
    health = wait_healthy(base)
    print(f"health: {health}")
    failures = []

    status, results = request(f"{base}/classify", [c[1] for c in CASES])
    if status != 200 or not isinstance(results, list) or len(results) != len(CASES):
        sys.exit(f"FAIL: /classify answered {status}: {results}")
    for (name, _smiles, want_status, want_parent), got in zip(CASES, results):
        problems = []
        missing = [f for f in FIELDS if f not in got]
        if missing:
            problems.append(f"fields missing: {', '.join(missing)}")
        if got.get("status") != want_status:
            problems.append(f"status {got.get('status')!r}, want {want_status!r}")
        if want_status == "classified":
            empty = [f for f in FIELDS if f in got and not got[f]]
            if empty:
                problems.append(f"fields empty: {', '.join(empty)}")
            if want_parent and got.get("direct_parent") != want_parent:
                problems.append(f"direct_parent {got.get('direct_parent')!r}, want {want_parent!r}")
        print(f"{'ok  ' if not problems else 'FAIL'} {name}: {got.get('status')} {got.get('direct_parent') or ''}")
        failures += [f"{name}: {p}" for p in problems]

    for label, body in [("not a list", {"smiles": "C"}), ("empty list", []), ("not JSON", b"{"),
                        ("over 100", ["C"] * 101)]:
        status, _ = request(f"{base}/classify", body)
        ok = status == 400
        print(f"{'ok  ' if ok else 'FAIL'} 400 for {label}: {status}")
        if not ok:
            failures.append(f"{label}: got {status}, want 400")

    if failures:
        sys.exit("FAIL:\n  " + "\n  ".join(failures))
    print("all checks passed")


if __name__ == "__main__":
    main()
