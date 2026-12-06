package core

import (
	"crypto/ed25519"
	"errors"
	"testing"
)

// spendOut spends output idx of parent (full value minus fee) to "to".
func spendOut(k key, parent *Tx, idx uint32, to string, fee int64) *Tx {
	v := parent.Outputs[idx].Value - fee
	tx := &Tx{Version: 1, Inputs: []TxIn{{Prev: OutPoint{parent.ID(), idx}, PubKey: Bytes(k.pub)}}, Outputs: []TxOut{{Value: v, Address: to}}}
	sh := tx.SigHash()
	tx.Inputs[0].Sig = ed25519.Sign(k.priv, sh[:])
	return tx
}

// matureChain creates a chain in which block 1's coinbase (paying k) can already be spent.
func matureChain(t *testing.T, k key) (*Chain, *Block) {
	c := NewChain(TestParams)
	blocks := buildBranch(t, c, c.GenesisHash(), 1, int(TestParams.CoinbaseMaturity)+1, k.addr, 0)
	return c, blocks[0]
}

func TestMempoolAcceptsUnconfirmedChain(t *testing.T) {
	a := newKey(t, 1)
	c, b1 := matureChain(t, a)
	mp := NewMempool(c)
	parent := spendOut(a, b1.Txs[0], 0, a.addr, 1000) // low fee
	child := spendOut(a, parent, 0, a.addr, 5*Coin)   // high fee
	grandchild := spendOut(a, child, 0, a.addr, 1000)
	for _, tx := range []*Tx{parent, child, grandchild} {
		if _, err := mp.Add(tx); err != nil {
			t.Fatalf("chained tx rejected: %v", err)
		}
	}
	// Double spend of an output that exists only in the mempool.
	if _, err := mp.Add(spendOut(a, parent, 0, a.addr, 2000)); err == nil {
		t.Fatal("mempool conflict accepted")
	}
	// The child pays more, but the parent must come first in the block.
	e := mp.Entries()
	if len(e) != 3 || e[0].ID != parent.ID() || e[1].ID != child.ID() || e[2].Depth != 2 {
		t.Fatalf("wrong topological order: %v %v %v", e[0].ID.Short(), e[1].ID.Short(), e[2].ID.Short())
	}
	// And a block built in that order is valid.
	var txs []*Tx
	for _, x := range e {
		txs = append(txs, x.Tx)
	}
	tip := c.Tip()
	b := mine(t, c, tip.Hash, tip.Height+1, a.addr, ts(tip.Height+1), txs...)
	mustProcess(t, c, b)
	if c.Tip().Hash != b.Hash() {
		t.Fatal("block with a tx chain did not become the tip")
	}
}

func TestOrphanTxAdoptedWhenParentArrives(t *testing.T) {
	a := newKey(t, 1)
	c, b1 := matureChain(t, a)
	mp := NewMempool(c)
	parent := spendOut(a, b1.Txs[0], 0, a.addr, 1000)
	child := spendOut(a, parent, 0, a.addr, 1000)
	if _, err := mp.Add(child); !errors.Is(err, ErrOrphanTx) {
		t.Fatalf("expected ErrOrphanTx, got %v", err)
	}
	if mp := mp.MissingParents(child); len(mp) != 1 || mp[0] != parent.ID() {
		t.Fatal("MissingParents should point to the parent")
	}
	accepted, err := mp.Add(parent)
	if err != nil || len(accepted) != 2 || accepted[1] != child.ID() {
		t.Fatalf("orphan not adopted: %v %v", accepted, err)
	}
	if mp.OrphanCount() != 0 {
		t.Fatal("orphan pool should be empty")
	}
}

