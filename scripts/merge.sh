#!/usr/bin/env bash
# Resolve o split-brain: conecta o nó n2 (ilha A) também à rede net_b.
# Ninguém é configurado manualmente: n2 reconsulta o DNS seed periodicamente,
# encontra n3/n4, faz handshake, percebe que eles têm mais trabalho acumulado,
# baixa o ramo deles e reorganiza. Depois o restante se espalha por gossip.
set -euo pipefail
cd "$(dirname "$0")/.."

status() { ./scripts/status.sh; }

echo "== antes do merge =="
status
echo
echo "== conectando n2 à net_b (alias seed) =="
docker network connect --alias seed minibtc_net_b "$(docker compose ps -q n2)"
for i in $(seq 1 30); do
  sleep 2
  tips=$(for p in 18081 18082 18083 18084; do curl -s --max-time 1 "http://localhost:$p/api/status" | python3 -c 'import json,sys; print(json.load(sys.stdin)["tip"])'; done | sort -u | wc -l)
  echo "  t=$((i*2))s pontas distintas: $tips"
  if [ "$tips" = 1 ]; then break; fi
done
echo
echo "== depois do merge =="
status
echo
echo "Veja o evento REORG nos logs:  docker compose logs n1 n2 | grep -i reorg"
