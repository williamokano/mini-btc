**English** | [Português (Brasil)](README.pt-BR.md)

# mini-btc

A **working, educational** implementation of the protocol described in the Bitcoin whitepaper
(Nakamoto, 2008), written in Go and running on its **own isolated network**: its own genesis block,
its own wire protocol, and no contact with the real Bitcoin network.

- Proof of Work with double SHA-256, difficulty adjustment and the "chain with the most work" rule.
- UTXO model with Ed25519 signatures; block reward (subsidy + fees) with halving and maturity.
- A real P2P network: discovery via **DNS seed** + **address gossip**, handshake,
  *block locator* synchronization, propagation via `inv`/`getdata`.
- **Split-brain resolved automatically**: when partitions meet again, every node
  reorganizes onto the valid branch with the most accumulated work.
- **Mempool with unconfirmed chains** and an orphan pool: on a reorg, the transactions from the
  disconnected blocks come back together with all of their descendants.
- **Miner separate** from the node, **wallet CLI**, **graphical wallet** (MetaMask-style),
  **load generator**, **real-time topology monitor** and **visual explorer**.
- **Fee market** (blocks capped by miner policy → a queue and an auction by fee/byte).
- **Partition resilience**: multiple bridges + peer selection by network group; a **partition
  detector** (block rate, peer loss), a **secondary channel** ("beacon", ~1.5 KB per node) that warns
  the smaller side, and **spend memory** in the wallet against accidental double spends.
- **Simulator** (`go run ./cmd/sim`): step-by-step narrated scenarios and actions that really execute.
- **Animated explainer** with theory and code side by side: `docs/explanation.html` (Portuguese
  version: `docs/explicacao.html`).

Go standard library only: no external dependencies.

**Languages:** the code, the CLI and the log messages are in English. The documentation and the web
UIs (simulator, monitor/explorer, graphical wallet) are available in English and Brazilian
Portuguese; the UIs have an **EN / PT-BR** toggle.

---

## How to run everything

### Prerequisites

- **Docker** with the **Compose v2** plugin (`docker compose version`).
- **Go 1.22+**, only for the simulator and for running without Docker (`go version`).
- **Python 3**, used by the status and analysis scripts (`scripts/*.py`).
- Free ports on `127.0.0.1`: **18070** (simulator), **18080** (monitor/topology/explorer) and
  **18090** (graphical wallet).

### 1. Start the lab

```bash
docker compose up -d --build                 # 3 isolated islands (4 nodes + 1 miner each) + monitor + beacon + wallet
MEMPOOL=disk docker compose up -d --build    # same, with the mempool persisted to disk (WAL)
./scripts/status.sh                          # state of every node
```

The islands start out **isolated** (deliberate split-brain). To join them:

```bash
./scripts/merge.sh a b && ./scripts/merge.sh c a   # 2 bridges per pair (a 3rd argument changes it: merge.sh a b 3)
```

### 2. Start the simulator

The simulator runs **on your machine**, outside Docker, because it drives Docker. Run it from the repository root:

```bash
go run ./cmd/sim                      # dashboard at http://localhost:18070
go run ./cmd/sim -listen 127.0.0.1:9000 -dir /path/to/repo   # another port / another directory
go run ./cmd/sim -list                # list the scenarios
go run ./cmd/sim -run bridges          # scenario in the terminal (ENTER at each step)
go run ./cmd/sim -run double-spend -auto   # scenario in the terminal, without pauses
```

To keep it running in the background:

```bash
go build -o bin/sim ./cmd/sim && nohup bin/sim > /tmp/minibtc-sim.log 2>&1 &
pkill -x sim                          # stop the simulator
```

In the dashboard: pick a scenario and advance with **▶ next step** (the narration shows up in the orange box) or
turn on **automatic** mode. The **standalone actions** run immediately, and the log shows every command. The live
topology is on the right. The `three-islands` scenario recreates the lab from scratch; the others start from a
unified network (step above).