func TestReorgReturnsWholeChainOfDescendants(t *testing.T) {
	a, b := newKey(t, 1), newKey(t, 2)
	base, b1 := matureChain(t, a)
	trunk := []*Block{}
	for h := int64(1); h <= base.Tip().Height; h++ {
		trunk = append(trunk, base.BlockAtHeight(h))
	}
	parent := spendOut(a, b1.Txs[0], 0, a.addr, 1000)
	child := spendOut(a, parent, 0, b.addr, 1000)
	grandchild := spendOut(b, child, 0, a.addr, 1000)

	// Branch A: parent in one block, child in the next, grandchild in the next.
	partA := NewChain(TestParams)
	for _, x := range trunk {
		mustProcess(t, partA, x)
	}
	fork := base.Tip()
	a1 := mine(t, partA, fork.Hash, fork.Height+1, a.addr, ts(fork.Height+1)+1, parent)
	mustProcess(t, partA, a1)
	a2 := mine(t, partA, a1.Hash(), fork.Height+2, a.addr, ts(fork.Height+2)+1, child)
	mustProcess(t, partA, a2)
	a3 := mine(t, partA, a2.Hash(), fork.Height+3, a.addr, ts(fork.Height+3)+1, grandchild)
	mustProcess(t, partA, a3)

	// Branch B: more work, none of these txs.
	partB := NewChain(TestParams)
	for _, x := range trunk {
		mustProcess(t, partB, x)
	}
	branchB := buildBranch(t, partB, fork.Hash, fork.Height+1, 5, b.addr, 2)

	node := NewChain(TestParams)
	mp := NewMempool(node)
	for _, x := range append(append(append([]*Block{}, trunk...), a1, a2, a3), branchB...) {
		res := mustProcess(t, node, x)
		if res.TipChanged {
			mp.Update(res)
		}
	}
	if node.Tip().Hash != branchB[4].Hash() {
		t.Fatal("did not reorganize")
	}
	for name, tx := range map[string]*Tx{"parent": parent, "child": child, "grandchild": grandchild} {
		if !mp.Has(tx.ID()) {
			t.Fatalf("%s did not return to the mempool after the reorg", name)
		}
	}
	// And the next block can confirm all three at once.
	var txs []*Tx
	for _, e := range mp.Entries() {
		txs = append(txs, e.Tx)
	}
	tip := node.Tip()
	nb := mine(t, node, tip.Hash, tip.Height+1, b.addr, ts(tip.Height+1)+3, txs...)
	res := mustProcess(t, node, nb)
	mp.Update(res)
	if node.Tip().Hash != nb.Hash() || mp.Len() != 0 {
		t.Fatalf("reinserted chain was not mineable (mempool=%d)", mp.Len())
	}
}

func TestReorgDropsTxSpendingLosingCoinbase(t *testing.T) {
	a, b := newKey(t, 1), newKey(t, 2)
	base := NewChain(TestParams)
	trunk := buildBranch(t, base, base.GenesisHash(), 1, 1, a.addr, 0)
	// Branch A: A's coinbase matures and is spent.
	partA := NewChain(TestParams)
	mustProcess(t, partA, trunk[0])
	branchA := buildBranch(t, partA, trunk[0].Hash(), 2, int(TestParams.CoinbaseMaturity), a.addr, 1)
	spendA := spendOut(a, branchA[0].Txs[0], 0, a.addr, 1000)
	tip := partA.Tip()
	last := mine(t, partA, tip.Hash, tip.Height+1, a.addr, ts(tip.Height+1)+1, spendA)
	mustProcess(t, partA, last)
	// Heavier branch B.
	partB := NewChain(TestParams)
	mustProcess(t, partB, trunk[0])
	branchB := buildBranch(t, partB, trunk[0].Hash(), 2, int(TestParams.CoinbaseMaturity)+3, b.addr, 2)

	node := NewChain(TestParams)
	mp := NewMempool(node)
	for _, x := range append(append(append([]*Block{}, trunk...), append(branchA, last)...), branchB...) {
		if res := mustProcess(t, node, x); res.TipChanged {
			mp.Update(res)
		}
	}
	if mp.Has(spendA.ID()) || mp.OrphanCount() != 0 {
		t.Fatal("tx spending a coinbase from the losing branch should be dropped (neither mempool nor orphan)")
	}
}

