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

// mine monta e minera um bloco sobre parent (para testes, sem minerador real).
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
		t.Fatalf("bloco rejeitado: %v", err)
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
	// target do bloco gênesis do Bitcoin
	want, _ := new(big.Int).SetString("00000000ffff0000000000000000000000000000000000000000000000000000", 16)
	if CompactToBig(0x1d00ffff).Cmp(want) != 0 {
		t.Error("0x1d00ffff decodificado errado")
	}
}

func TestPoWRejected(t *testing.T) {
	c := NewChain(TestParams)
	b := mine(t, c, c.GenesisHash(), 1, newKey(t, 1).addr, ts(1))
	// Procura um nonce que NÃO satisfaz o target.
	target := TargetBytes(b.Header.Bits)
	for MeetsTarget(b.Hash(), &target) {
		b.Header.Nonce++
	}
	if _, err := c.ProcessBlock(b); err == nil {
		t.Fatal("bloco sem PoW foi aceito")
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
	tx := spend(alice, cbOut, 10*Coin, bob.addr, 39*Coin) // 1 coin de taxa
	if fee, err := c.ValidateTx(tx); err != nil || fee != Coin {
		t.Fatalf("tx válida rejeitada: fee=%d err=%v", fee, err)
	}
	b4 := mine(t, c, prev, 4, alice.addr, ts(4), tx)
	mustProcess(t, c, b4)
	if got := sum(c.UtxosFor(bob.addr)); got != 10*Coin {
		t.Fatalf("bob tem %d", got)
	}
	// Gasto duplo: mesma entrada em outra tx.
	double := spend(alice, cbOut, 5*Coin, bob.addr, 0)
	if _, err := c.ValidateTx(double); err == nil {
		t.Fatal("gasto duplo aceito pela validação")
	}
	b5 := mine(t, c, b4.Hash(), 5, alice.addr, ts(5), double)
	if _, err := c.ProcessBlock(b5); err != nil {
		t.Fatalf("erro inesperado de cabeçalho: %v", err)
	}
	if c.Tip().Hash != b4.Hash() {
		t.Fatal("bloco com gasto duplo virou ponta")
	}
	// Assinatura forjada: bob tenta gastar a saída da alice.
	forged := spend(bob, OutPoint{b4.Txs[0].ID(), 0}, Coin, bob.addr, 0)
	if _, err := c.ValidateTx(forged); err == nil {
		t.Fatal("tx com chave errada aceita")
	}
}

func sum(us []AddressUtxo) (s int64) {
	for _, u := range us {
		s += u.Value
	}
	return
}

func TestCoinbaseMaturity(t *testing.T) {
	c := NewChain(TestParams) // maturidade 2
	a := newKey(t, 1)
	b1 := mine(t, c, c.GenesisHash(), 1, a.addr, ts(1))
	mustProcess(t, c, b1)
	tx := spend(a, OutPoint{b1.Txs[0].ID(), 0}, Coin, a.addr, 0)
	if _, err := c.ValidateTx(tx); err == nil {
		t.Fatal("coinbase imatura gasta")
	}
	b2 := mine(t, c, b1.Hash(), 2, a.addr, ts(2))
	mustProcess(t, c, b2)
	if _, err := c.ValidateTx(tx); err != nil {
		t.Fatalf("coinbase madura rejeitada: %v", err)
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
		t.Fatal("coinbase pagando a mais foi aceita")
	}
}

// buildBranch minera n blocos a partir de parent usando uma cadeia "rascunho"
// (cada partição da rede tem a sua visão).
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
	// Tronco comum de 3 blocos.
	base := NewChain(TestParams)
	common := buildBranch(t, base, base.GenesisHash(), 1, 3, alice.addr, 0)

	// Partição A: 2 blocos, com uma tx alice->bob.
	partA := NewChain(TestParams)
	for _, b := range common {
		mustProcess(t, partA, b)
	}
	tx := spend(alice, OutPoint{common[0].Txs[0].ID(), 0}, 20*Coin, bob.addr, 30*Coin)
	branchA := buildBranch(t, partA, common[2].Hash(), 4, 2, alice.addr, 1, tx)

	// Partição B: 4 blocos (mais trabalho), sem a tx.
	partB := NewChain(TestParams)
	for _, b := range common {
		mustProcess(t, partB, b)
	}
	branchB := buildBranch(t, partB, common[2].Hash(), 4, 4, bob.addr, 2)

	// Nó que viu a partição A primeiro.
	node := NewChain(TestParams)
	mp := NewMempool(node)
	for _, b := range append(append([]*Block{}, common...), branchA...) {
		mustProcess(t, node, b)
	}
	if node.Tip().Hash != branchA[1].Hash() {
		t.Fatal("deveria estar no ramo A")
	}
	// Redes se juntam: chegam os blocos de B.
	disconnected := 0
	for i, b := range branchB {
		res := mustProcess(t, node, b)
		if res.TipChanged {
			mp.Update(res)
		}
		disconnected += len(res.Disconnected)
		// Com 2 blocos B empata em trabalho (fica em A); com 3 passa A e reorganiza.
		if i == 1 && node.Tip().Hash != branchA[1].Hash() {
			t.Fatal("empate não deveria trocar de ramo")
		}
		if i == 2 && len(res.Disconnected) != 2 {
			t.Fatalf("reorg deveria acontecer no 3º bloco de B")
		}
	}
	if node.Tip().Hash != branchB[3].Hash() {
		t.Fatalf("não reorganizou para o ramo com mais trabalho")
	}
	if disconnected != 2 {
		t.Fatalf("esperava 2 desconectados, veio %d", disconnected)
	}
	// A tx do ramo A não está no ramo B: deve voltar para a mempool.
	if !mp.Has(tx.ID()) {
		t.Fatal("tx do ramo abandonado não voltou à mempool")
	}
	// UTXO coerente com o ramo B: bob só tem as recompensas dos 4 blocos.
	if got := sum(node.UtxosFor(bob.addr)); got != 4*50*Coin {
		t.Fatalf("saldo de bob após reorg = %d", got)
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
		t.Fatal("empate deveria manter o primeiro ramo visto")
	}
}

