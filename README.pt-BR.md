[English](README.md) | **Português (Brasil)**

# mini-btc

Uma implementação **funcional e educacional** do protocolo descrito no whitepaper do Bitcoin
(Nakamoto, 2008), em Go, rodando numa **rede própria e isolada**: gênesis próprio, protocolo de
fio próprio, sem contato com a rede Bitcoin real.

- Proof of Work com SHA-256 duplo, ajuste de dificuldade e "cadeia com mais trabalho".
- Modelo UTXO com assinaturas Ed25519; recompensa de bloco (subsídio + taxas) com halving e maturidade.
- Rede P2P real: descoberta por **DNS seed** + **gossip de endereços**, handshake,
  sincronização por *block locator*, propagação por `inv`/`getdata`.
- **Split-brain resolvido automaticamente**: quando partições se reencontram, todos
  reorganizam para o ramo válido com mais trabalho acumulado.
- **Mempool com cadeias não confirmadas** e pool de órfãs: numa reorg, as transações dos blocos
  desfeitos voltam com todas as descendentes.
- **Minerador separado** do nó, **CLI de carteira**, **carteira gráfica** (estilo MetaMask),
  **gerador de carga**, **monitor de topologia em tempo real** e **explorador visual**.
- **Mercado de taxas** (blocos limitados por política do minerador → fila e leilão por taxa/byte).
- **Resiliência a partições**: várias pontes + seleção de peers por grupo de rede; **detector de
  partição** (taxa de blocos, queda de peers), **canal secundário** ("beacon", ~1,5 KB por nó) que avisa
  o lado menor, e **memória de gastos** na carteira contra gasto duplo acidental.
- **Simulador** (`go run ./cmd/sim`): roteiros narrados passo a passo e ações que executam de verdade.
- **Explicação animada** com teoria e código lado a lado: `docs/explicacao.html` (versão em inglês:
  `docs/explanation.html`).

Só biblioteca padrão do Go: nenhuma dependência externa.

---

## Como rodar tudo

### Pré-requisitos

- **Docker** com o plugin **Compose v2** (`docker compose version`).
- **Go 1.22+**, só para o simulador e para rodar sem Docker (`go version`).
- **Python 3**, usado pelos scripts de status e análise (`scripts/*.py`).
- Portas livres em `127.0.0.1`: **18070** (simulador), **18080** (monitor/topologia/explorador) e
  **18090** (carteira gráfica).

### 1. Subir o laboratório

```bash
docker compose up -d --build                 # 3 ilhas isoladas (4 nós + 1 minerador cada) + monitor + beacon + carteira
MEMPOOL=disk docker compose up -d --build    # igual, com a mempool persistida em disco (WAL)
./scripts/status.sh                          # estado de todos os nós
```

As ilhas nascem **isoladas** (split-brain proposital). Para uni-las:

```bash
./scripts/merge.sh a b && ./scripts/merge.sh c a   # 2 pontes por par (3º argumento muda: merge.sh a b 3)
```

### 2. Subir o simulador

O simulador roda **na sua máquina**, fora do Docker, porque ele comanda o Docker. Rode na raiz do repositório:

```bash
go run ./cmd/sim                      # painel em http://localhost:18070
go run ./cmd/sim -listen 127.0.0.1:9000 -dir /caminho/do/repo   # outra porta / outro diretório
go run ./cmd/sim -list                # lista os roteiros
go run ./cmd/sim -run bridges          # roteiro no terminal (ENTER a cada passo)
go run ./cmd/sim -run double-spend -auto   # roteiro no terminal, sem pausas
```

Para deixá-lo rodando em segundo plano:

```bash
go build -o bin/sim ./cmd/sim && nohup bin/sim > /tmp/minibtc-sim.log 2>&1 &
pkill -x sim                          # para o simulador
```

No painel: escolha o roteiro, avance com **▶ próximo passo** (a narração aparece no quadro laranja) ou
ligue o **automático**. As **ações avulsas** executam na hora, e o log mostra cada comando. A topologia
ao vivo fica à direita. O roteiro `three-islands` recria o laboratório do zero; os outros partem de uma
rede unificada (passo acima).

### 3. Abrir as páginas

