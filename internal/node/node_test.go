package node

import (
	"io"
	"log"
	"testing"
	"time"

	"minibtc/internal/core"
	"minibtc/internal/wallet"
)

func newTestNode(t *testing.T, name string) *Node {
	t.Helper()
	n, err := New(Config{Name: name, P2PListen: "127.0.0.1:0", Params: core.TestParams, Logf: log.New(io.Discard, "", 0).Printf})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return n
}

// mineOn faz o papel do minerador: template -> coinbase -> nonce -> submit.
func mineOn(t *testing.T, n *Node, payTo string, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		tmpl := n.BuildTemplate()
		var fees int64
		txs := []*core.Tx{}
		for _, tt := range tmpl.Txs {
			txs = append(txs, tt.Tx)
			fees += tt.Fee
		}
		cb := core.NewCoinbase(tmpl.Height, []byte(n.cfg.Name), []core.TxOut{{Value: tmpl.Subsidy + fees, Address: payTo}})
		b := &core.Block{Txs: append([]*core.Tx{cb}, txs...)}
		b.Header = core.BlockHeader{Version: 1, PrevBlock: tmpl.PrevHash, MerkleRoot: core.MerkleRoot(b.Txs), Timestamp: tmpl.CurTime, Bits: tmpl.Bits}
		target := core.TargetBytes(tmpl.Bits)
		for !core.MeetsTarget(b.Hash(), &target) {
			b.Header.Nonce++
		}
		if _, err := n.SubmitBlock(b); err != nil {
			t.Fatal(err)
		}
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timeout esperando: %s", what)
}

func TestSplitBrainConvergesToMostWork(t *testing.T) {
	alice, _ := wallet.New("alice")
	bob, _ := wallet.New("bob")
	maturity := int(core.TestParams.CoinbaseMaturity)

	// Partição A: a1 <-> a2. Partição B: b1 <-> b2. Sem ligação entre elas.
	a1, a2 := newTestNode(t, "a1"), newTestNode(t, "a2")
	b1, b2 := newTestNode(t, "b1"), newTestNode(t, "b2")
	a2.P2P.AddNode(a1.P2P.Addr())
	b2.P2P.AddNode(b1.P2P.Addr())

	// Histórico comum (antes do split): coinbase da alice já madura.
	mineOn(t, a1, alice.Address, 1+maturity)
	for h := int64(1); h <= a1.Tip().Height; h++ {
		if _, err := b1.ProcessBlock(a1.Chain.BlockAtHeight(h), "histórico"); err != nil {
			t.Fatal(err)
		}
	}
	trunk := a1.Tip().Hash
	waitFor(t, "b2 copiar o tronco", func() bool { return b2.Tip().Hash == trunk })

	// Split-brain: na partição A, alice paga bob e isso é minerado.
	tx, err := wallet.BuildTx(alice, a1.Chain.UtxosFor(alice.Address), bob.Address, 1*core.Coin, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a1.SubmitTx(tx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "tx propagar para a2", func() bool { return a2.Mempool.Has(tx.ID()) })
	mineOn(t, a1, alice.Address, 2) // o 1º bloco confirma a tx
	// Tx que gasta a coinbase do ramo A: morrerá com o ramo.
	mineOn(t, a1, alice.Address, maturity)
	var branchCoinbase *core.Tx
	for _, u := range a1.Chain.UtxosFor(alice.Address) {
		if u.Coinbase && u.Mature && u.Height > int64(1+maturity) { // minerada após o tronco comum
			branchCoinbase, _ = wallet.BuildTx(alice, []core.AddressUtxo{u}, bob.Address, core.Coin, 1000)
			break
		}
	}
	if branchCoinbase == nil {
		t.Fatal("sem coinbase do ramo A")
	}
	if _, err := a1.SubmitTx(branchCoinbase); err != nil {
		t.Fatal(err)
	}

	mineOn(t, b1, bob.Address, 3*maturity+6) // B tem mais trabalho
	waitFor(t, "a2 sincronizar com a1", func() bool { return a2.Tip().Hash == a1.Tip().Hash })
	waitFor(t, "b2 sincronizar com b1", func() bool { return b2.Tip().Hash == b1.Tip().Hash })
	if a1.Tip().Work.Cmp(b1.Tip().Work) >= 0 {
		t.Fatal("cenário inválido: B deveria ter mais trabalho")
	}
	winner := b1.Tip().Hash

	// A rede se junta: um nó de A descobre um nó de B.
	a2.P2P.AddNode(b2.P2P.Addr())
	for _, n := range []*Node{a1, a2, b1, b2} {
		n := n
		waitFor(t, n.cfg.Name+" convergir para o ramo de B", func() bool { return n.Tip().Hash == winner })
	}
	// A tx confirmada só no ramo A não se perdeu: voltou à mempool e chegou a B.
	waitFor(t, "tx desfeita chegar à partição B", func() bool { return b1.Mempool.Has(tx.ID()) })
	// Já a tx que gastava coinbase do ramo A morreu junto com ele.
	if a1.Mempool.Has(branchCoinbase.ID()) {
		t.Fatal("tx que gasta coinbase de ramo abandonado deveria sumir")
	}

	// Gossip de endereços: a1 nunca foi apresentado a b1, mas aprende onde ele está.
	waitFor(t, "a1 aprender o endereço de b1 via addr", func() bool {
		for _, a := range a1.P2P.Book().All() {
			if a.Addr == b1.P2P.Addr() {
				return true
			}
		}
		return false
	})

	// A rede unificada segue minerando e confirma a tx.
	mineOn(t, b1, bob.Address, 1)
	for _, n := range []*Node{a1, a2, b2} {
		n := n
		waitFor(t, n.cfg.Name+" receber o bloco novo", func() bool { return n.Tip().Hash == b1.Tip().Hash })
	}
	if a1.Mempool.Has(tx.ID()) {
		t.Fatal("tx confirmada deveria sair da mempool")
	}
}

func TestLateJoinerSyncsFromScratch(t *testing.T) {
	m, _ := wallet.New("m")
	a := newTestNode(t, "a")
	mineOn(t, a, m.Address, 1200) // > 2 lotes de 500 inv
	late := newTestNode(t, "late")
	late.P2P.AddNode(a.P2P.Addr())
	waitFor(t, "nó novo baixar a cadeia inteira", func() bool { return late.Tip().Hash == a.Tip().Hash })
}