### 3. Open the pages

| address | what it is |
|---|---|
| http://localhost:18070 | simulator (scenarios + actions) |
| http://localhost:18080 | real-time P2P topology |
| http://localhost:18080/explorer/ | explorer: blocks, forks, mempool (the queue), balances, search by txid/height |
| http://localhost:18090 | graphical wallet (the miners' accounts and any you create) |
| `docs/explanation.html` | animated explainer (open the file in your browser; Portuguese: `docs/explicacao.html`) |

### 4. Local wallet (outside Docker), optional

```bash
go build -o bin/walletd ./cmd/walletd
bin/walletd -node http://localhost:18080/node/a-1 -listen 127.0.0.1:18091   # connected to node a-1 through the monitor
```

Keys are stored in `~/.minibtc/wallets`. The address `http://localhost:18080/node/<name>` is the
monitor's proxy to any node (the nodes do not publish ports of their own).

### 5. Shut down

```bash
pkill -x sim                                   # simulator
docker compose --profile late down             # lab (keeps the wallets volume)
docker compose --profile late down -v          # lab + Docker wallets
```

### Shortcuts

```bash
./scripts/experiment.sh        # classic 3-island scenario in the terminal (~6 min)
./scripts/rolling-update.sh    # update the image of every node without losing the chain
go test -race ./...            # tests
```

### The lab (3 islands, 13 nodes)

```
 net_a: a-1 … a-4 + miner-a (1 thread)   pays alice, carol
 net_b: b-1 … b-4 + miner-b (2 threads)  pays bob, dave
 net_c: c-1 … c-4 + miner-c (1 thread)   pays erin, frank
 late-1 (net_a, joins last)
 monitor (watches the 3 networks; no P2P)   beacon (secondary channel; no P2P)
 walletd (graphical wallet)
```

More nodes: `docker compose up -d --scale a=9 --scale b=8 --scale c=8` (the original experiment used 26).

| Phase | What happens |
|---|---|
| 0 · common trunk (`TRUNK=60`) | the islands start joined by bridges and build a common history |
| 1 · triple split-brain (`ISOLATED=90`) | bridges removed: 3 partitions, 3 competing chains |
| 2 · A + B (`AB=90`) | `a-1` joins `net_b`; the chain with less work reorganizes. Island C receives lots of tx (txgen) |
| 3 · C joins | `c-1` joins `net_a`; C reorganizes and the tx from the disconnected blocks **return to the mempool** and spread |
| 4 · latecomer | `late-1` starts from genesis, finds the network through the DNS seed and syncs |

### The simulator

`go run ./cmd/sim` runs **on your machine** (it drives Docker) and opens a dashboard at
http://localhost:18070, with the topology alongside:

| scenario | what it shows |
|---|---|
| `three-islands` | discovery, triple split-brain, reconciliation and a new node syncing from genesis |
| `split-and-reorg` | three branches with their own tx; A+B join; LOTS of tx on C do **not** make it win; hashrate does; A+B reorganize |
| `bridges` | one bridge per pair = single point of failure; two = rebalancing without a split |
| `double-spend` | the same coin spent on two islands; only one survives; alerts on the smaller side |
| `fee-market` | queue with 50-tx blocks; high vs. low fee; waiting-time analysis |

In automatic mode or **one step at a time**, every step is narrated. The standalone actions (split/join,
add/kill a node, transactions, pause/boost miners, double spend...) also really execute.
In the terminal: `go run ./cmd/sim -list` and `go run ./cmd/sim -run bridges`.

`TRUNK=0 ./scripts/experiment.sh` makes the islands start isolated from genesis. In that case, every
tx on island C spends coins that exist only on C and dies at the merge, and that is the correct behavior.

Each island has its own **DNS seed**: the network alias `seed`. Docker's embedded DNS answers `seed` with the
IPs of every container that has that alias, just as a Bitcoin DNS seed answers with several IPs.
A merge is just a `docker network connect --alias seed` of a bridge node (`./scripts/merge.sh a b`). The rest
happens on its own: the nodes re-query the seed, find each other, compare accumulated work and reorganize.

