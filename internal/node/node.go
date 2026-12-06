// Package node combines chain + mempool + network and exposes an HTTP API (the
// equivalent of bitcoind's RPC) used by the miner, the wallet and the visual
// explorer.
package node

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"minibtc/internal/core"
	"minibtc/internal/p2p"
)

type Config struct {
	Name       string
	DataDir    string // empty = memory only
	P2PListen  string
	HTTPListen string
	DNSSeeds   []string
	Peers      []string
	Beacon     string // secondary channel (beacon) URL (optional)
	// Mempool: "memory" (default; pending txs are lost if the node restarts) or
	// "disk" (write-ahead log in DataDir/mempool.wal + checkpoints in
	// mempool.jsonl; on startup it reloads, revalidating everything).
	Mempool string
	// MempoolFsync: WAL group-commit interval (0 = fsync on every record).
	MempoolFsync time.Duration
	Params       *core.Params
	Logf         func(format string, args ...any)
}

type Event struct {
	Seq  int64  `json:"seq"`
	Time int64  `json:"time"` // ms
	Kind string `json:"kind"`
	Msg  string `json:"msg"`
}

type Node struct {
	cfg     Config
	Chain   *core.Chain
	Mempool *core.Mempool
	P2P     *p2p.Server
	store   *core.Store
	started time.Time

	evMu   sync.Mutex
	events []Event
	evSeq  int64

	labelMu sync.Mutex
	labels  map[string]string // address -> name (cosmetic, local)

	partition partitionDetector

	wal       *core.MempoolWAL // nil = in-memory mempool only
	stopSaver chan struct{}
}

func New(cfg Config) (*Node, error) {
	if cfg.Params == nil {
		cfg.Params = core.DevParams
	}
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	n := &Node{cfg: cfg, Chain: core.NewChain(cfg.Params), labels: map[string]string{}, started: time.Now()}
	if cfg.DataDir != "" {
		store, blocks, err := core.OpenStore(cfg.DataDir)
		if err != nil {
			return nil, err
		}
		for _, b := range blocks {
			n.Chain.ProcessBlock(b)
		}
		n.Chain.AttachStore(store)
		n.store = store
		if len(blocks) > 0 {
			t := n.Chain.Tip()
			n.event("chain", "reloaded %d blocks from disk; height %d", len(blocks), t.Height)
		}
	}
	n.Mempool = core.NewMempool(n.Chain)
	switch cfg.Mempool {
	case "", "memory":
	case "disk":
		if cfg.DataDir == "" {
			return nil, errors.New("-mempool disk requires -datadir")
		}
		saved, replayed, err := core.LoadMempoolState(cfg.DataDir)
		if err != nil {
			return nil, fmt.Errorf("reading the saved mempool: %w", err)
		}
		if len(saved) > 0 || replayed > 0 {
			restored, orphans := n.Mempool.Restore(saved)
			n.event("mempool", "mempool recovered from disk (checkpoint + %d WAL records): %d tx, %d restored, %d orphans, %d dropped (confirmed or invalidated while the node was down)",
				replayed, len(saved), restored, orphans, len(saved)-restored-orphans)
		}
		wal, err := core.OpenMempoolWAL(cfg.DataDir, cfg.MempoolFsync)
		if err != nil {
			return nil, err
		}
		n.wal = wal
		n.Mempool.SetJournal(wal)
		if err := wal.Checkpoint(n.Mempool.Snapshot); err != nil { // start with a clean WAL
			return nil, err
		}
	default:
		return nil, fmt.Errorf("-mempool must be memory or disk (got %q)", cfg.Mempool)
	}
	n.P2P = p2p.NewServer(p2p.Config{
		Network:    cfg.Params.NetworkID,
		ListenAddr: cfg.P2PListen,
		DNSSeeds:   cfg.DNSSeeds,
		Peers:      cfg.Peers,
		UserAgent:  "/minibtc:0.1/" + cfg.Name,
		Logf:       cfg.Logf,
		OnEvent:    func(kind, msg string) { n.recordEvent(kind, msg) },
	}, n)
	return n, nil
}

func (n *Node) Start() error {
	if err := n.P2P.Start(); err != nil {
		return err
	}
	if n.cfg.Beacon != "" {
		go n.beaconLoop(n.cfg.Beacon)
	}
	if n.wal != nil {
		n.stopSaver = make(chan struct{})
		go func() { // checkpoints: every interval or when the WAL grows large
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			last := time.Now()
			for {
				select {
				case <-t.C:
					if time.Since(last) >= checkpointInterval || n.wal.Records() >= checkpointRecords {
						n.checkpointMempool()
						last = time.Now()
					}
				case <-n.stopSaver:
					return
				}
			}
		}()
	}
	go func() { // evaluate partition signals periodically (emits events)
		for range time.Tick(10 * time.Second) {
			n.Warnings()
		}
	}()
	n.event("node", "node %s started; p2p on %s; genesis %s", n.cfg.Name, n.P2P.Addr(), n.Chain.GenesisHash().Short())
	return nil
}

var (
	checkpointInterval = 60 * time.Second
	checkpointRecords  = 50_000
)

// checkpointMempool writes the full state and restarts the WAL ("disk" mode).
func (n *Node) checkpointMempool() {
	if n.wal == nil {
		return
	}
	if err := n.wal.Checkpoint(n.Mempool.Snapshot); err != nil {
		n.event("mempool", "mempool checkpoint error: %v", err)
	}
}

