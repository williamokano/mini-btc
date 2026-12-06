**English** | [Português (Brasil)](FUTURO.md)

# Roadmap: where to take mini-btc

Three evolutions, from the most "local" (swapping the consensus engine) to the most "external" (an
entire network on top of the chain). Each section covers **what changes conceptually**, **what changes
in our code** (with Go sketches) and **how it changes usage**.

> Recommended order: **scripts (2a) → Lightning (3) → PoS (1) → full VM (2b)**. Lightning
> depends on scripts. PoS and the VM are independent, but each one on its own is already a large project.

---

## 1. From Proof of Work to Proof of Stake

### The idea

In PoW, the right to propose the next block is **bought with energy** (finding the nonce). In PoS, it is
**drawn at random in proportion to the coins locked up** (stake) by validators. Security no longer comes
from "rewriting costs electricity" and instead comes from "cheating makes you **lose your stake**" (slashing).

| | PoW (today) | PoS |
|---|---|---|
| who proposes | whoever finds `hash ≤ target` | the validator drawn for the *slot* |
| clock | random blocks (~10 s) | fixed slots (e.g. 4 s), epochs of N slots |
| fork choice | most accumulated work | LMD-GHOST (greatest vote weight) + finalized checkpoints |
| finality | probabilistic (wait z blocks) | **economic**: once 2/3 of the stake has voted, reverting costs ≥ 1/3 of the stake |
| attack | 51% of the hashrate | 1/3 of the stake prevents finality; 2/3 can rewrite (and get punished) |
| new problems | (not applicable) | *nothing at stake*, *long-range attack*, *weak subjectivity* |

### Code changes

- [ ] **Validator state** (`internal/core/validators.go`): a set `{pubkey → stake, active since, exiting at}`, derived from the chain like the UTXO set and undone on reorgs (needs undo data, just like `blockUndo`).
- [ ] **New transaction types**: `Deposit` (locks coins and registers the validator key), `Exit` (starts the exit with a delay of N epochs) and `Slash` (carries the proof of an offense).
- [ ] **New header**: `Bits`/`Nonce` go away; `Slot`, `Proposer`, `RandaoReveal` and the proposer's signature come in.

```go
type BlockHeader struct {
	Version      uint32
	PrevBlock    Hash
	MerkleRoot   Hash
	StateRoot    Hash   // commitment to the validator set
	Slot         uint64 // replaces Timestamp+Nonce: time is "slot = (now-genesis)/SlotDuration"
	Proposer     Bytes  // pubkey of the selected validator
	RandaoReveal Bytes  // proposer's signature over the epoch: source of randomness
	Signature    Bytes  // proposer's signature over the header
}
```

- [ ] **Proposer selection** (replaces `CheckSanity`/PoW): the seed comes from the accumulated RANDAO, and the choice is weighted by stake.

```go
func ProposerForSlot(vs []Validator, seed Hash, slot uint64) Validator {
	h := DoubleSHA256(append(seed[:], u64(slot)...))
	r := new(big.Int).Mod(HashToBig(h), totalStake(vs))
	for _, v := range vs { // sampling proportional to stake
		if r.Cmp(big.NewInt(v.Stake)) < 0 {
			return v
		}
		r.Sub(r, big.NewInt(v.Stake))
	}
	panic("unreachable")
}

// in acceptBlock, in place of the PoW check:
want := ProposerForSlot(c.validatorsAt(parent), c.seedAt(parent), b.Header.Slot)
if !bytes.Equal(want.PubKey, b.Header.Proposer) || !ed25519.Verify(want.PubKey, headerHash, b.Header.Signature) {
	return errors.New("wrong proposer or invalid signature")
}
```

