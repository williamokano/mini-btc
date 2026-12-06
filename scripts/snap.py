#!/usr/bin/env python3
"""Reads the monitor snapshot (http://localhost:18080/api/snapshot).

  snap.py status                  per-island table + competing chains
  snap.py wait-merged a b [60]    waits for islands a and b in the SAME component and SAME tip
  snap.py wait-synced late [120]  waits for node "late-*" to reach the most-work tip
"""
import json, sys, time, urllib.request
from collections import defaultdict

URL = "http://localhost:18080/api/snapshot"

def snap():
    return json.load(urllib.request.urlopen(URL, timeout=5))

def island(name):
    return name.rsplit("-", 1)[0] if "-" in name else name

def status():
    s = snap()
    online = [n for n in s["nodes"] if n["online"]]
    color = {c["tip"]: i for i, c in enumerate(s["chains"])}
    print(f"{len(online)} nodes online · {len(s['edges'])} connections · {s['components']} partition(s) · {len(s['chains'])} tip(s)")
    for c in s["chains"]:
        mark = "★ most work" if color[c["tip"]] == 0 else ""
        print(f"  chain {color[c['tip']]}: height {c['height']:>4} tip {c['tip'][:12]} work {int(c['work']):>15,}  {len(c['nodes']):>2} nodes {mark}")
    by = defaultdict(list)
    for n in online:
        by[island(n["name"])].append(n)
    for isl, ns in sorted(by.items()):
        chains = sorted({color[n["tip"]] for n in ns})
        comps = sorted({n["component"] for n in ns})
        peers = sum(n["peers"] for n in ns) / len(ns)
        mem = sum(n["mempool"] for n in ns)
        print(f"  island {isl:<5} {len(ns):>2} nodes · chain(s) {chains} · component(s) {comps} · avg peers {peers:.1f} · total mempool {mem}")

def merged(prefixes):
    s = snap()
    ns = [n for n in s["nodes"] if n["online"] and island(n["name"]) in prefixes]
    return ns and len({n["component"] for n in ns}) == 1 and len({n["tip"] for n in ns}) == 1

def wait(pred, timeout, what):
    t0 = time.time()
    while time.time() - t0 < timeout:
        try:
            if pred():
                print(f"  ✔ {what} in {time.time() - t0:.0f}s")
                return 0
        except Exception:
            pass
        time.sleep(1)
    print(f"  ✘ timeout ({timeout}s) waiting for: {what}")
    return 1

if __name__ == "__main__":
    cmd = sys.argv[1]
    if cmd == "status":
        status()
    elif cmd == "wait-merged":
        args = sys.argv[2:]
        timeout = int(args.pop()) if args[-1].isdigit() else 90
        sys.exit(wait(lambda: merged(set(args)), timeout, f"islands {', '.join(args)} merged (same partition and same tip)"))
    elif cmd == "wait-synced":
        args = sys.argv[2:]
        timeout = int(args[1]) if len(args) > 1 else 120
        def synced():
            s = snap()
            best = s["chains"][0]["tip"]
            ns = [n for n in s["nodes"] if n["online"] and island(n["name"]) == args[0]]
            return ns and all(n["tip"] == best for n in ns) and all(n["peers"] > 0 for n in ns)
        sys.exit(wait(synced, timeout, f"node {args[0]} synced with the most-work chain"))
