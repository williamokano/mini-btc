package core

import (
	"crypto/ed25519"
	"math/big"
	"testing"
	"time"
)

type key struct {
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
	addr string
}

func newKey(t *testing.T, seedByte byte) key {
	seed := make([]byte, 32)
	seed[0] = seedByte
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	return key{priv, pub, AddressFromPubKey(pub)}
}

// mine builds and mines a block on top of parent (for tests, without a real miner).
func mine(t *testing.T, c *Chain, parent Hash, height int64, payTo string, ts int64, txs ...*Tx) *Block {
	t.Helper()
	var fees int64
	for _, tx := range txs {
		f, err := c.ValidateTx(tx)
		if err == nil {
			fees += f
		}
	}
	cb := NewCoinbase(height, []byte{byte(ts)}, []TxOut{{Value: c.p.BlockSubsidy(height) + fees, Address: payTo}})
	b := &Block{Txs: append([]*Tx{cb}, txs...)}
	pn := c.index[parent]
	bits := BigToCompact(c.p.PowLimit)
	if pn != nil {
		bits = c.nextBits(pn)
	}
	b.Header = BlockHeader{Version: 1, PrevBlock: parent, MerkleRoot: MerkleRoot(b.Txs), Timestamp: ts, Bits: bits}
	target := TargetBytes(bits)
	for !MeetsTarget(b.Hash(), &target) {
		b.Header.Nonce++
	}
	return b
}

func spend(k key, prev OutPoint, value int64, to string, change int64) *Tx {
	tx := &Tx{Version: 1, Inputs: []TxIn{{Prev: prev, PubKey: Bytes(k.pub)}}, Outputs: []TxOut{{Value: value, Address: to}}}
	if change > 0 {
		tx.Outputs = append(tx.Outputs, TxOut{Value: change, Address: k.addr})
	}
	sh := tx.SigHash()
	tx.Inputs[0].Sig = ed25519.Sign(k.priv, sh[:])
	return tx
}

func mustProcess(t *testing.T, c *Chain, b *Block) *ProcessResult {
	t.Helper()
	res, err := c.ProcessBlock(b)
	if err != nil {
		t.Fatalf("block rejected: %v", err)
	}
	return res
}

func ts(h int64) int64 { return TestParams.GenesisTime + h*10 }

func TestCompactRoundTrip(t *testing.T) {
	for _, bits := range []uint32{0x1d00ffff, 0x1b0404cb, 0x207fffff, BigToCompact(DevParams.PowLimit)} {
		if got := BigToCompact(CompactToBig(bits)); got != bits {
			t.Errorf("%08x -> %08x", bits, got)
		}
	}
	// target of Bitcoin's genesis block
	want, _ := new(big.Int).SetString("00000000ffff0000000000000000000000000000000000000000000000000000", 16)
	if CompactToBig(0x1d00ffff).Cmp(want) != 0 {
		t.Error("0x1d00ffff decoded incorrectly")
	}
}

func TestPoWRejected(t *testing.T) {
	c := NewChain(TestParams)
	b := mine(t, c, c.GenesisHash(), 1, newKey(t, 1).addr, ts(1))
	// Look for a nonce that does NOT satisfy the target.
	target := TargetBytes(b.Header.Bits)
	for MeetsTarget(b.Hash(), &target) {
		b.Header.Nonce++
	}
	if _, err := c.ProcessBlock(b); err == nil {
		t.Fatal("block without PoW was accepted")
	}
}

func TestSpendAndDoubleSpend(t *testing.T) {
	c := NewChain(TestParams)
	alice, bob := newKey(t, 1), newKey(t, 2)
	prev := c.GenesisHash()
	var cbOut OutPoint
	for h := int64(1); h <= 3; h++ {
		b := mine(t, c, prev, h, alice.addr, ts(h))
		mustProcess(t, c, b)
		if h == 1 {
			cbOut = OutPoint{b.Txs[0].ID(), 0}
		}
		prev = b.Hash()
	}
	tx := spend(alice, cbOut, 10*Coin, bob.addr, 39*Coin) // 1 coin fee
	if fee, err := c.ValidateTx(tx); err != nil || fee != Coin {
		t.Fatalf("valid tx rejected: fee=%d err=%v", fee, err)
	}
	b4 := mine(t, c, prev, 4, alice.addr, ts(4), tx)
	mustProcess(t, c, b4)
	if got := sum(c.UtxosFor(bob.addr)); got != 10*Coin {
		t.Fatalf("bob has %d", got)
	}
	// Double spend: same input in another tx.
	double := spend(alice, cbOut, 5*Coin, bob.addr, 0)
	if _, err := c.ValidateTx(double); err == nil {
		t.Fatal("double spend accepted by validation")
	}
	b5 := mine(t, c, b4.Hash(), 5, alice.addr, ts(5), double)
	if _, err := c.ProcessBlock(b5); err != nil {
		t.Fatalf("unexpected header error: %v", err)
	}
	if c.Tip().Hash != b4.Hash() {
		t.Fatal("block with a double spend became the tip")
	}
	// Forged signature: bob tries to spend alice's output.
	forged := spend(bob, OutPoint{b4.Txs[0].ID(), 0}, Coin, bob.addr, 0)
	if _, err := c.ValidateTx(forged); err == nil {
		t.Fatal("tx with the wrong key accepted")
	}
}

