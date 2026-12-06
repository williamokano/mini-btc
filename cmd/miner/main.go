// Command miner: a process SEPARATE from the node (like a real ASIC/pool). It asks
// the node for a template, picks the transactions, builds a coinbase paying itself,
// computes the merkle root and tries nonces until it finds hash <= target. When it
// does, it hands the block to the node, which validates it and relays it to the network.
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"minibtc/internal/client"
	"minibtc/internal/core"
	"minibtc/internal/node"
	"minibtc/internal/wallet"
)

type miner struct {
	api     *client.Client
	payouts []payout
	next    int
	threads int
	tag     string
	hashes  atomic.Uint64
	extra   uint64
	found   int
	maxTxs  int        // policy: tx limit per block (0 = consensus maximum)
	last    blockStats // selection for the last assembled block
}

// blockStats describes the "competition" for block space.
type blockStats struct {
	included   int
	backlog    int // txs left out (queue)
	fees       int64
	minFeeRate float64
	maxFeeRate float64
}

type payout struct{ name, address string }

func main() {
	nodeURL := flag.String("node", envOr("MINIBTC_NODE", "http://localhost:8080"), "node API URL")
	walletName := flag.String("wallet", "miner", "wallet that receives the rewards (created if it does not exist)")
	payTo := flag.String("payout", "", "list of wallets/addresses that take turns receiving block rewards (e.g. alice,bob,carol)")
	threads := flag.Int("threads", 1, "mining threads")
	tag := flag.String("tag", "", "text written into the coinbase")
	maxTxs := flag.Int("max-txs", 0, "policy: at most N tx per block (0 = consensus limit). Like Bitcoin Core's blockmaxweight")
	dir := flag.String("wallets", wallet.DefaultDir(), "wallets directory")
	flag.Parse()
	log.SetFlags(log.Ltime)
	log.SetPrefix("[miner] ")

	store := wallet.Store{Dir: *dir}
	m := &miner{api: client.New(*nodeURL), threads: max(*threads, 1), tag: *tag, maxTxs: *maxTxs}
	targets := []string{*walletName}
	if *payTo != "" {
		targets = strings.Split(*payTo, ",")
	}
	for _, t := range targets {
		t = strings.TrimSpace(t)
		if core.ValidAddress(t) {
			m.payouts = append(m.payouts, payout{t[:8], t})
			continue
		}
		w, created, err := store.LoadOrCreate(t)
		if err != nil {
			log.Fatal(err)
		}
		if created {
			log.Printf("wallet %q created in %s", t, store.Dir)
		}
		m.payouts = append(m.payouts, payout{w.Name, w.Address})
	}
	for _, p := range m.payouts {
		log.Printf("rewards go to %s (%s)", p.name, p.address)
	}
	m.run()
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func (m *miner) run() {
	go m.reportHashrate()
	labeled := false
	for {
		var tmpl node.Template
		if err := m.api.Get("/api/template", &tmpl); err != nil {
			log.Printf("node unavailable (%v); retrying...", err)
			time.Sleep(2 * time.Second)
			labeled = false
			continue
		}
		if !labeled { // cosmetic labels for the explorer
			for _, p := range m.payouts {
				m.api.Post("/api/label", map[string]string{"address": p.address, "name": p.name}, nil)
			}
			labeled = true
		}
		pay := m.payouts[m.next%len(m.payouts)]
		block := m.assemble(&tmpl, pay.address)
		if nonce, ok := m.mine(block, tmpl.PrevHash); ok {
			block.Header.Nonce = nonce
			var res struct {
				Hash   core.Hash
				Status string
			}
			if err := m.api.Post("/api/block", block, &res); err != nil {
				log.Printf("block rejected by the node: %v", err)
				continue
			}
			m.found++
			m.next++
			st := m.last
			log.Printf("⛏  BLOCK FOUND height=%d hash=%s → %s [%s] (total %d) | tx=%d fees=%s fee/byte %.1f..%.1f | left in queue %d",
				tmpl.Height, res.Hash.Short(), pay.name, res.Status, m.found, st.included,
				wallet.FormatCoins(st.fees), st.minFeeRate, st.maxFeeRate, st.backlog)
		}
	}
}

// assemble builds the candidate block: coinbase + mempool txs.
//
// The template already comes sorted by FEE PER BYTE (what a rational miner
// wants: maximize earnings per unit of block space), with parents always before
// children. When there are more txs than space, the miner takes the prefix: the
// best-paying ones get in, the cheap ones wait. It is an auction for block space.
func (m *miner) assemble(t *node.Template, payTo string) *core.Block {
	m.extra++
	limit := t.MaxTxs - 1 // -1: the coinbase takes one slot
	if m.maxTxs > 0 && m.maxTxs < limit {
		limit = m.maxTxs
	}
	var txs []*core.Tx
	st := blockStats{}
	for _, tt := range t.Txs {
		if len(txs) >= limit {
			break
		}
		txs = append(txs, tt.Tx)
		st.fees += tt.Fee
		r := float64(tt.Fee) / float64(tt.Size)
		if st.minFeeRate == 0 || r < st.minFeeRate {
			st.minFeeRate = r
		}
		st.maxFeeRate = max(st.maxFeeRate, r)
	}
	st.included, st.backlog = len(txs), len(t.Txs)-len(txs)
	m.last = st
	extra := make([]byte, 8, 8+len(m.tag))
	binary.BigEndian.PutUint64(extra, m.extra) // extraNonce: changes the merkle root
	extra = append(extra, m.tag...)
	cb := core.NewCoinbase(t.Height, extra, []core.TxOut{{Value: t.Subsidy + st.fees, Address: payTo}})
	b := &core.Block{Txs: append([]*core.Tx{cb}, txs...)}
	b.Header = core.BlockHeader{
		Version: 1, PrevBlock: t.PrevHash, MerkleRoot: core.MerkleRoot(b.Txs),
		Timestamp: t.CurTime, Bits: t.Bits,
	}
	return b
}

// mine tries nonces in parallel. It stops if: a solution was found, the 2^32
// nonces were exhausted, the network tip changed (someone found one first → our
// work is stale), or 15s passed (to include new txs and refresh the timestamp).
func (m *miner) mine(b *core.Block, prev core.Hash) (uint32, bool) {
	target := core.TargetBytes(b.Header.Bits)
	header := b.Header.Serialize()
	var stop atomic.Bool
	var result atomic.Uint64
	var wg sync.WaitGroup

	go func() { // watch the network tip
		deadline := time.Now().Add(15 * time.Second)
		for !stop.Load() {
			time.Sleep(300 * time.Millisecond)
			var st node.Status
			if err := m.api.Get("/api/status", &st); err == nil && st.Tip != prev {
				stop.Store(true)
			}
			if time.Now().After(deadline) {
				stop.Store(true)
			}
		}
	}()

	for i := 0; i < m.threads; i++ {
		wg.Add(1)
		go func(start uint32) {
			defer wg.Done()
			buf := make([]byte, len(header))
			copy(buf, header)
			var count uint64
			for nonce := uint64(start); nonce <= 0xffffffff; nonce += uint64(m.threads) {
				binary.BigEndian.PutUint32(buf[core.NonceOffset:], uint32(nonce))
				if core.MeetsTarget(core.DoubleSHA256(buf), &target) {
					if result.CompareAndSwap(0, nonce|1<<32) {
						stop.Store(true)
					}
					break
				}
				if count++; count&0x3fff == 0 {
					m.hashes.Add(0x4000)
					if stop.Load() {
						return
					}
				}
			}
		}(uint32(i))
	}
	wg.Wait()
	stop.Store(true)
	r := result.Load()
	return uint32(r), r != 0
}

func (m *miner) reportHashrate() {
	for range time.Tick(10 * time.Second) {
		h := m.hashes.Swap(0)
		fmt.Fprintf(os.Stderr, "[miner] hashrate ≈ %.2f MH/s, blocks found: %d\n", float64(h)/10/1e6, m.found)
	}
}
