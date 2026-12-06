# mini-btc

Uma implementação **funcional e educacional** do protocolo descrito no whitepaper do Bitcoin
(Nakamoto, 2008), em Go, rodando numa **rede própria e isolada**: gênesis próprio, protocolo de
fio próprio, sem contato com a rede Bitcoin real.

- Proof of Work com SHA-256 duplo, ajuste de dificuldade e "cadeia com mais trabalho".
- Modelo UTXO com assinaturas Ed25519.
- Rede P2P real: descoberta por **DNS seed** + **gossip de endereços**, handshake,
  sincronização por *block locator*, propagação por `inv`/`getdata`.
- **Split-brain resolvido automaticamente**: quando duas partições se reencontram, todos
  reorganizam para o ramo válido com mais trabalho acumulado.
- **Minerador separado** do nó (como ASICs/pools reais) e **CLI de carteira** com várias carteiras.
- **Explorador visual ao vivo** servido por cada nó, e uma **explicação animada** com teoria e código lado a lado.

Só biblioteca padrão do Go: nenhuma dependência externa.

---

## Começando

```bash
docker compose up -d --build      # duas ilhas isoladas (split-brain proposital), cada uma minerando
./scripts/status.sh               # mesma altura, pontas DIFERENTES
xdg-open http://localhost:18081   # explorador ao vivo (n1..n5 em 18081..18085)
./scripts/merge.sh                # junta as ilhas -> reorg -> todos na cadeia com mais trabalho
docker compose --profile late up -d n5        # nó novo: descobre a rede pelo seed e baixa tudo
docker compose --profile late down -v         # para e apaga tudo
```

Explicação animada, com teoria e código: abra `docs/explicacao.html` no navegador.

### Topologia do docker-compose

```
   net_a (ilha A)                           net_b (ilha B)
 ┌──────────────────────┐               ┌──────────────────────┐
 │ n1 ── n2   [seed]    │   merge.sh    │ n3 ── n4   [seed]    │
 │  │                   │  ─────────►   │  │                   │
 │ miner-a (1 thread)   │ n2 entra na   │ miner-b (2 threads)  │
 │ paga alice, carol    │ net_b         │ paga bob, dave       │
 └──────────────────────┘               └──────────────────────┘
```

Cada ilha tem o próprio **DNS seed**: o alias de rede `seed`. O DNS embutido do Docker responde
`seed` com o IP de todos os containers que têm esse alias, exatamente como um DNS seed do Bitcoin
(`seed.bitcoin.sipa.be` etc.) responde com vários IPs. O `merge.sh` só conecta o n2 à `net_b`. O resto
acontece sozinho: os nós reconsultam o seed, se acham, comparam trabalho acumulado e reorganizam.

### Carteiras

```bash
docker compose run --rm wallet new zoe yuri          # cria pares de chaves
docker compose run --rm wallet list                  # saldos de todas as carteiras
docker compose run --rm wallet send -from bob -to zoe -amount 12.5 -fee 0.01
docker compose run --rm wallet balance zoe           # UTXOs da zoe
docker compose run --rm wallet show zoe -private     # mostra a seed (chave privada)
```

O minerador recebe as recompensas em revezamento entre as carteiras de `-payout` (ex.:
`-payout alice,carol`), criando-as se não existirem. As carteiras ficam no volume `wallets`,
compartilhado entre mineradores e a CLI.

> A coinbase só pode ser gasta depois de **10 blocos** (maturidade). Uma carteira que só minerou na
> ilha que perdeu o merge fica com **saldo zero**: as recompensas dela estavam em blocos que viraram
> *stale*.

### Sem Docker

```bash
go build -o bin/ ./cmd/...
bin/node -name a -listen :9001 -http :8001 -datadir /tmp/a &
bin/node -name b -listen :9002 -http :8002 -addnode 127.0.0.1:9001 &
bin/miner -node http://localhost:8001 -payout alice,bob -threads 2 &
MINIBTC_NODE=http://localhost:8002 bin/wallet list
```

---

## Estrutura

```
cmd/
  node/     nó completo: valida, guarda, conversa com peers, serve API + explorador
  miner/    minerador: getblocktemplate -> coinbase -> merkle -> nonces -> submitblock
  wallet/   CLI de carteiras (new, list, show, balance, send, label)
internal/
  core/     consenso: hash, PoW, tx, bloco, merkle, UTXO, árvore de blocos, reorg, mempool, store
  p2p/      rede: mensagens, AddrBook, peers, descoberta, sync, relay
  node/     cola core + p2p; API HTTP; explorador embutido (ui/index.html)
  wallet/   chaves Ed25519, carteiras com nome, montagem/assinatura de tx
  client/   cliente HTTP mínimo
docs/
  explicacao.html   explicação animada (teoria + código)
  FUTURO.md         roadmap: PoS, smart contracts, Lightning
scripts/            status.sh, merge.sh, split.sh
```

## Como funciona (resumo)