func sum(us []AddressUtxo) (s int64) {
	for _, u := range us {
		s += u.Value
	}
	return
}

func TestCoinbaseMaturity(t *testing.T) {
	c := NewChain(TestParams) // maturity 2
	a := newKey(t, 1)
	b1 := mine(t, c, c.GenesisHash(), 1, a.addr, ts(1))
	mustProcess(t, c, b1)
	tx := spend(a, OutPoint{b1.Txs[0].ID(), 0}, Coin, a.addr, 0)
	if _, err := c.ValidateTx(tx); err == nil {
		t.Fatal("immature coinbase spent")
	}
	b2 := mine(t, c, b1.Hash(), 2, a.addr, ts(2))
	mustProcess(t, c, b2)
	if _, err := c.ValidateTx(tx); err != nil {
		t.Fatalf("mature coinbase rejected: %v", err)
	}
}

func TestOverpayingCoinbase(t *testing.T) {
	c := NewChain(TestParams)
	b := mine(t, c, c.GenesisHash(), 1, newKey(t, 1).addr, ts(1))
	b.Txs[0].Outputs[0].Value++
	b.Header.MerkleRoot = MerkleRoot(b.Txs)
	target := TargetBytes(b.Header.Bits)
	for !MeetsTarget(b.Hash(), &target) {
		b.Header.Nonce++
	}
	c.ProcessBlock(b)
	if c.Tip().Height != 0 {
		t.Fatal("overpaying coinbase was accepted")
	}
}

// buildBranch mines n blocks starting from parent using a "scratch" chain
// (each network partition has its own view).
func buildBranch(t *testing.T, scratch *Chain, parent Hash, startHeight int64, n int, payTo string, tsOffset int64, txs ...*Tx) []*Block {
	var out []*Block
	for i := 0; i < n; i++ {
		h := startHeight + int64(i)
		var include []*Tx
		if i == 0 {
			include = txs
		}
		b := mine(t, scratch, parent, h, payTo, ts(h)+tsOffset, include...)
		mustProcess(t, scratch, b)
		out = append(out, b)
		parent = b.Hash()
	}
	return out
}

func TestReorgToMostWork(t *testing.T) {
	alice, bob := newKey(t, 1), newKey(t, 2)
	// Common trunk of 3 blocks.
	base := NewChain(TestParams)
	common := buildBranch(t, base, base.GenesisHash(), 1, 3, alice.addr, 0)

	// Partition A: 2 blocks, with an alice->bob tx.
	partA := NewChain(TestParams)
	for _, b := range common {
		mustProcess(t, partA, b)
	}
	tx := spend(alice, OutPoint{common[0].Txs[0].ID(), 0}, 20*Coin, bob.addr, 30*Coin)
	branchA := buildBranch(t, partA, common[2].Hash(), 4, 2, alice.addr, 1, tx)

	// Partition B: 4 blocks (more work), without the tx.
	partB := NewChain(TestParams)
	for _, b := range common {
		mustProcess(t, partB, b)
	}
	branchB := buildBranch(t, partB, common[2].Hash(), 4, 4, bob.addr, 2)

	// Node that saw partition A first.
	node := NewChain(TestParams)
	mp := NewMempool(node)
	for _, b := range append(append([]*Block{}, common...), branchA...) {
		mustProcess(t, node, b)
	}
	if node.Tip().Hash != branchA[1].Hash() {
		t.Fatal("should be on branch A")
	}
	// Networks merge: B's blocks arrive.
	disconnected := 0
	for i, b := range branchB {
		res := mustProcess(t, node, b)
		if res.TipChanged {
			mp.Update(res)
		}
		disconnected += len(res.Disconnected)
		// With 2 blocks B ties on work (stays on A); with 3 it overtakes A and reorgs.
		if i == 1 && node.Tip().Hash != branchA[1].Hash() {
			t.Fatal("a tie should not switch branches")
		}
		if i == 2 && len(res.Disconnected) != 2 {
			t.Fatalf("reorg should happen at B's 3rd block")
		}
	}
	if node.Tip().Hash != branchB[3].Hash() {
		t.Fatalf("did not reorganize onto the branch with more work")
	}
	if disconnected != 2 {
		t.Fatalf("expected 2 disconnected, got %d", disconnected)
	}
	// The tx from branch A is not on branch B: it must return to the mempool.
	if !mp.Has(tx.ID()) {
		t.Fatal("tx from the abandoned branch did not return to the mempool")
	}
	// UTXO consistent with branch B: bob only has the rewards of the 4 blocks.
	if got := sum(node.UtxosFor(bob.addr)); got != 4*50*Coin {
		t.Fatalf("bob's balance after reorg = %d", got)
	}
}

