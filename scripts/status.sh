#!/usr/bin/env bash
# Mostra o estado de cada nó: altura, ponta, peers, endereços conhecidos.
for p in 18081 18082 18083 18084 18085; do
  curl -s --max-time 1 "http://localhost:$p/api/status" | python3 -c '
import json,sys
s=json.load(sys.stdin)
s["tip"]=s["tip"][:12]; s["mh"]=s["netHashrate"]/1e6
print("{name:>3}  altura={height:>4}  ponta={tip}  peers={peers}  addrs={knownAddrs}  dificuldade={difficulty:.1f}  hashrate={mh:.2f}MH/s  mempool={mempool}".format(**s))' 2>/dev/null
done
exit 0