func TestInvalidBranchWithMoreWorkIsIgnored(t *testing.T) {
	a := newKey(t, 1)
	sA := NewChain(TestParams)
	good := buildBranch(t, sA, sA.GenesisHash(), 1, 2, a.addr, 0)

	// Ramo "mais pesado" com uma tx que gasta uma saída inexistente.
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
		t.Fatalf("seguiu ramo inválido; altura %d", c.Tip().Height)
	}
}

func TestOrphansAreAdopted(t *testing.T) {
	a := newKey(t, 1)
	s := NewChain(TestParams)
	blocks := buildBranch(t, s, s.GenesisHash(), 1, 5, a.addr, 0)
	c := NewChain(TestParams)
	for i := len(blocks) - 1; i >= 1; i-- { // chegam fora de ordem
		res := mustProcess(t, c, blocks[i])
		if res.Status != StatusOrphan || res.MissingRoot != blocks[i-1].Hash() {
			t.Fatalf("esperava órfão faltando %s, veio %s / %s", blocks[i-1].Hash().Short(), res.Status, res.MissingRoot.Short())
		}
	}
	res := mustProcess(t, c, blocks[0])
	if c.Tip().Height != 5 || len(res.Accepted) != 5 {
		t.Fatalf("órfãos não adotados: altura %d", c.Tip().Height)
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
	// Blocos a cada 1s (10x mais rápido que o alvo) => dificuldade sobe 4x (limite).
	for h := int64(1); h <= 5; h++ {
		b := mine(t, c, parent, h, a.addr, p.GenesisTime+h)
		mustProcess(t, c, b)
		parent = b.Hash()
		if h < 5 && b.Header.Bits != start {
			t.Fatal("ajustou antes do intervalo")
		}
		if h == 5 {
			ratio := new(big.Int).Div(CompactToBig(start), CompactToBig(b.Header.Bits))
			if ratio.Int64() != 4 {
				t.Fatalf("esperava target 4x menor, razão %d", ratio)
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
		t.Fatal("locator mal formado")
	}
	if len(loc) >= 30 {
		t.Fatalf("locator deveria ser logarítmico, tem %d", len(loc))
	}
	got := c.BlocksAfter([]Hash{blocks[9].Hash()}, Hash{}, 500)
	if len(got) != 20 || got[0] != blocks[10].Hash() {
		t.Fatalf("BlocksAfter devolveu %d", len(got))
	}
}
