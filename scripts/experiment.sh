#!/usr/bin/env bash
# Roteiro do experimento com 3 ilhas (veja docker-compose.yml):
#
#   fase 0 (opcional, TRUNK s): as 3 ilhas começam unidas e formam um tronco comum
#   fase 1 (ISOLATED s): split-brain triplo, cada ilha mina o seu ramo
#   fase 2 (AB s): A e B se juntam; enquanto isso a ilha C recebe muitas tx
#   fase 3: C se junta ao pool maior -> reorg em C; tx do tronco sobrevivem
#   fase 4: um nó novo sobe do gênesis, descobre a rede e sincroniza
#
# Acompanhe ao vivo em http://localhost:18080
#   uso: ./scripts/experiment.sh            (TRUNK=60 ISOLATED=90 AB=90 por padrão)
#        TRUNK=0 ./scripts/experiment.sh    (ilhas isoladas desde o gênesis)
set -euo pipefail
cd "$(dirname "$0")/.."
TRUNK=${TRUNK:-60}; ISOLATED=${ISOLATED:-90}; AB=${AB:-90}

hr() { printf '\n\033[1;33m== %s ==\033[0m\n' "$*"; }
countdown() { for ((i = $1; i > 0; i -= 30)); do sleep $((i < 30 ? i : 30)); ./scripts/status.sh | head -1; done; }

hr "preparando: ambiente limpo"
docker compose --profile late --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
docker compose up -d --build >/dev/null 2>&1
until curl -sf localhost:18080/api/snapshot >/dev/null; do sleep 1; done
want=$(docker compose ps -q a b c | wc -l)
until [ "$(curl -s localhost:18080/api/snapshot | python3 -c 'import json,sys;print(sum(n["online"] for n in json.load(sys.stdin)["nodes"]))')" -ge "$want" ]; do sleep 1; done
echo "$want nós online. Topologia: http://localhost:18080   Explorador: http://localhost:18080/explorer/"

if [ "$TRUNK" -gt 0 ]; then
  hr "fase 0: ilhas unidas por ${TRUNK}s (tronco comum)"
  ./scripts/merge.sh a b >/dev/null; ./scripts/merge.sh c a >/dev/null
  countdown "$TRUNK"
  ./scripts/split.sh a b; ./scripts/split.sh c a
fi

hr "fase 1: três ilhas isoladas por ${ISOLATED}s"
countdown "$ISOLATED"
./scripts/status.sh

hr "fase 2: A e B se juntam; a ilha C recebe muitas transações por ${AB}s"
./scripts/merge.sh a b
txlog=$(mktemp)
docker compose run --rm --entrypoint txgen wallet -node http://c:8080 \
  -from alice,bob,carol,dave,erin,frank -to erin,frank,gina,hugo -rate 40 -outputs 10 \
  -duration "${AB}s" >"$txlog" 2>&1 &
txpid=$!
countdown "$AB"
wait $txpid || true
grep -E "fim:" "$txlog" || tail -2 "$txlog"
./scripts/status.sh

hr "fase 3: a ilha C se junta ao pool maior"
./scripts/merge.sh c a
./scripts/status.sh
echo "reorgs nos nós da ilha C:"
docker compose logs c 2>&1 | grep REORG | sed 's/^.*\[reorg\] /  /' | sort | uniq -c | sort -rn | head -3

hr "fase 4: um nó novo sobe do gênesis"
docker compose --profile late up -d late >/dev/null 2>&1
python3 scripts/snap.py wait-synced late 180
./scripts/status.sh
rm -f "$txlog"
