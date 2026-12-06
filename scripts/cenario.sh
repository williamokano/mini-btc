#!/usr/bin/env bash
# Cenário "três ilhas, depois a menor vira a principal", em fases:
#
#   ./scripts/cenario.sh split    remove todas as pontes; tx individuais em cada ilha
#   ./scripts/cenario.sh ab       religa A<->B (C continua ilhada)
#   ./scripts/cenario.sh c-load   para as tx de A/B; MUITAS tx em C (mostra que tx não dão "peso")
#   ./scripts/cenario.sh c-power  pausa mineradores de A/B e reforça C até C ter MAIS TRABALHO
#   ./scripts/cenario.sh c-merge  religa C: A e B reorganizam para a cadeia de C
#   ./scripts/cenario.sh restore  remove reforço, despausa mineradores, para geradores
#
# Logs das tx (para scripts/feemarket.py) ficam em $OUT (padrão /tmp/minibtc-cenario).
set -euo pipefail
cd "$(dirname "$0")/.."
OUT=${OUT:-/tmp/minibtc-cenario}; mkdir -p "$OUT"; chmod 777 "$OUT"
hr() { printf '\n\033[1;33m== %s ==\033[0m\n' "$*"; }

txgen() { # txgen <nome> <ilha> <origens> <taxa/s> [args extras...]
  local name=$1 isl=$2 from=$3 rate=$4; shift 4
  docker rm -f "minibtc-txgen-$name" >/dev/null 2>&1 || true
  docker compose run -d --rm --no-deps --name "minibtc-txgen-$name" -v "$OUT:/out" --entrypoint txgen wallet \
    -node "http://$isl:8080" -from "$from" -to "$from" -outputs 2 -rate "$rate" -duration 60m \
    -log "/out/$name.jsonl" "$@" >/dev/null
  echo "gerador $name: ilha $isl, origem $from, $rate tx/s"
}
stopgen() { for n in "$@"; do docker stop "minibtc-txgen-$n" >/dev/null 2>&1 && echo "gerador $n parado" || true; done; }
work() { python3 - <<'PY'
import json, urllib.request
s = json.load(urllib.request.urlopen("http://localhost:18080/api/snapshot"))
isl = lambda n: n.rsplit("-", 1)[0]
for c in s["chains"]:
    ilhas = sorted({isl(n) for n in c["nodes"]})
    print(f"  ilhas {','.join(ilhas):<10} altura {c['height']:>4} trabalho {int(c['work']):>16,}  ({len(c['nodes'])} nós)")
PY
}

case "${1:-}" in
split)
  hr "removendo todas as pontes"
  ./scripts/split.sh a b; ./scripts/split.sh c a
  hr "transações individuais em cada ilha"
  txgen a a alice,carol 3; txgen b b bob,dave 3; txgen c c erin,frank 3
  ;;
ab)
  hr "religando A <-> B (C continua ilhada)"
  ./scripts/merge.sh a b
  docker compose logs --since 30s a b 2>&1 | grep REORG | sed 's/^.*\[reorg\] /  /' | head -3
  ;;
c-load)
  hr "parando tx em A/B; MUITAS tx em C (taxa alta e baixa)"
  stopgen a b
  txgen cload c erin,frank 20 -fee 0.0001 -fee-high 0.005 -high-pct 20
  ;;
c-power)
  hr "pausando mineradores de A e B; reforçando C (+4 threads)"
  docker compose pause miner-a miner-b >/dev/null
  docker rm -f minibtc-miner-c-boost >/dev/null 2>&1 || true
  docker compose run -d --rm --no-deps --name minibtc-miner-c-boost miner-c \
    -node http://c:8080 -payout erin,frank -threads 4 -tag boost -max-txs "${MAX_TXS:-50}" >/dev/null
  echo "esperando o trabalho de C superar o de A+B..."
  until python3 - <<'PY'
import json, sys, urllib.request
s = json.load(urllib.request.urlopen("http://localhost:18080/api/snapshot"))
best = s["chains"][0]
sys.exit(0 if all(n.startswith("c-") for n in best["nodes"]) else 1)
PY
  do sleep 5; done
  work
  ;;
c-merge)
  hr "religando C ao resto da rede"
  ./scripts/merge.sh c a
  docker compose logs --since 40s a b 2>&1 | grep REORG | sed 's/^.*\[reorg\] /  /' | sort | uniq -c | sort -rn | head -3
  ;;
restore)
  hr "voltando ao normal"
  docker rm -f minibtc-miner-c-boost >/dev/null 2>&1 || true
  docker compose unpause miner-a miner-b >/dev/null 2>&1 || true
  stopgen a b c cload
  ;;
work) work ;;
*) sed -n '2,12p' "$0"; exit 1 ;;
esac