| Pergunta | Resposta curta | Onde |
|---|---|---|
| Como um nó novo acha os outros? | Consulta o DNS seed (`net.LookupHost("seed")`), conecta, pede `getaddr`, aprende mais endereços. Um laço a cada 2 s mantém até 8 conexões de saída, com backoff exponencial. | `p2p/server.go: maintainConnections, querySeeds, onAddr` |
| Como ele baixa a cadeia? | Handshake `version` traz o trabalho acumulado do peer. Se for maior: `getblocks(locator)` → `inv` (até 500 hashes) → `getdata` → `block`. Repete até alcançar. | `core/chain.go: Locator, BlocksAfter`; `p2p/server.go: maybeSync, onInv, onBlock` |
| Como confia no que baixou? | Não confia: valida tudo localmente (PoW, dificuldade esperada, timestamps, merkle, assinaturas, gasto duplo, valor da coinbase). | `core/block.go: CheckSanity`; `core/utxo.go: connectBlock` |
| E se receber um bloco cujo pai não conhece? | Vira órfão e o nó pede ao peer o que falta. Quando o pai chega, os órfãos são adotados em cascata. | `core/chain.go: addOrphan, ProcessBlock` |
| Qual cadeia vale? | A válida com **mais trabalho acumulado** (Σ 2²⁵⁶/(target+1)), não a com mais blocos. Empate: a vista primeiro. | `core/chain.go: activateBestChain` |
| Como troca de cadeia? | Acha o ancestral comum, desfaz blocos (dados de undo), aplica os novos validando tudo. Se algo falhar, marca inválido e volta. Tx desfeitas voltam à mempool e são reanunciadas. | `core/chain.go: reorganize`; `core/mempool.go: Update` |
| Quem minera? | Processo separado: pede `/api/template`, monta coinbase + merkle, testa nonces em N threads, aborta se a ponta mudar, envia `/api/block`. | `cmd/miner/main.go` |

### API HTTP do nó

| Método | Rota | Para quê |
|---|---|---|
| GET | `/` | explorador visual |
| GET | `/api/status` | altura, ponta, trabalho, dificuldade, hashrate estimado, peers |
| GET | `/api/template` | getblocktemplate (minerador) |
| POST | `/api/block` | submitblock (minerador) |
| POST | `/api/tx` | envia transação assinada (carteira) |
| GET | `/api/tree?depth=N` | árvore de blocos, incluindo forks |
| GET | `/api/block/{hash}`, `/api/block-at/{altura}` | detalhes de bloco |
| GET | `/api/address/{addr}` | UTXOs e saldo |
| GET | `/api/balances` | saldos de todos os endereços + rótulos |
| GET | `/api/mempool` | transações pendentes |
| GET | `/api/peers` | conexões e AddrBook |
| POST | `/api/addnode` | `{"addr":"host:porta"}` conexão manual |
| GET | `/api/events?since=N` | log de eventos (reorgs, peers, blocos) |

### Parâmetros da rede de laboratório (`core.DevParams`)

| | mini-btc | Bitcoin |
|---|---|---|
| tempo-alvo por bloco | 10 s | 10 min |
| ajuste de dificuldade | a cada 10 blocos (máx. 4×) | a cada 2016 blocos (máx. 4×) |
| dificuldade mínima | ~2¹⁸ hashes | ~2³² hashes |
| recompensa / halving | 50 / 1000 blocos | 50 / 210 000 blocos |
| maturidade da coinbase | 10 blocos | 100 blocos |
| criptografia | SHA-256d + Ed25519 | SHA-256d + ECDSA/Schnorr secp256k1 |

## Quão complexo é?

O projeto tem ~3 800 linhas de Go (bem comentadas) + ~500 de testes. A **ideia** do whitepaper é pequena; o que torna um nó real
grande (o Bitcoin Core tem centenas de milhares de linhas) é a **robustez adversarial**. A tabela
completa de "o que temos × o que o Core faz" está na seção 10 do `docs/explicacao.html`. Resumo:

- **Implementado de verdade:** PoW, dificuldade, MTP, UTXO, assinaturas, gasto duplo, maturidade,
  árvore de blocos, órfãos, reorg com undo, invalidação de ramos, mempool com reinserção pós-reorg,
  descoberta por DNS seed + gossip, handshake com detecção de auto-conexão e duplicatas, sync
  blocks-first com locator, relay com filtro de inventário, persistência em disco.
- **Simplificado:** sem linguagem de script (1 saída = 1 endereço), formato JSON no fio, limite de
  bloco por número de tx, mempool sem cadeias não confirmadas, `bestCandidate` O(n).
- **Ausente:** headers-first, compact blocks, banimento por mau comportamento, proteção anti-eclipse
  (buckets new/tried), LevelDB para UTXO, pruning, SegWit/Taproot, RBF/CPFP, estimativa de taxa.

## Testes

```bash
go test -race ./...
```

- `internal/core`: formato compacto do target, PoW inválido, gasto e gasto duplo, assinatura
  forjada, maturidade, coinbase pagando a mais, **reorg para o ramo de maior trabalho** (com
  devolução de tx à mempool), empate mantém o primeiro visto, **ramo inválido com mais trabalho é
  ignorado**, adoção de órfãos fora de ordem, ajuste de dificuldade, locator.
- `internal/node` (integração, TCP de verdade): **split-brain com 4 nós** (duas partições mineram,
  se juntam, todos convergem, a tx confirmada só no ramo perdedor volta e chega à outra partição, a
  tx que gastava coinbase do ramo perdedor morre, gossip ensina endereços) e **nó retardatário**
  sincronizando 1200 blocos (3 lotes de `inv`).

## Próximos passos

Veja [`docs/FUTURO.md`](docs/FUTURO.md): Proof of Stake, smart contracts e Lightning Network.
