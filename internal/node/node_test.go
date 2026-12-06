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

// mineOn plays the miner's role: template -> coinbase -> nonce -> submit.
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
	t.Fatalf("timed out waiting for: %s", what)
}

func TestSplitBrainConvergesToMostWork(t *testing.T) {
	alice, _ := wallet.New("alice")
	bob, _ := wallet.New("bob")
	maturity := int(core.TestParams.CoinbaseMaturity)

	// Partition A: a1 <-> a2. Partition B: b1 <-> b2. No link between them.
	a1, a2 := newTestNode(t, "a1"), newTestNode(t, "a2")
	b1, b2 := newTestNode(t, "b1"), newTestNode(t, "b2")
	a2.P2P.AddNode(a1.P2P.Addr())
	b2.P2P.AddNode(b1.P2P.Addr())

	// Shared history (before the split): alice's coinbase is already mature.
	mineOn(t, a1, alice.Address, 1+maturity)
	for h := int64(1); h <= a1.Tip().Height; h++ {
		if _, err := b1.ProcessBlock(a1.Chain.BlockAtHeight(h), "history"); err != nil {
			t.Fatal(err)
		}
	}
	trunk := a1.Tip().Hash
	waitFor(t, "b2 to copy the trunk", func() bool { return b2.Tip().Hash == trunk })

	// Split-brain: in partition A, alice pays bob and it gets mined.
	tx, err := wallet.BuildTx(alice, a1.Chain.UtxosFor(alice.Address), bob.Address, 1*core.Coin, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a1.SubmitTx(tx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "tx to propagate to a2", func() bool { return a2.Mempool.Has(tx.ID()) })
	mineOn(t, a1, alice.Address, 2) // the 1st block confirms the tx
	// A tx spending branch A's coinbase: it will die with the branch.
	mineOn(t, a1, alice.Address, maturity)
	var branchCoinbase *core.Tx
	for _, u := range a1.Chain.UtxosFor(alice.Address) {
		if u.Coinbase && u.Mature && u.Height > int64(1+maturity) { // mined after the shared trunk
			branchCoinbase, _ = wallet.BuildTx(alice, []core.AddressUtxo{u}, bob.Address, core.Coin, 1000)
			break
		}
	}
	if branchCoinbase == nil {
		t.Fatal("no coinbase from branch A")
	}
	if _, err := a1.SubmitTx(branchCoinbase); err != nil {
		t.Fatal(err)
	}

	mineOn(t, b1, bob.Address, 3*maturity+6) // B has more work
	waitFor(t, "a2 to sync with a1", func() bool { return a2.Tip().Hash == a1.Tip().Hash })
	waitFor(t, "b2 to sync with b1", func() bool { return b2.Tip().Hash == b1.Tip().Hash })
	if a1.Tip().Work.Cmp(b1.Tip().Work) >= 0 {
		t.Fatal("invalid scenario: B should have more work")
	}
	winner := b1.Tip().Hash

	// The network merges: a node in A discovers a node in B.
	a2.P2P.AddNode(b2.P2P.Addr())
	for _, n := range []*Node{a1, a2, b1, b2} {
		n := n
		waitFor(t, n.cfg.Name+" to converge to branch B", func() bool { return n.Tip().Hash == winner })
	}
	// The tx confirmed only on branch A was not lost: it returned to the mempool and reached B.
	waitFor(t, "undone tx to reach partition B", func() bool { return b1.Mempool.Has(tx.ID()) })
	// The tx spending branch A's coinbase, however, died along with it.
	if a1.Mempool.Has(branchCoinbase.ID()) {
		t.Fatal("a tx spending a coinbase from an abandoned branch should disappear")
	}

	// Address gossip: a1 was never introduced to b1, but learns where it is.
	waitFor(t, "a1 to learn b1's address via addr", func() bool {
		for _, a := range a1.P2P.Book().All() {
			if a.Addr == b1.P2P.Addr() {
				return true
			}
		}
		return false
	})

	// The unified network keeps mining and confirms the tx.
	mineOn(t, b1, bob.Address, 1)
	for _, n := range []*Node{a1, a2, b2} {
		n := n
		waitFor(t, n.cfg.Name+" to receive the new block", func() bool { return n.Tip().Hash == b1.Tip().Hash })
	}
	if a1.Mempool.Has(tx.ID()) {
		t.Fatal("a confirmed tx should leave the mempool")
	}
}

func TestLateJoinerSyncsFromScratch(t *testing.T) {
	m, _ := wallet.New("m")
	a := newTestNode(t, "a")
	mineOn(t, a, m.Address, 1200) // > 2 batches of 500 inv
	late := newTestNode(t, "late")
	late.P2P.AddNode(a.P2P.Addr())
	waitFor(t, "new node to download the whole chain", func() bool { return late.Tip().Hash == a.Tip().Hash })
}
