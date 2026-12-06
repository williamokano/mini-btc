// Comando miner: processo SEPARADO do nó (como um ASIC/pool real). Pede um
// template ao nó, escolhe as transações, monta a coinbase pagando a si mesmo,
// calcula o merkle root e testa nonces até achar hash <= target. Ao achar,
// entrega o bloco ao nó, que valida e propaga para a rede.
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
}

type payout struct{ name, address string }

func main() {
	nodeURL := flag.String("node", envOr("MINIBTC_NODE", "http://localhost:8080"), "URL da API do nó")
	walletName := flag.String("wallet", "miner", "carteira que recebe as recompensas (criada se não existir)")
	payTo := flag.String("payout", "", "lista de carteiras/endereços que se revezam recebendo blocos (ex.: alice,bob,carol)")
	threads := flag.Int("threads", 1, "threads de mineração")
	tag := flag.String("tag", "", "texto gravado na coinbase")
	dir := flag.String("wallets", wallet.DefaultDir(), "diretório das carteiras")
	flag.Parse()
	log.SetFlags(log.Ltime)
	log.SetPrefix("[miner] ")

	store := wallet.Store{Dir: *dir}
	m := &miner{api: client.New(*nodeURL), threads: max(*threads, 1), tag: *tag}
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
			log.Printf("carteira %q criada em %s", t, store.Dir)
		}
		m.payouts = append(m.payouts, payout{w.Name, w.Address})
	}
	for _, p := range m.payouts {
		log.Printf("recompensas para %s (%s)", p.name, p.address)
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
			log.Printf("nó indisponível (%v); tentando de novo...", err)
			time.Sleep(2 * time.Second)
			labeled = false
			continue
		}
		if !labeled { // rótulos cosméticos para o explorador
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
				log.Printf("bloco rejeitado pelo nó: %v", err)
				continue
			}
			m.found++
			m.next++
			log.Printf("⛏  BLOCO ENCONTRADO altura=%d hash=%s txs=%d → %s [%s] (total %d)",
				tmpl.Height, res.Hash.Short(), len(block.Txs), pay.name, res.Status, m.found)
		}
	}
}

// assemble monta o bloco candidato: coinbase + tx da mempool (maior taxa/byte).
func (m *miner) assemble(t *node.Template, payTo string) *core.Block {
	m.extra++
	var txs []*core.Tx
	var fees int64
	for _, tt := range t.Txs {
		if len(txs) >= t.MaxTxs-1 {
			break
		}
		txs = append(txs, tt.Tx)
		fees += tt.Fee
	}
	extra := make([]byte, 8, 8+len(m.tag))
	binary.BigEndian.PutUint64(extra, m.extra) // extraNonce: muda o merkle root
	extra = append(extra, m.tag...)
	cb := core.NewCoinbase(t.Height, extra, []core.TxOut{{Value: t.Subsidy + fees, Address: payTo}})
	b := &core.Block{Txs: append([]*core.Tx{cb}, txs...)}
	b.Header = core.BlockHeader{
		Version: 1, PrevBlock: t.PrevHash, MerkleRoot: core.MerkleRoot(b.Txs),
		Timestamp: t.CurTime, Bits: t.Bits,
	}
	return b
}

// mine testa nonces em paralelo. Para se: achou, esgotou os 2^32 nonces, a
// ponta da rede mudou (alguém achou antes → nosso trabalho ficou obsoleto),
// ou passou 15s (para incluir tx novas e atualizar o timestamp).
func (m *miner) mine(b *core.Block, prev core.Hash) (uint32, bool) {
	target := core.TargetBytes(b.Header.Bits)
	header := b.Header.Serialize()
	var stop atomic.Bool
	var result atomic.Uint64
	var wg sync.WaitGroup

	go func() { // vigia a ponta da rede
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
		fmt.Fprintf(os.Stderr, "[miner] hashrate ≈ %.2f MH/s, blocos achados: %d\n", float64(h)/10/1e6, m.found)
	}
}
