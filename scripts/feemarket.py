#!/usr/bin/env python3
"""Analyzes the fee market from the txgen log (-log file.jsonl).

  scripts/feemarket.py txs.jsonl [node-URL]   (default: via the monitor, node late-1)

For each tx it asks the node where it is (/api/tx/{txid}) and measures, per fee
tier, how many blocks and seconds it waited until it got into a block.
"""
import json, statistics, sys, urllib.request
from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor

log = sys.argv[1]
node = sys.argv[2] if len(sys.argv) > 2 else "http://localhost:18080/node/late-1"

def get(path):
    try:
        return json.load(urllib.request.urlopen(node + path, timeout=10))
    except Exception:
        return None

txs = [json.loads(l) for l in open(log) if l.strip()]
with ThreadPoolExecutor(16) as ex:
    infos = list(ex.map(lambda t: get(f"/api/tx/{t['txid']}"), txs))

def pct(xs, p):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(round(p / 100 * (len(xs) - 1))))] if xs else float("nan")

tiers = defaultdict(lambda: {"blocks": [], "secs": [], "pending": 0, "lost": 0, "n": 0, "fee": 0, "rate": 0})
per_block = defaultdict(Counter)
for t, info in zip(txs, infos):
    d = tiers[t["tier"]]
    d["n"] += 1
    d["fee"], d["rate"] = t["fee"], t["feeRate"]
    if not info:
        d["lost"] += 1
    elif info["status"] == "mempool":
        d["pending"] += 1
    else:
        loc = info["location"]
        d["blocks"].append(loc["height"] - t["sentHeight"])
        d["secs"].append(max(0, loc["blockTime"] - t["sentMs"] / 1000))
        per_block[loc["height"]][t["tier"]] += 1

print(f"{len(txs)} transactions analyzed (node {node})\n")
print(f"{'tier':<6} {'fee':>10} {'sat/byte':>9} {'sent':>9} {'confirm.':>9} {'queued':>8} | {'wait in blocks (median / mean / p90 / max)':<46} | wait in seconds (median / p90)")
for name in sorted(tiers, key=lambda k: -tiers[k]["rate"]):
    d = tiers[name]
    b, s = d["blocks"], d["secs"]
    bl = f"{statistics.median(b):.0f} / {statistics.mean(b):.1f} / {pct(b, 90):.0f} / {max(b)}" if b else "-"
    sc = f"{statistics.median(s):.0f}s / {pct(s, 90):.0f}s" if s else "-"
    print(f"{name:<6} {d['fee'] / 1e8:>10.5f} {d['rate']:>9.1f} {d['n']:>9} {len(b):>9} {d['pending']:>8} | {bl:<46} | {sc}")

print("\nBlock composition (how many txs from this test each block took):")
print(f"{'block':>6} {'high':>5} {'low':>6}  ")
for h in sorted(per_block):
    c = per_block[h]
    bar = "█" * (c["high"] // 2) + "░" * (c["low"] // 2)
    print(f"{h:>6} {c['high']:>5} {c['low']:>6}  {bar}")