Each node opens at most **8 outbound connections** and accepts up to 32 inbound. The AddrBook holds up to 2000
addresses. With 26 nodes, the network becomes a partial mesh with an average degree of ~9.

### Wallets

**Graphical** (http://localhost:18090): create, import and remove accounts, and see the balance **in real time**
broken down into *available* (≥ N confirmations, configurable), *confirming* (x/N), *pending* (mempool) and
*immature* (reward before 10 blocks), with the history and the reversal risk from the §11 formula.
You can also send to another account or address. Keys live in the `wallets` volume (the same ones used by the
CLI and the miners); the node only ever receives signed transactions.

**CLI**:

```bash
docker compose run --rm wallet new zoe yuri
docker compose run --rm wallet list
docker compose run --rm wallet send -from bob -to zoe -amount 12.5 -fee 0.01
docker compose run --rm wallet show zoe -private
docker compose run --rm --entrypoint txgen wallet -node http://c:8080 -from bob,dave -rate 40 -duration 2m
```

### Without Docker

```bash
go build -o bin/ ./cmd/...
bin/node -name a -listen :9001 -http :8001 -datadir /tmp/a &
bin/node -name b -listen :9002 -http :8002 -addnode 127.0.0.1:9001 &
bin/miner -node http://localhost:8001 -payout alice,bob -threads 2 &
bin/walletd -node http://localhost:8001 -listen 127.0.0.1:18090 &
```

---

## Mempool: memory or disk (WAL)

| mode | how to enable | behavior |
|---|---|---|
| `memory` (default) | `-mempool memory` | pending tx live only in RAM; restarting the node loses them |
| `disk` | `-mempool disk -datadir DIR` (or `MEMPOOL=disk docker compose up -d`) | **write-ahead log**: every change goes to `DIR/mempool.wal` as it happens; periodic checkpoints to `DIR/mempool.jsonl` |

How `disk` mode works (`internal/core/mempool_wal.go`):

- **WAL:** one line per event, `add` (tx entered) or `del` (mined, conflicting, invalid after a reorg).
  On a block, the mempool records only the **difference**, not the whole mempool.
- **Group commit:** records go into a buffer and are written and synced (`fsync`) in batches every
  `-mempool-fsync` (default 200 ms). A crash loses at most that interval. With
  `-mempool-fsync 0`, `fsync` runs on every record: maximum durability, lower throughput.
- **Checkpoint** (every 60 s, or 50 thousand records, and on shutdown): the WAL is rotated (`.old`), the
  full state is written atomically and the `.old` file is deleted, without locking the mempool.
- **Recovery:** checkpoint + `wal.old` + `wal`, replayed in order. Replay is idempotent, so
  a crash at any point is safe, and a truncated last line is ignored. Afterwards, every tx is
  **revalidated** against the current chain, in parent→child order.
- **Orphans** live only in the checkpoint; if they are lost in a crash, the node requests the parent again when the child comes back.

To use a database (SQLite, bbolt...), just implement `core.MempoolJournal` (`RecordAdd`/`RecordDel`)
and the checkpoint storage.

## Partitions: what can go wrong and the defenses

During a partition each side has a valid history. At reconciliation the one with **the most work** wins,
and transactions on the losing side that conflict with the winner **vanish**, regardless of how many
confirmations they had. In the lab, alice saw 15 confirmations and lost (scenario `double-spend`). This is the CAP theorem:
Bitcoin chooses availability with eventual consistency.

| defense | protects | where |
|---|---|---|
| multiple bridges + network-group diversity (`/16`) | the network | `scripts/merge.sh`, `p2p/server.go: maintainConnections, rebalance` |
| detector: improbable block rate (Poisson) and peer loss | the recipient | `node/partition.go` → `warnings` in `/api/status` |
| "beacon" secondary channel: each node publishes height, work, tip header (verifiable PoW) and block locator | the recipient (warns within ~20 s, says since when and why it diverges) | `node/beacon.go`, `cmd/beacon` |
| wallet requires 3× the confirmations while there is an alert | the recipient | `cmd/walletd` |
| spend memory (never reuse a coin this wallet has already spent) | the honest payer | `cmd/walletd/spent.go` |

## Fee market

The miners use `-max-txs 50` (a policy, like Core's `blockmaxweight`; consensus accepts 1000).
With more demand than space, the mempool becomes a queue and blocks take the highest fee/byte first (parents
always before children). Measured at 20 tx/s, with 20% paying 50× more: **high fee, median of 2 blocks
(5 s); low fee, median of 10 blocks (60 s), p90 of 20 blocks.** `scripts/feemarket.py` runs the analysis
from the `txgen` log (`-log`).

## Scripts

| script | purpose |
|---|---|
| `experiment.sh` | classic 3-island scenario in the terminal |
| `scenario.sh` | phases of the "the smaller one becomes the main chain" scenario (`split`, `ab`, `c-load`, `c-power`, `c-merge`, `restore`) |
| `merge.sh a b [K]` / `split.sh a b` / `bridges.sh` | bridges between islands |
| `rolling-update.sh` | updates the image of every node **without losing the chain**, one island at a time |
| `status.sh` / `snap.py` | state via the monitor; wait for islands to be joined or a node to be synced |
| `feemarket.py` | waiting-time analysis per fee level |

## Layout

```
cmd/
  node/     full node: validates, stores, talks to peers, serves the API + explorer
  miner/    miner: getblocktemplate -> coinbase -> merkle -> nonces -> submitblock
  wallet/   wallet CLI (new, list, show, balance, send, label)
  walletd/  graphical wallet (local keys, real-time state via SSE)
  txgen/    load generator (UTXO fan-out, two fee levels, JSONL log)
  beacon/   secondary partition-detection channel
  sim/      simulator: step-by-step scenarios + real actions (runs on the host)
  monitor/  observer of every network: live topology (SSE) + proxy to the explorer
internal/
  core/     consensus: hash, PoW, tx, block, merkle, UTXO, block tree, reorg, txindex, mempool, store
  p2p/      network: messages, AddrBook, peers, discovery, sync, relay, orphan tx
  node/     glues core + p2p; HTTP API; embedded explorer (ui/index.html)
  wallet/   Ed25519 keys, named wallets, tx building/signing
  client/   minimal HTTP client
docs/       explanation.html / explicacao.html (animated, EN / PT-BR) · FUTURE.md / FUTURO.md (PoS, smart contracts, Lightning)
scripts/    experiment.sh · merge.sh · split.sh · status.sh · snap.py
```

## How it works (summary)

| Question | Short answer | Where |
|---|---|---|
| How does a new node find the others? | It queries the DNS seed, connects, sends `getaddr` and learns more addresses. A loop every 2 s maintains up to 8 outbound connections, with exponential backoff. | `p2p/server.go: maintainConnections, querySeeds, onAddr` |
| How does it download the chain? | The `version` handshake carries the peer's accumulated work. If it is higher: `getblocks(locator)` → `inv` (up to 500 hashes) → `getdata` → `block`, repeating until it catches up. | `core/chain.go: Locator, BlocksAfter`; `p2p/server.go: maybeSync, onInv, onBlock` |
| How does it trust what it downloaded? | It doesn't: it validates everything locally (PoW, difficulty, timestamps, merkle, signatures, double spends, coinbase value). | `core/block.go: CheckSanity`; `core/utxo.go: connectBlock` |
| Which chain counts? | The valid one with **the most accumulated work**, not the one with the most blocks. On a tie, the one seen first wins. | `core/chain.go: activateBestChain` |
| How does it switch chains? | It finds the common ancestor, disconnects blocks (undo data) and connects the new ones, validating everything. If anything fails, it marks the branch invalid and rolls back. | `core/chain.go: reorganize` |
| What about the tx from disconnected blocks? | They return to the mempool along with their descendants (unconfirmed chains), in parent→child order, and are re-announced. Those that spent outputs that do not exist on the new branch are dropped. | `core/mempool.go: Update`; `node/node.go: ProcessBlock` |
| What if the child arrives before the parent? | It becomes an orphan; the node asks the peer for the parent and adopts the child when the parent arrives. | `core/mempool.go: Add, adoptOrphans`; `p2p/server.go: onTx` |
| Who mines? | A separate process: it requests `/api/template` (parents before children, by fee/byte), builds the coinbase + merkle root, tries nonces, aborts if the tip changes, and sends `/api/block`. | `cmd/miner/main.go` |

### Node HTTP API

| Method | Route | Purpose |
|---|---|---|
| GET | `/` | visual explorer |
| GET | `/api/status` | height, tip, work, difficulty, estimated hashrate, peers |
| GET | `/api/template` / POST `/api/block` | getblocktemplate / submitblock (miner) |
| POST | `/api/tx` | submit a signed transaction |
| GET | `/api/tree?depth=N` | block tree, including forks |
| GET | `/api/block/{hash}`, `/api/block-at/{height}` | block details |
| GET | `/api/address/{addr}` | UTXOs and balance |
| GET | `/api/address/{addr}/wallet` | UTXOs with confirmations, pending in the mempool, history (wallets) |
| GET | `/api/tx/{txid}` | where the tx is: mempool (fee/byte, wait) or block (height, confirmations) |
| GET | `/api/blocks?limit=N` | block summary: tx, fees, reward, miner, fee/byte range |
| GET | `/api/balances` · `/api/mempool` · `/api/peers` · `/api/events?since=N` | explorer |
| POST | `/api/addnode` · `/api/label` | manual connection · cosmetic address label |

### Lab network parameters (`core.DevParams`)

| | mini-btc | Bitcoin |
|---|---|---|
| target time per block | 10 s | 10 min |
| difficulty adjustment | every 10 blocks (max. 4×) | every 2016 blocks (max. 4×) |
| reward / halving | 50 / 1000 blocks (total issuance ~100 thousand) | 50 / 210,000 blocks (21 million) |
| coinbase maturity | 10 blocks | 100 blocks |
| cryptography | SHA-256d + Ed25519 | SHA-256d + ECDSA/Schnorr secp256k1 |

## How complex is it?

The whitepaper's **idea** is small. What makes a real node large (Bitcoin Core has hundreds of
thousands of lines) is **adversarial robustness**. The full table is in section 10 of the explainer.

- **Simplified:** no script language (1 output = 1 address), JSON wire format, block
  limit by number of tx, O(n) `bestCandidate`, history by scanning (no address index),
  wallet keys not encrypted at rest, in-memory mempool by default (`-mempool disk`
  persists it), no automatic rebroadcast of pending tx by the wallet.
- **Missing:** headers-first, compact blocks, banning for misbehavior, anti-eclipse protection
  (new/tried buckets), LevelDB for the UTXO set, pruning, SegWit/Taproot, RBF, fee estimation.

## Tests

```bash
go test -race ./...
```

- `internal/core`: compact target, PoW, spend and double spend, forged signature, maturity, coinbase
  overpaying, reorg to the branch with the most work, tie, invalid branch with more work ignored,
  out-of-order orphans, difficulty, locator; mempool with an unconfirmed chain and topological order,
  orphan adopted when the parent arrives, **reorg returning parent + child + grandchild** (minable right after),
  tx spending a coinbase from the losing branch discarded, txindex and history across a reorg.
- `internal/node` (integration, real TCP): split-brain with 4 nodes and a latecomer node syncing
  1200 blocks.

## Next steps

See [`docs/FUTURE.md`](docs/FUTURE.md): Proof of Stake, smart contracts and the Lightning Network.