func (n *Node) Stop() {
	if n.stopSaver != nil {
		close(n.stopSaver)
	}
	if n.wal != nil {
		n.checkpointMempool()
		n.wal.Close()
		n.cfg.Logf("[mempool] final checkpoint: %d tx written", n.Mempool.Len())
	}
	n.P2P.Stop()
	if n.store != nil {
		n.store.Close()
	}
}

func (n *Node) event(kind, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	n.cfg.Logf("[%s] %s", kind, msg)
	n.recordEvent(kind, msg)
}

func (n *Node) recordEvent(kind, msg string) {
	n.evMu.Lock()
	defer n.evMu.Unlock()
	n.evSeq++
	n.events = append(n.events, Event{n.evSeq, time.Now().UnixMilli(), kind, msg})
	if len(n.events) > 300 {
		n.events = n.events[len(n.events)-300:]
	}
}

func (n *Node) Events(since int64) []Event {
	n.evMu.Lock()
	defer n.evMu.Unlock()
	var out []Event
	for _, e := range n.events {
		if e.Seq > since {
			out = append(out, e)
		}
	}
	return out
}

// ---- p2p.Backend ----

func (n *Node) Tip() core.TipInfo                { return n.Chain.Tip() }
func (n *Node) GenesisHash() core.Hash           { return n.Chain.GenesisHash() }
func (n *Node) Locator() []core.Hash             { return n.Chain.Locator() }
func (n *Node) HasBlock(h core.Hash) bool        { return n.Chain.HasBlock(h) }
func (n *Node) GetBlock(h core.Hash) *core.Block { return n.Chain.GetBlock(h) }
func (n *Node) HasTx(h core.Hash) bool           { return n.Mempool.Has(h) }
func (n *Node) GetTx(h core.Hash) *core.Tx       { return n.Mempool.Get(h) }
func (n *Node) BlocksAfter(l []core.Hash, s core.Hash, max int) []core.Hash {
	return n.Chain.BlocksAfter(l, s, max)
}

// ProcessBlock validates/inserts the block and keeps the mempool consistent.
func (n *Node) ProcessBlock(b *core.Block, source string) (*core.ProcessResult, error) {
	res, err := n.Chain.ProcessBlock(b)
	if err != nil {
		return res, err
	}
	if res.TipChanged {
		n.Mempool.Update(res)
		// Txs from undone blocks that returned to the mempool must be
		// re-announced (the other partition may never have seen them). From
		// the oldest block to the newest: parents are announced before children.
		returned, dropped := 0, 0
		for i := len(res.Disconnected) - 1; i >= 0; i-- {
			for _, tx := range res.Disconnected[i].Txs[1:] {
				if id := tx.ID(); n.Mempool.Has(id) {
					returned++
					n.P2P.AnnounceTx(id, nil)
				} else {
					dropped++
				}
			}
		}
		tip := n.Chain.Tip()
		if len(res.Disconnected) > 0 {
			n.event("reorg", "REORG! %d block(s) disconnected, %d connected: the branch from %s has more work. New tip %s (height %d). Txs from undone blocks: %d returned to the mempool, %d dropped (already confirmed on the new branch or invalid on it)",
				len(res.Disconnected), len(res.Connected), source, tip.Hash.Short(), tip.Height, returned, dropped)
		} else if len(res.Connected) == 1 || tip.Height%25 == 0 {
			n.event("block", "new tip %s height %d (from %s, %d tx)", tip.Hash.Short(), tip.Height, source, len(b.Txs))
		}
	} else if res.Status == core.StatusSideChain {
		n.event("fork", "block %s from %s stored on a side branch (less work)", res.Hash.Short(), source)
	} else if res.Status == core.StatusOrphan {
		n.event("orphan", "orphan block %s from %s: unknown parent, requesting ancestors", res.Hash.Short(), source)
	}
	return res, nil
}

// AcceptTx puts the tx in the mempool. If it "unlocks" orphans (children that
// arrived before it), those are accepted and announced too.
func (n *Node) AcceptTx(tx *core.Tx, source string) (core.Hash, error) {
	accepted, err := n.Mempool.Add(tx)
	if err != nil {
		return tx.ID(), err
	}
	for _, id := range accepted[1:] {
		n.P2P.AnnounceTx(id, nil)
	}
	return accepted[0], nil
}

// MissingParents: unknown parents of an orphan tx (the network requests them from the peer).
func (n *Node) MissingParents(tx *core.Tx) []core.Hash { return n.Mempool.MissingParents(tx) }

// SubmitBlock is used by the local miner (equivalent to submitblock).
func (n *Node) SubmitBlock(b *core.Block) (*core.ProcessResult, error) {
	res, err := n.ProcessBlock(b, "local-miner")
	if err == nil && res.Status == core.StatusNewTip {
		n.P2P.AnnounceBlock(res.Hash, nil)
	}
	return res, err
}

// SubmitTx is used by the wallet (equivalent to sendrawtransaction).
func (n *Node) SubmitTx(tx *core.Tx) (core.Hash, error) {
	id, err := n.AcceptTx(tx, "api")
	if err == nil {
		n.P2P.AnnounceTx(id, nil)
	}
	return id, err
}

func (n *Node) SetLabel(addr, name string) {
	n.labelMu.Lock()
	defer n.labelMu.Unlock()
	n.labels[addr] = name
}

func (n *Node) Labels() map[string]string {
	n.labelMu.Lock()
	defer n.labelMu.Unlock()
	out := make(map[string]string, len(n.labels))
	for k, v := range n.labels {
		out[k] = v
	}
	return out
}

func (n *Node) MempoolIDs() []core.Hash {
	var ids []core.Hash
	for _, e := range n.Mempool.Entries() {
		ids = append(ids, e.ID)
	}
	return ids
}