func TestTxIndexAndHistoryFollowReorg(t *testing.T) {
	a, b := newKey(t, 1), newKey(t, 2)
	base, b1 := matureChain(t, a)
	trunk := []*Block{}
	for h := int64(1); h <= base.Tip().Height; h++ {
		trunk = append(trunk, base.BlockAtHeight(h))
	}
	pay := spendOut(a, b1.Txs[0], 0, b.addr, 1000) // alice -> bob, only on branch A
	partA := NewChain(TestParams)
	for _, x := range trunk {
		mustProcess(t, partA, x)
	}
	fork := base.Tip()
	blkA := mine(t, partA, fork.Hash, fork.Height+1, a.addr, ts(fork.Height+1)+1, pay)
	partB := NewChain(TestParams)
	for _, x := range trunk {
		mustProcess(t, partB, x)
	}
	branchB := buildBranch(t, partB, fork.Hash, fork.Height+1, 3, a.addr, 2)

	c := NewChain(TestParams)
	for _, x := range append(append([]*Block{}, trunk...), blkA) {
		mustProcess(t, c, x)
	}
	if h := c.HistoryFor(b.addr, 100); len(h) != 1 || h[0].Received != pay.Outputs[0].Value || h[0].Counterparty != a.addr {
		t.Fatalf("bob's history before the reorg: %+v", h)
	}
	found := false
	for _, it := range c.HistoryFor(a.addr, 100) {
		if it.TxID == pay.ID() {
			found = it.Sent == b1.Txs[0].Outputs[0].Value && it.Counterparty == b.addr
		}
	}
	if !found {
		t.Fatal("alice should see the payment (amount spent and recipient) in her history")
	}
	for _, x := range branchB {
		mustProcess(t, c, x)
	}
	if h := c.HistoryFor(b.addr, 100); len(h) != 0 {
		t.Fatal("payment from the losing branch still appears in the history")
	}
	if _, ok := c.TxOutput(OutPoint{pay.ID(), 0}); ok {
		t.Fatal("txindex still points to a tx from a disconnected block")
	}
	if _, ok := c.TxOutput(OutPoint{b1.Txs[0].ID(), 0}); !ok {
		t.Fatal("txindex lost a trunk tx")
	}
}

func TestMempoolSnapshotRestore(t *testing.T) {
	a := newKey(t, 1)
	c, b1 := matureChain(t, a)
	mp := NewMempool(c)
	parent := spendOut(a, b1.Txs[0], 0, a.addr, 1000)
	child := spendOut(a, parent, 0, a.addr, 1000)
	mp.Add(parent)
	mp.Add(child)
	store := NewFileMempoolStore(t.TempDir())
	if err := store.Save(mp.Snapshot()); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load()
	if err != nil || len(saved) != 2 || saved[0].Tx.ID() != parent.ID() {
		t.Fatalf("snapshot should have the parent before the child: %v %v", len(saved), err)
	}
	fresh := NewMempool(c)
	if restored, _ := fresh.Restore(saved); restored != 2 || !fresh.Has(child.ID()) {
		t.Fatalf("restore should bring back parent and child, got %d back", restored)
	}

	// While the node was "off", the parent was mined.
	tip := c.Tip()
	blk := mine(t, c, tip.Hash, tip.Height+1, a.addr, ts(tip.Height+1), parent)
	mustProcess(t, c, blk)
	after := NewMempool(c)
	restored, _ := after.Restore(saved)
	if restored != 1 || after.Has(parent.ID()) || !after.Has(child.ID()) {
		t.Fatalf("confirmed parent should be dropped and the child come back: restored=%d", restored)
	}
	if e := after.Entries(); e[0].Depth != 0 {
		t.Fatal("the child now spends a confirmed output (depth 0)")
	}
}
