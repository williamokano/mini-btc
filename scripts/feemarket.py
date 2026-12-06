#!/usr/bin/env python3
"""Analisa o mercado de taxas a partir do log do txgen (-log arquivo.jsonl).

  scripts/feemarket.py txs.jsonl [URL-do-nó]   (padrão: via monitor, nó late-1)

Para cada tx pergunta ao nó onde ela está (/api/tx/{txid}) e mede, por nível
de taxa, quantos blocos e segundos ela esperou até entrar num bloco.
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

print(f"{len(txs)} transações analisadas (nó {node})\n")
print(f"{'nível':<6} {'taxa':>10} {'sat/byte':>9} {'enviadas':>9} {'confirm.':>9} {'na fila':>8} | {'espera em blocos (mediana / média / p90 / máx)':<46} | espera em segundos (mediana / p90)")
for name in sorted(tiers, key=lambda k: -tiers[k]["rate"]):
    d = tiers[name]
    b, s = d["blocks"], d["secs"]
    bl = f"{statistics.median(b):.0f} / {statistics.mean(b):.1f} / {pct(b, 90):.0f} / {max(b)}" if b else "-"
    sc = f"{statistics.median(s):.0f}s / {pct(s, 90):.0f}s" if s else "-"
    print(f"{name:<6} {d['fee'] / 1e8:>10.5f} {d['rate']:>9.1f} {d['n']:>9} {len(b):>9} {d['pending']:>8} | {bl:<46} | {sc}")

print("\nComposição dos blocos (quantas tx deste teste cada bloco levou):")
print(f"{'bloco':>6} {'alta':>5} {'baixa':>6}  ")
for h in sorted(per_block):
    c = per_block[h]
    bar = "█" * (c["alta"] // 2) + "░" * (c["baixa"] // 2)
    print(f"{h:>6} {c['alta']:>5} {c['baixa']:>6}  {bar}")