| endereço | o que é |
|---|---|
| http://localhost:18070 | simulador (roteiros + ações) |
| http://localhost:18080 | topologia P2P em tempo real |
| http://localhost:18080/explorer/ | explorador: blocos, forks, mempool (a fila), saldos, busca por txid/altura |
| http://localhost:18090 | carteira gráfica (contas dos mineradores e as que você criar) |
| `docs/explicacao.html` | explicação animada (abra o arquivo no navegador; em inglês: `docs/explanation.html`) |

### 4. Carteira local (fora do Docker), opcional

```bash
go build -o bin/walletd ./cmd/walletd
bin/walletd -node http://localhost:18080/node/a-1 -listen 127.0.0.1:18091   # ligada ao nó a-1 via monitor
```

As chaves ficam em `~/.minibtc/wallets`. O endereço `http://localhost:18080/node/<nome>` é o proxy do
monitor para qualquer nó (os nós não publicam portas próprias).

### 5. Desligar

```bash
pkill -x sim                                   # simulador
docker compose --profile late down             # laboratório (mantém o volume de carteiras)
docker compose --profile late down -v          # laboratório + carteiras do Docker
```

### Atalhos

```bash
./scripts/experiment.sh        # roteiro clássico das 3 ilhas no terminal (~6 min)
./scripts/rolling-update.sh    # atualiza a imagem de todos os nós sem perder a cadeia
go test -race ./...            # testes
```

### O laboratório (3 ilhas, 13 nós)

```
 net_a: a-1 … a-4 + miner-a (1 thread)   paga alice, carol
 net_b: b-1 … b-4 + miner-b (2 threads)  paga bob, dave
 net_c: c-1 … c-4 + miner-c (1 thread)   paga erin, frank
 late-1 (net_a, entra por último)
 monitor (observa as 3 redes; não faz P2P)   beacon (canal secundário; não faz P2P)
 walletd (carteira gráfica)
```

Mais nós: `docker compose up -d --scale a=9 --scale b=8 --scale c=8` (o experimento original usou 26).

| Fase | O que acontece |
|---|---|
| 0 · tronco comum (`TRUNK=60`) | as ilhas começam unidas por pontes e formam uma história comum |
| 1 · split-brain triplo (`ISOLATED=90`) | pontes removidas: 3 partições, 3 cadeias concorrentes |
| 2 · A + B (`AB=90`) | `a-1` entra na `net_b`; a cadeia de menos trabalho reorganiza. A ilha C recebe muitas tx (txgen) |
| 3 · C entra | `c-1` entra na `net_a`; C reorganiza e as tx dos blocos desfeitos **voltam à mempool** e se espalham |
| 4 · retardatário | `late-1` sobe do gênesis, acha a rede pelo DNS seed e sincroniza |

### O simulador

`go run ./cmd/sim` roda **na sua máquina** (ele comanda o Docker) e abre um painel em
http://localhost:18070, com a topologia ao lado:

| roteiro | o que mostra |
|---|---|
| `three-islands` | descoberta, split-brain triplo, reconciliação e um nó novo sincronizando do gênesis |
| `split-and-reorg` | três ramos com tx próprias; A+B se juntam; MUITAS tx em C **não** a fazem vencer; hashrate faz; A+B reorganizam |
| `bridges` | uma ponte por par = ponto único de falha; duas = rebalanceamento sem split |
| `double-spend` | a mesma moeda gasta em duas ilhas; só uma sobrevive; alertas do lado menor |
| `fee-market` | fila com blocos de 50 tx; taxa alta x baixa; análise de espera |

No modo automático ou **um passo por vez**, cada passo é narrado. As ações avulsas (separar/unir,
adicionar/derrubar nó, transações, pausar/reforçar mineradores, gasto duplo...) também executam de verdade.
No terminal: `go run ./cmd/sim -list` e `go run ./cmd/sim -run bridges`.

`TRUNK=0 ./scripts/experiment.sh` faz as ilhas nascerem isoladas desde o gênesis. Nesse caso, toda
tx da ilha C gasta moedas que só existem na C e morre no merge, e isso é o comportamento correto.

Cada ilha tem seu **DNS seed**: o alias de rede `seed`. O DNS embutido do Docker responde `seed` com o
IP de todos os containers que têm esse alias, como um DNS seed do Bitcoin responde com vários IPs.
Um merge é só `docker network connect --alias seed` de um nó-ponte (`./scripts/merge.sh a b`). O resto
acontece sozinho: os nós reconsultam o seed, se acham, comparam trabalho acumulado e reorganizam.