func TestEqualWorkKeepsFirstSeen(t *testing.T) {
	a, b := newKey(t, 1), newKey(t, 2)
	s1, s2 := NewChain(TestParams), NewChain(TestParams)
	b1 := buildBranch(t, s1, s1.GenesisHash(), 1, 2, a.addr, 0)
	b2 := buildBranch(t, s2, s2.GenesisHash(), 1, 2, b.addr, 1)
	c := NewChain(TestParams)
	for _, x := range append(b1, b2...) {
		mustProcess(t, c, x)
	}
	if c.Tip().Hash != b1[1].Hash() {
		t.Fatal("a tie should keep the first branch seen")
	}
}

func TestInvalidBranchWithMoreWorkIsIgnored(t *testing.T) {
	a := newKey(t, 1)
	sA := NewChain(TestParams)
	good := buildBranch(t, sA, sA.GenesisHash(), 1, 2, a.addr, 0)

	// "Heavier" branch with a tx that spends a nonexistent output.
	sB := NewChain(TestParams)
	bad := []*Block{}
	parent := sB.GenesisHash()
	fake := spend(a, OutPoint{Hash{1}, 0}, Coin, a.addr, 0)
	for h := int64(1); h <= 4; h++ {
		var b *Block
		if h == 2 {
			b = mine(t, sB, parent, h, a.addr, ts(h)+1, fake)
			sB.index[b.Hash()] = &blockNode{hash: b.Hash(), header: b.Header, height: h, chainWork: big.NewInt(0), parent: sB.index[parent], block: b}
		} else {
			b = mine(t, sB, parent, h, a.addr, ts(h)+1)
			if _, err := sB.ProcessBlock(b); err != nil {
				t.Fatal(err)
			}
		}
		bad = append(bad, b)
		parent = b.Hash()
	}
	c := NewChain(TestParams)
	for _, b := range append(good, bad...) {
		c.ProcessBlock(b)
	}
	if c.Tip().Hash != good[1].Hash() {
		t.Fatalf("followed an invalid branch; height %d", c.Tip().Height)
	}
}

func TestOrphansAreAdopted(t *testing.T) {
	a := newKey(t, 1)
	s := NewChain(TestParams)
	blocks := buildBranch(t, s, s.GenesisHash(), 1, 5, a.addr, 0)
	c := NewChain(TestParams)
	for i := len(blocks) - 1; i >= 1; i-- { // they arrive out of order
		res := mustProcess(t, c, blocks[i])
		if res.Status != StatusOrphan || res.MissingRoot != blocks[i-1].Hash() {
			t.Fatalf("expected orphan missing %s, got %s / %s", blocks[i-1].Hash().Short(), res.Status, res.MissingRoot.Short())
		}
	}
	res := mustProcess(t, c, blocks[0])
	if c.Tip().Height != 5 || len(res.Accepted) != 5 {
		t.Fatalf("orphans not adopted: height %d", c.Tip().Height)
	}
}

func TestDifficultyRetarget(t *testing.T) {
	p := *TestParams
	p.PowLimit = powLimit(2)
	p.RetargetInterval = 5
	p.TargetSpacing = 10 * time.Second
	c := NewChain(&p)
	a := newKey(t, 1)
	start := BigToCompact(p.PowLimit)
	parent := c.GenesisHash()
	// Blocks every 1s (10x faster than the target) => difficulty rises 4x (the clamp).
	for h := int64(1); h <= 5; h++ {
		b := mine(t, c, parent, h, a.addr, p.GenesisTime+h)
		mustProcess(t, c, b)
		parent = b.Hash()
		if h < 5 && b.Header.Bits != start {
			t.Fatal("retargeted before the interval")
		}
		if h == 5 {
			ratio := new(big.Int).Div(CompactToBig(start), CompactToBig(b.Header.Bits))
			if ratio.Int64() != 4 {
				t.Fatalf("expected a 4x smaller target, ratio %d", ratio)
			}
		}
	}
}

func TestLocatorAndBlocksAfter(t *testing.T) {
	a := newKey(t, 1)
	c := NewChain(TestParams)
	blocks := buildBranch(t, c, c.GenesisHash(), 1, 30, a.addr, 0)
	loc := c.Locator()
	if loc[0] != blocks[29].Hash() || loc[len(loc)-1] != c.GenesisHash() {
		t.Fatal("malformed locator")
	}
	if len(loc) >= 30 {
		t.Fatalf("locator should be logarithmic, has %d", len(loc))
	}
	got := c.BlocksAfter([]Hash{blocks[9].Hash()}, Hash{}, 500)
	if len(got) != 20 || got[0] != blocks[10].Hash() {
		t.Fatalf("BlocksAfter returned %d", len(got))
	}
}