- [ ] **Attestations** (new P2P message `attestation`): every slot, a committee votes on `{head I see, source checkpoint, target checkpoint}`.
- [ ] **Fork choice** (`activateBestChain`): replace `chainWork` with **LMD-GHOST**. Starting from the last finalized checkpoint, walk down choosing the child whose subtree has the most stake voting for it (each validator's latest vote).
- [ ] **Casper FFG finality**: a checkpoint with ≥ 2/3 of the stake becomes *justified*; two in a row, *finalized*. **Never reorganize below the finalized checkpoint.** This changes split-brain: if each partition has < 2/3, neither finalizes. When they rejoin, GHOST chooses, and the side that finalized, if any, wins.
- [ ] **Slashing**: verifiable proofs of (a) two signed proposals for the same slot; (b) double votes or "surround votes". The `Slash` tx burns part of the offender's stake and rewards the whistleblower.
- [ ] **`cmd/miner` → `cmd/validator`**: instead of a nonce loop, a slot clock: "is it my slot? build and sign the block"; "am I on the committee? attest".
- [ ] **Weak subjectivity**: a new node needs a recent checkpoint from a trusted source (`-checkpoint` flag), because old keys of validators that have already exited can forge an entire alternative history for free (*long-range attack*).

**Incremental path:** (1) *Proof of Authority*: a fixed list of validators taking turns, just to swap the engine; (2) stake-weighted selection with deposits; (3) attestations + LMD-GHOST; (4) finality; (5) slashing.

### How usage changes

- The hardware race and the energy expenditure go away; "mining" becomes "lock up coins and stay online".
- Confirmation becomes **finality** within minutes, instead of "wait 6 blocks and hope".
- Being offline incurs small penalties; signing two contradictory things (e.g. running the same validator on two machines) incurs heavy slashing.
- The initial coin distribution matters much more: whoever holds stake governs block production.

---

## 2. Smart contracts: from ledger to computer

There are two paths. They are not mutually exclusive: the first is a prerequisite for Lightning.

### 2a. Bitcoin-style scripts (UTXO + stack language)

Today an output says "pay this address" and `VerifyInput` has a single rule. With scripts, the output
carries a **predicate** (`locking script`) and the input brings the data that satisfies it
(`unlocking script`/witness). It is deliberately not Turing-complete: no loops, predictable cost.

- [ ] `TxOut.Address string` → `TxOut.Script []byte`; `TxIn.PubKey/Sig` → `TxIn.Witness [][]byte`.
- [ ] Stack interpreter (`internal/script`) with minimal opcodes: `DUP`, `HASH256`, `EQUALVERIFY`, `CHECKSIG`, `CHECKMULTISIG`, `CHECKLOCKTIMEVERIFY`, `CHECKSEQUENCEVERIFY`, `IF/ELSE`, `SHA256`.
- [ ] `Tx.LockTime` and `TxIn.Sequence` (absolute and relative timelocks).
- [ ] **Fix malleability**: today `TxID = hash(tx with signatures)`. For Lightning, the txid must exclude the witness (as in SegWit); otherwise a third party can alter the signature, change the txid and invalidate pre-signed child transactions.

```go
func Execute(locking []byte, witness [][]byte, tx *Tx, inIdx int) error {
	stack := append([][]byte{}, witness...)
	for pc := 0; pc < len(locking); pc++ {
		switch op := locking[pc]; op {
		case OP_HASH256:
			top := pop(&stack)
			h := DoubleSHA256(top)
			push(&stack, h[:])
		case OP_EQUALVERIFY:
			if !bytes.Equal(pop(&stack), pop(&stack)) {
				return errors.New("EQUALVERIFY failed")
			}
		case OP_CHECKSIG:
			pub, sig := pop(&stack), pop(&stack)
			sh := tx.SigHash() // with scripts: per-input sighash, with flags
			push(&stack, boolBytes(ed25519.Verify(pub, sh[:], sig)))
		case OP_CHECKLOCKTIMEVERIFY:
			if int64(tx.LockTime) < scriptNum(peek(stack)) {
				return errors.New("timelock has not expired yet")
			}
		// ...
		}
	}
	return requireTrue(stack)
}
```

With this alone you can already build: 2-of-3 multisig (shared custody), escrow with a deadline, payment
conditioned on revealing a secret (HTLC) and vaults with a withdrawal delay.

### 2b. Full virtual machine (Ethereum-style)

- [ ] **Account model** alongside the UTXO model (or instead of it): `{address → balance, nonce, code, storage}`.
- [ ] **State root** in the header (`StateRoot`): a Merkle tree (Patricia or *sparse*) over all accounts, so that a light client can prove a balance.
- [ ] **Deterministic VM**: WebAssembly via a pure-Go runtime (e.g. wazero) with *host functions* `storage_get/set`, `transfer`, `caller`, `emit_log`. Forbidden: non-deterministic floats, wall-clock time, map iteration, network access.
- [ ] **Gas**: every instruction and storage access costs gas; the tx declares `gasLimit` and `gasPrice`; running out of gas reverts the execution, but the fee is still charged. This solves the halting problem (infinite loop) economically.
- [ ] **Tx types** `Deploy{code}` and `Call{to, data, value}`; **receipts** (`receiptsRoot`) with logs/events.
- [ ] **Reorg with state**: `blockUndo` becomes a *journal* of storage writes, or per-block snapshots.
- [ ] Block limit by **total gas**, not by number of tx.

```go
func (c *Chain) applyCall(st *State, tx *CallTx) (*Receipt, error) {
	acc := st.Get(tx.To)
	vm := wasm.New(acc.Code, hostFuncs(st, tx), tx.GasLimit)
	ret, gasUsed, err := vm.Invoke("main", tx.Data)
	st.Debit(tx.From, gasUsed*tx.GasPrice) // pays even if it fails
	if err != nil {
		st.RevertTo(snapshot) // effects undone, fee kept
		return &Receipt{Status: 0, GasUsed: gasUsed}, nil
	}
	return &Receipt{Status: 1, GasUsed: gasUsed, Return: ret, Logs: vm.Logs()}, nil
}
```

### How usage changes

- The node stops merely **verifying** and starts **executing third-party programs**: validation gets more expensive and state grows with no natural bound (hence *state rent*, *stateless clients*, etc.).
- Tokens, decentralized exchanges, lending, NFTs and DAOs appear, and so does **MEV**: whoever orders the tx (miner/validator) can extract value by reordering them.
- Contract bugs become irreversible losses: auditing and formal verification become part of development.

---

## 3. Lightning Network (layer 2)

> **Terminology:** Lightning is **not a sidechain**. It is a network of **payment channels**
> (layer 2): transactions happen off-chain, but they are guaranteed by valid transactions
> **on the main chain itself**. A *sidechain* (Liquid, RSK) is **another blockchain**, with
> its own consensus, linked by a *two-way peg* (coins are locked on the main chain and issued on the
> sidechain). A sidechain's security depends on its federation/consensus; Lightning's
> depends only on the main chain. See the note at the end.

### The idea

Alice and Bob lock coins in a **2-of-2** output (*funding tx*, on-chain). From then on they exchange,
**off-chain**, signed transactions that redistribute that balance (*commitment txs*). Each
new version revokes the previous one. Only opening and closing go on-chain: thousands of
instant payments become 2 on-chain transactions.

```
on-chain:   [funding 2-of-2: 10 coins] ──────────────────────────► [close: A=3, B=7]
off-chain:        A=10,B=0 → A=9,B=1 → A=6,B=4 → ... → A=3,B=7   (each state signed by both)
```

Payments between parties that do **not** have a direct channel go through intermediaries using **HTLCs**
("pay me if you reveal the secret `s` such that `sha256(s) = H`, otherwise refund after block T"). The
secret travels back along the path and everyone gets paid atomically, or no one does.

### On-chain prerequisites (from item 2a)

- [ ] `CHECKMULTISIG` (2-of-2), `CHECKLOCKTIMEVERIFY`, `CHECKSEQUENCEVERIFY` and a `SHA256`/`EQUAL` hashlock.
- [ ] TxID without the witness (no malleability), because the commitments spend a funding tx that has not even been published yet.

### Components (a new binary, `cmd/lnd`)

- [ ] **Channel**: funding, **asymmetric** commitments (each side has its own version, with its own balance locked by a CSV delay) and **revocation keys**. If someone publishes an old state, the other party has T blocks to use the revealed key and take **everything** (*justice tx*).
- [ ] **Its own P2P protocol** between Lightning nodes: `open_channel`, `accept_channel`, `funding_signed`, `update_add_htlc`, `commitment_signed`, `revoke_and_ack`, `shutdown`.
- [ ] **Channel gossip** (`channel_announcement`, `channel_update` with fees) to build the network graph.
- [ ] **Routing**: Dijkstra over the graph, weighted by fees and timelocks; **onion routing** (Sphinx) so that each hop knows only the previous and the next one.
- [ ] **Invoices**: the recipient generates `s` and publishes `H = sha256(s)` + amount.
- [ ] **Chain monitoring**: watch the funding tx; react to fraudulent closes (or delegate to a *watchtower*).

```go
// HTLC as a script (pseudo-opcodes from item 2a):
// IF   SHA256 <H> EQUALVERIFY <pub_bob> CHECKSIG          // Bob redeems by revealing s
// ELSE <T> CHECKLOCKTIMEVERIFY DROP <pub_alice> CHECKSIG  // Alice reclaims after block T
func HTLCScript(h Hash, receiver, sender []byte, expiry uint32) []byte { /* ... */ }

type Channel struct {
	FundingOutpoint core.OutPoint
	Capacity        int64
	LocalBalance    int64
	RemoteBalance   int64
	CommitHeight    uint64
	PendingHTLCs    []HTLC
	RevocationStore [][32]byte // revocation secrets the peer has handed us
}
```

### How usage changes

- **Instant** payments (milliseconds), with fees of fractions of a satoshi; enables micropayments and money *streaming*.
- But **liquidity matters**: you can only receive if the other side of the channel has balance; capital stays locked in channels.
- You must be **online** (or have a watchtower) to defend yourself against fraudulent closes.
- The blockchain becomes a **court of last resort**: almost never invoked, but the credible threat of invoking it keeps everyone honest.
- Privacy improves (off-chain payments, onion routing), but open channels are public.

### Note: what if we want a real sidechain?

- [ ] A second mini-btc instance with a different `NetworkID` and genesis.
- [ ] *Peg-in*: lock coins on the main chain in an output controlled by a multisig federation (or, ideally, by a *drivechain*/SPV proof); the sidechain issues the equivalent upon seeing the proof.
- [ ] *Peg-out*: burn on the sidechain and release on the main chain after a contest period.
- [ ] Benefit: experiment with new rules (fast blocks, contracts) without changing the main chain. Cost: the security of the coins on the sidechain is that of the federation, not that of the main chain's PoW.

---

## 4. Robustness of the current implementation (technical debt)

- [ ] **Headers-first**: download and validate only headers first, then fetch blocks in parallel from several peers.
- [ ] **Compact blocks** (BIP152): announce blocks with short IDs of the tx the peer already has in its mempool.
- [ ] **Misbehavior scoring + banning** (invalid blocks, malformed messages, orphan spam).
- [ ] **Anti-eclipse AddrBook**: *new/tried* buckets per network group, *feeler* connections, persist `peers.json`.
- [ ] **UTXO set on disk** (Pebble/LevelDB) and **undo data on disk**, so the chain is not reprocessed at startup.
- [ ] O(log n) `bestCandidate` with an ordered set of tips.
- [ ] Binary wire format, with magic bytes and checksum; transport encryption (BIP324).
- [x] Mempool with unconfirmed chains, orphan pool and parent→child order in the template (done).
- [ ] RBF (replace-by-fee) and fee estimation.
- [x] Persist the mempool to disk (`-mempool disk`): write-ahead log with group commit + checkpoints.
- [ ] Make the wallet **rebroadcast** unconfirmed tx (in the lab, 906 low-fee tx were
      lost when every node was restarted in memory mode).
- [ ] A database-backed `MempoolJournal` implementation (SQLite/bbolt), if the mempool grows very large.
- [ ] Beacon with full headers from the divergence point onward (today only the tip has its PoW verified)
      and multiple independent channels (mirrored HTTP, DNS TXT, Nostr...).
- [ ] Native desktop wallet with [Gio](https://gioui.org) (immediate mode, GPU), reusing the `walletd` logic.
- [ ] Block limit by bytes/weight.