Cada nó abre no máximo **8 conexões de saída** e aceita até 32 de entrada. O AddrBook guarda até 2000
endereços. Com 26 nós, a rede vira uma malha parcial com grau médio ~9.

### Carteiras

**Gráfica** (http://localhost:18090): crie, importe e remova contas, veja o saldo **em tempo real**
separado em *disponível* (≥ N confirmações, configurável), *confirmando* (x/N), *pendente* (mempool) e
*imaturo* (recompensa antes de 10 blocos), com o histórico e o risco de reversão pela fórmula do §11.
Também dá para enviar para outra conta ou endereço. As chaves ficam no volume `wallets` (as mesmas da
CLI e dos mineradores); o nó só recebe transações assinadas.

**CLI**:

```bash
docker compose run --rm wallet new zoe yuri
docker compose run --rm wallet list
docker compose run --rm wallet send -from bob -to zoe -amount 12.5 -fee 0.01
docker compose run --rm wallet show zoe -private
docker compose run --rm --entrypoint txgen wallet -node http://c:8080 -from bob,dave -rate 40 -duration 2m
```

### Sem Docker

```bash
go build -o bin/ ./cmd/...
bin/node -name a -listen :9001 -http :8001 -datadir /tmp/a &
bin/node -name b -listen :9002 -http :8002 -addnode 127.0.0.1:9001 &
bin/miner -node http://localhost:8001 -payout alice,bob -threads 2 &
bin/walletd -node http://localhost:8001 -listen 127.0.0.1:18090 &
```

---

## Mempool: memória ou disco (WAL)

| modo | como ativar | comportamento |
|---|---|---|
| `memory` (padrão) | `-mempool memory` | tx pendentes vivem só na RAM; reiniciar o nó as perde |
| `disk` | `-mempool disk -datadir DIR` (ou `MEMPOOL=disk docker compose up -d`) | **write-ahead log**: cada mudança vai para `DIR/mempool.wal` na hora em que acontece; checkpoints periódicos em `DIR/mempool.jsonl` |

Como funciona o modo `disk` (`internal/core/mempool_wal.go`):

- **WAL:** uma linha por evento, `add` (tx entrou) ou `del` (minerada, conflitante, inválida após reorg).
  Num bloco, a mempool registra só a **diferença**, não a mempool inteira.
- **Group commit:** os registros vão para um buffer e são gravados e sincronizados (`fsync`) em lote a
  cada `-mempool-fsync` (padrão 200 ms). Uma queda perde no máximo esse intervalo. Com
  `-mempool-fsync 0` o `fsync` é feito a cada registro: durabilidade máxima, vazão menor.
- **Checkpoint** (a cada 60 s, ou 50 mil registros, e ao desligar): o WAL é rotacionado (`.old`), o
  estado completo é gravado atomicamente e o `.old` é apagado, sem travar a mempool.
- **Recuperação:** checkpoint + `wal.old` + `wal`, reaplicados em ordem. O replay é idempotente, então
  uma queda em qualquer ponto é segura, e uma linha cortada no fim é ignorada. Depois, cada tx é
  **revalidada** contra a cadeia atual, em ordem pai→filha.
- **Órfãs** ficam só no checkpoint; se se perderem numa queda, o nó pede o pai de novo quando a filha voltar.

Para usar um banco (SQLite, bbolt...), basta implementar `core.MempoolJournal` (`RecordAdd`/`RecordDel`)
e o armazenamento do checkpoint.

## Partições: o que pode dar errado e as defesas

Durante uma partição cada lado tem uma história válida. Na reconciliação vence a de **mais trabalho**,
e transações do lado perdedor que conflitam com o vencedor **somem**, com qualquer número de
confirmações. No laboratório, alice viu 15 confirmações e perdeu (roteiro `double-spend`). É o teorema CAP:
o Bitcoin escolhe disponibilidade com consistência eventual.

| defesa | protege | onde |
|---|---|---|
| várias pontes + diversidade de grupos de rede (`/16`) | a rede | `scripts/merge.sh`, `p2p/server.go: maintainConnections, rebalance` |
| detector: taxa de blocos improvável (Poisson) e queda de peers | quem recebe | `node/partition.go` → `warnings` em `/api/status` |
| canal secundário "beacon": cada nó publica altura, trabalho, cabeçalho da ponta (PoW verificável) e block locator | quem recebe (avisa em ~20 s, diz desde quando diverge e por quê) | `node/beacon.go`, `cmd/beacon` |
| carteira exige 3× confirmações quando há alerta | quem recebe | `cmd/walletd` |
| memória de gastos (nunca reutilizar moeda já gasta por esta carteira) | o pagador honesto | `cmd/walletd/spent.go` |

## Mercado de taxas

Os mineradores usam `-max-txs 50` (política, como o `blockmaxweight` do Core; o consenso aceita 1000).
Com mais demanda que espaço, a mempool vira fila e os blocos levam primeiro a maior taxa/byte (pais
sempre antes das filhas). Medido com 20 tx/s, sendo 20% pagando 50× mais: **taxa alta, mediana de 2 blocos
(5 s); taxa baixa, mediana de 10 blocos (60 s), p90 de 20 blocos.** `scripts/feemarket.py` faz a análise a
partir do log do `txgen` (`-log`).

## Scripts

| script | para quê |
|---|---|
| `experiment.sh` | roteiro clássico das 3 ilhas no terminal |
| `scenario.sh` | fases do cenário "a menor vira a principal" (`split`, `ab`, `c-load`, `c-power`, `c-merge`, `restore`) |
| `merge.sh a b [K]` / `split.sh a b` / `bridges.sh` | pontes entre ilhas |
| `rolling-update.sh` | atualiza a imagem de todos os nós **sem perder a cadeia**, uma ilha por vez |
| `status.sh` / `snap.py` | estado via monitor; esperar ilhas unidas ou nó sincronizado |
| `feemarket.py` | análise de espera por nível de taxa |

## Estrutura

```
cmd/
  node/     nó completo: valida, guarda, conversa com peers, serve API + explorador
  miner/    minerador: getblocktemplate -> coinbase -> merkle -> nonces -> submitblock
  wallet/   CLI de carteiras (new, list, show, balance, send, label)
  walletd/  carteira gráfica (chaves locais, estado em tempo real via SSE)
  txgen/    gerador de carga (fan-out de UTXOs, dois níveis de taxa, log JSONL)
  beacon/   canal secundário de detecção de partição
  sim/      simulador: roteiros passo a passo + ações reais (roda no host)
  monitor/  observador de todas as redes: topologia ao vivo (SSE) + proxy para o explorador
internal/
  core/     consenso: hash, PoW, tx, bloco, merkle, UTXO, árvore de blocos, reorg, txindex, mempool, store
  p2p/      rede: mensagens, AddrBook, peers, descoberta, sync, relay, tx órfãs
  node/     cola core + p2p; API HTTP; explorador embutido (ui/index.html)
  wallet/   chaves Ed25519, carteiras com nome, montagem/assinatura de tx
  client/   cliente HTTP mínimo
docs/       explicacao.html / explanation.html (animada, PT-BR / EN) · FUTURO.md / FUTURE.md (PoS, smart contracts, Lightning)
scripts/    experiment.sh · merge.sh · split.sh · status.sh · snap.py
```

## Como funciona (resumo)

| Pergunta | Resposta curta | Onde |
|---|---|---|
| Como um nó novo acha os outros? | Consulta o DNS seed, conecta, pede `getaddr`, aprende mais endereços. Um laço a cada 2 s mantém até 8 conexões de saída, com backoff exponencial. | `p2p/server.go: maintainConnections, querySeeds, onAddr` |
| Como ele baixa a cadeia? | O handshake `version` traz o trabalho acumulado do peer. Se for maior: `getblocks(locator)` → `inv` (até 500 hashes) → `getdata` → `block`, repetindo até alcançar. | `core/chain.go: Locator, BlocksAfter`; `p2p/server.go: maybeSync, onInv, onBlock` |
| Como confia no que baixou? | Não confia: valida tudo localmente (PoW, dificuldade, timestamps, merkle, assinaturas, gasto duplo, valor da coinbase). | `core/block.go: CheckSanity`; `core/utxo.go: connectBlock` |
| Qual cadeia vale? | A válida com **mais trabalho acumulado**, não a com mais blocos. Em empate, vale a vista primeiro. | `core/chain.go: activateBestChain` |
| Como troca de cadeia? | Acha o ancestral comum, desfaz blocos (dados de undo), aplica os novos validando tudo. Se algo falhar, marca o ramo inválido e volta. | `core/chain.go: reorganize` |
| E as tx dos blocos desfeitos? | Voltam à mempool com as descendentes (cadeias não confirmadas), em ordem pai→filha, e são reanunciadas. As que gastavam saídas inexistentes no novo ramo caem. | `core/mempool.go: Update`; `node/node.go: ProcessBlock` |
| E se a filha chegar antes do pai? | Vira órfã; o nó pede o pai ao peer e adota a filha quando ele chega. | `core/mempool.go: Add, adoptOrphans`; `p2p/server.go: onTx` |
| Quem minera? | Processo separado: pede `/api/template` (pais antes de filhas, por taxa/byte), monta coinbase + merkle, testa nonces, aborta se a ponta mudar, envia `/api/block`. | `cmd/miner/main.go` |

### API HTTP do nó

| Método | Rota | Para quê |
|---|---|---|
| GET | `/` | explorador visual |
| GET | `/api/status` | altura, ponta, trabalho, dificuldade, hashrate estimado, peers |
| GET | `/api/template` / POST `/api/block` | getblocktemplate / submitblock (minerador) |
| POST | `/api/tx` | envia transação assinada |
| GET | `/api/tree?depth=N` | árvore de blocos, incluindo forks |
| GET | `/api/block/{hash}`, `/api/block-at/{altura}` | detalhes de bloco |
| GET | `/api/address/{addr}` | UTXOs e saldo |
| GET | `/api/address/{addr}/wallet` | UTXOs com confirmações, pendentes na mempool, histórico (carteiras) |
| GET | `/api/tx/{txid}` | onde está a tx: mempool (taxa/byte, espera) ou bloco (altura, confirmações) |
| GET | `/api/blocks?limit=N` | resumo dos blocos: tx, taxas, recompensa, minerador, faixa de taxa/byte |
| GET | `/api/balances` · `/api/mempool` · `/api/peers` · `/api/events?since=N` | explorador |
| POST | `/api/addnode` · `/api/label` | conexão manual · rótulo cosmético de endereço |

### Parâmetros da rede de laboratório (`core.DevParams`)

| | mini-btc | Bitcoin |
|---|---|---|
| tempo-alvo por bloco | 10 s | 10 min |
| ajuste de dificuldade | a cada 10 blocos (máx. 4×) | a cada 2016 blocos (máx. 4×) |
| recompensa / halving | 50 / 1000 blocos (emissão total ~100 mil) | 50 / 210 000 blocos (21 milhões) |
| maturidade da coinbase | 10 blocos | 100 blocos |
| criptografia | SHA-256d + Ed25519 | SHA-256d + ECDSA/Schnorr secp256k1 |

## Quão complexo é?

A **ideia** do whitepaper é pequena. O que torna um nó real grande (o Bitcoin Core tem centenas de
milhares de linhas) é a **robustez adversarial**. A tabela completa está na seção 10 do explicador.

- **Simplificado:** sem linguagem de script (1 saída = 1 endereço), formato JSON no fio, limite de
  bloco por número de tx, `bestCandidate` O(n), histórico por varredura (sem índice por endereço),
  chaves da carteira sem criptografia em repouso, mempool em memória por padrão (`-mempool disk`
  persiste), sem retransmissão automática de tx pendentes pela carteira.
- **Ausente:** headers-first, compact blocks, banimento por mau comportamento, proteção anti-eclipse
  (buckets new/tried), LevelDB para UTXO, pruning, SegWit/Taproot, RBF, estimativa de taxa.

## Testes

```bash
go test -race ./...
```

- `internal/core`: target compacto, PoW, gasto e gasto duplo, assinatura forjada, maturidade, coinbase
  pagando a mais, reorg para o ramo de maior trabalho, empate, ramo inválido com mais trabalho ignorado,
  órfãos fora de ordem, dificuldade, locator; mempool com cadeia não confirmada e ordem topológica,
  órfã adotada quando o pai chega, **reorg devolvendo pai + filha + neta** (mineráveis em seguida),
  tx que gasta coinbase do ramo perdedor descartada, txindex e histórico atravessando reorg.
- `internal/node` (integração, TCP de verdade): split-brain com 4 nós e nó retardatário sincronizando
  1200 blocos.

## Próximos passos

Veja [`docs/FUTURO.md`](docs/FUTURO.md): Proof of Stake, smart contracts e Lightning Network.
