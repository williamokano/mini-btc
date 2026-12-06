package core

import (
	"errors"
	"fmt"
	"math/big"
	"sort"
	"sync"
	"time"
)

// blockNode é um vértice da ÁRVORE de blocos. O nó guarda todos os ramos que
// conhece; a "cadeia ativa" é o caminho do gênesis até a folha válida com
// maior trabalho acumulado.
type blockNode struct {
	hash      Hash
	header    BlockHeader
	height    int64
	chainWork *big.Int // soma do trabalho do gênesis até aqui
	parent    *blockNode
	children  []*blockNode
	block     *Block
	invalid   bool
	received  time.Time
}

const (
	StatusNewTip    = "new-tip"    // virou a ponta da cadeia ativa
	StatusSideChain = "side-chain" // válido, mas num ramo com menos trabalho
	StatusOrphan    = "orphan"     // não conhecemos o pai ainda
	StatusDuplicate = "duplicate"
)

const maxOrphans = 1000

type ProcessResult struct {
	Status       string
	Hash         Hash
	Accepted     []Hash   // blocos adicionados à árvore (inclui órfãos adotados)
	Connected    []*Block // blocos que entraram na cadeia ativa
	Disconnected []*Block // blocos que saíram da cadeia ativa (reorg)
	TipChanged   bool
	MissingRoot  Hash // para órfãos: o ancestral que precisamos pedir
}

type TipInfo struct {
	Hash      Hash     `json:"hash"`
	Height    int64    `json:"height"`
	Work      *big.Int `json:"work"`
	Bits      uint32   `json:"bits"`
	Timestamp int64    `json:"timestamp"`
}

type orphan struct {
	block *Block
	added time.Time
}

type Chain struct {
	mu            sync.RWMutex
	p             *Params
	index         map[Hash]*blockNode
	active        []*blockNode
	utxo          UtxoSet
	undo          map[Hash]*blockUndo
	txIndex       map[Hash]txLoc // txid -> onde está, só na cadeia ativa ("txindex")
	orphans       map[Hash]*orphan
	orphansByPrev map[Hash][]Hash
	store         *Store
	genesis       *blockNode
	Now           func() time.Time
}

func NewChain(p *Params) *Chain {
	c := &Chain{
		p:             p,
		index:         map[Hash]*blockNode{},
		utxo:          UtxoSet{},
		undo:          map[Hash]*blockUndo{},
		txIndex:       map[Hash]txLoc{},
		orphans:       map[Hash]*orphan{},
		orphansByPrev: map[Hash][]Hash{},
		Now:           time.Now,
	}
	g := Genesis(p)
	undo, err := connectBlock(c.utxo, g, 0, p)
	if err != nil {
		panic("gênesis inválido: " + err.Error())
	}
	n := &blockNode{hash: g.Hash(), header: g.Header, height: 0, chainWork: CalcWork(g.Header.Bits), block: g, received: time.Unix(p.GenesisTime, 0)}
	c.index[n.hash] = n
	c.active = []*blockNode{n}
	c.undo[n.hash] = undo
	c.indexBlock(n, true)
	c.genesis = n
	return c
}

func (c *Chain) Params() *Params { return c.p }

// AttachStore faz os próximos blocos aceitos serem persistidos.
func (c *Chain) AttachStore(s *Store) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store = s
}

func (c *Chain) tip() *blockNode { return c.active[len(c.active)-1] }

func (c *Chain) Tip() TipInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	t := c.tip()
	return TipInfo{Hash: t.hash, Height: t.height, Work: new(big.Int).Set(t.chainWork), Bits: t.header.Bits, Timestamp: t.header.Timestamp}
}

func (c *Chain) GenesisHash() Hash { return c.genesis.hash }

// ProcessBlock é a porta de entrada de qualquer bloco (da rede, do minerador
// ou do disco). Implementa as seções 5 e 6 do paper: valida, adiciona à
// árvore e muda para o ramo de maior trabalho se necessário.
func (c *Chain) ProcessBlock(b *Block) (*ProcessResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	res := &ProcessResult{Hash: b.Hash()}
	node, err := c.acceptBlock(b, res)
	if err != nil || node == nil {
		return res, err
	}
	// Adota órfãos que esperavam por este bloco (em largura).
	queue := []Hash{node.hash}
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		for _, oh := range c.orphansByPrev[parent] {
			o := c.orphans[oh]
			if o == nil {
				continue
			}
			c.removeOrphan(oh)
			if n, err := c.acceptBlock(o.block, &ProcessResult{}); err == nil && n != nil {
				res.Accepted = append(res.Accepted, n.hash)
				queue = append(queue, n.hash)
			}
		}
	}
	oldTip := c.tip()
	c.activateBestChain(res)
	res.TipChanged = c.tip() != oldTip
	if c.tip() == node || (res.TipChanged && c.isActive(node)) {
		res.Status = StatusNewTip
	} else {
		res.Status = StatusSideChain
	}
	return res, nil
}

// acceptBlock valida o bloco no contexto do seu pai e o adiciona à árvore.
// Não mexe no UTXO set: transações só são validadas ao conectar na cadeia
// ativa (igual ao Bitcoin Core), pois dependem do estado daquele ramo.
func (c *Chain) acceptBlock(b *Block, res *ProcessResult) (*blockNode, error) {
	hash := b.Hash()
	if _, ok := c.index[hash]; ok {
		res.Status = StatusDuplicate
		return nil, nil
	}
	if _, ok := c.orphans[hash]; ok {
		res.Status = StatusDuplicate
		res.MissingRoot = c.orphanRoot(hash)
		return nil, nil
	}
	if err := b.CheckSanity(c.p); err != nil {
		return nil, err
	}
	parent := c.index[b.Header.PrevBlock]
	if parent == nil {
		c.addOrphan(hash, b)
		res.Status = StatusOrphan
		res.MissingRoot = c.orphanRoot(hash)
		return nil, nil
	}
	if parent.invalid {
		return nil, errors.New("pai é inválido")
	}
	if err := c.checkContext(b, parent); err != nil {
		return nil, err
	}
	n := &blockNode{
		hash:      hash,
		header:    b.Header,
		height:    parent.height + 1,
		chainWork: new(big.Int).Add(parent.chainWork, CalcWork(b.Header.Bits)),
		parent:    parent,
		block:     b,
		received:  c.Now(),
	}
	c.index[hash] = n
	parent.children = append(parent.children, n)
	res.Accepted = append(res.Accepted, hash)
	if c.store != nil {
		if err := c.store.Append(b); err != nil {
			return nil, fmt.Errorf("persistindo bloco: %w", err)
		}
	}
	return n, nil
}

// checkContext: regras que dependem do pai (dificuldade e tempo).
func (c *Chain) checkContext(b *Block, parent *blockNode) error {
	if !c.p.SkipPoWCheck {
		if want := c.nextBits(parent); b.Header.Bits != want {
			return fmt.Errorf("bits incorretos: %08x, esperado %08x", b.Header.Bits, want)
		}
	}
	if b.Header.Timestamp <= c.medianTimePast(parent) {
		return errors.New("timestamp <= mediana dos últimos 11 blocos")
	}
	if b.Header.Timestamp > c.Now().Add(c.p.MaxFutureDrift).Unix() {
		return errors.New("timestamp muito no futuro")
	}
	if h, err := b.Txs[0].CoinbaseHeight(); err != nil || h != parent.height+1 {
		return errors.New("altura da coinbase incorreta")
	}
	return nil
}

// activateBestChain: enquanto existir um ramo válido com MAIS trabalho que a
// ponta atual, reorganiza para ele. Empate => fica com o que viu primeiro.
func (c *Chain) activateBestChain(res *ProcessResult) {
	for {
		best := c.bestCandidate()
		if best == nil || best.chainWork.Cmp(c.tip().chainWork) <= 0 {
			return
		}
		if err := c.reorganize(best, res); err != nil {
			continue // ramo marcado como inválido; tenta o próximo melhor
		}
		return
	}
}

func (c *Chain) bestCandidate() *blockNode {
	var best *blockNode
	for _, n := range c.index {
		if n.invalid {
			continue
		}
		if best == nil || n.chainWork.Cmp(best.chainWork) > 0 {
			best = n
		}
	}
	return best
}

func (c *Chain) isActive(n *blockNode) bool {
	return n.height < int64(len(c.active)) && c.active[n.height] == n
}

// reorganize troca a cadeia ativa para terminar em target:
//  1. acha o ancestral comum (fork point)
//  2. desconecta os blocos do ramo antigo (restaurando UTXOs via undo)
//  3. conecta os blocos do ramo novo validando TODAS as transações
//  4. se algo falhar, marca o ramo como inválido e restaura o ramo antigo
func (c *Chain) reorganize(target *blockNode, res *ProcessResult) error {
	fork := target
	for !c.isActive(fork) {
		fork = fork.parent
	}
	var attach []*blockNode
	for n := target; n != fork; n = n.parent {
		attach = append([]*blockNode{n}, attach...)
	}
	var detached []*blockNode
	for c.tip() != fork {
		t := c.tip()
		disconnectBlock(c.utxo, c.undo[t.hash])
		c.indexBlock(t, false)
		delete(c.undo, t.hash)
		c.active = c.active[:len(c.active)-1]
		detached = append(detached, t)
	}
	for i, n := range attach {
		undo, err := connectBlock(c.utxo, n.block, n.height, c.p)
		if err != nil {
			c.markInvalid(n)
			for j := i - 1; j >= 0; j-- { // desfaz o que conectamos
				disconnectBlock(c.utxo, c.undo[attach[j].hash])
				c.indexBlock(attach[j], false)
				delete(c.undo, attach[j].hash)
				c.active = c.active[:len(c.active)-1]
			}
			for j := len(detached) - 1; j >= 0; j-- { // restaura o ramo antigo
				u, _ := connectBlock(c.utxo, detached[j].block, detached[j].height, c.p)
				c.undo[detached[j].hash] = u
				c.indexBlock(detached[j], true)
				c.active = append(c.active, detached[j])
			}
			return fmt.Errorf("bloco %s inválido: %w", n.hash.Short(), err)
		}
		c.undo[n.hash] = undo
		c.indexBlock(n, true)
		c.active = append(c.active, n)
	}
	for _, d := range detached {
		res.Disconnected = append(res.Disconnected, d.block)
	}
	for _, a := range attach {
		res.Connected = append(res.Connected, a.block)
	}
	return nil
}

func (c *Chain) markInvalid(n *blockNode) {
	n.invalid = true
	for _, ch := range n.children {
		c.markInvalid(ch)
	}
}

func (c *Chain) ancestor(n *blockNode, height int64) *blockNode {
	if height < 0 || height > n.height {
		return nil
	}
	if c.isActive(n) {
		return c.active[height]
	}
	for n != nil && n.height > height {
		if c.isActive(n) {
			return c.active[height]
		}
		n = n.parent
	}
	return n
}

// medianTimePast: mediana dos timestamps dos últimos 11 blocos. Impede que um
// minerador volte o relógio para manipular a dificuldade.
func (c *Chain) medianTimePast(n *blockNode) int64 {
	var ts []int64
	for i := 0; i < 11 && n != nil; i++ {
		ts = append(ts, n.header.Timestamp)
		n = n.parent
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i] < ts[j] })
	return ts[len(ts)/2]
}

// nextBits implementa o ajuste de dificuldade (seção 4 do paper: "a média
// móvel de blocos por hora"). A cada RetargetInterval blocos compara o tempo
// real com o esperado e escala o target (limitado a 4x para cima ou baixo).
func (c *Chain) nextBits(parent *blockNode) uint32 {
	next := parent.height + 1
	if next%c.p.RetargetInterval != 0 {
		return parent.header.Bits
	}
	first := c.ancestor(parent, next-c.p.RetargetInterval)
	if first == nil || first == parent {
		return parent.header.Bits
	}
	spacing := int64(c.p.TargetSpacing / time.Second)
	expected := (parent.height - first.height) * spacing
	actual := parent.header.Timestamp - first.header.Timestamp
	if actual < expected/4 {
		actual = expected / 4
	}
	if actual > expected*4 {
		actual = expected * 4
	}
	t := CompactToBig(parent.header.Bits)
	t.Mul(t, big.NewInt(actual))
	t.Div(t, big.NewInt(expected))
	if t.Cmp(c.p.PowLimit) > 0 {
		t.Set(c.p.PowLimit)
	}
	return BigToCompact(t)
}

// ---- órfãos ----

func (c *Chain) addOrphan(h Hash, b *Block) {
	if len(c.orphans) >= maxOrphans { // despeja o mais antigo
		var oldest Hash
		var ot time.Time
		for k, o := range c.orphans {
			if ot.IsZero() || o.added.Before(ot) {
				oldest, ot = k, o.added
			}
		}
		c.removeOrphan(oldest)
	}
	c.orphans[h] = &orphan{block: b, added: c.Now()}
	prev := b.Header.PrevBlock
	c.orphansByPrev[prev] = append(c.orphansByPrev[prev], h)
}

func (c *Chain) removeOrphan(h Hash) {
	o := c.orphans[h]
	if o == nil {
		return
	}
	delete(c.orphans, h)
	prev := o.block.Header.PrevBlock
	list := c.orphansByPrev[prev]
	for i, x := range list {
		if x == h {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(c.orphansByPrev, prev)
	} else {
		c.orphansByPrev[prev] = list
	}
}

// orphanRoot sobe pelos órfãos até achar o ancestral que nos falta.
func (c *Chain) orphanRoot(h Hash) Hash {
	for {
		o := c.orphans[h]
		if o == nil {
			return h
		}
		h = o.block.Header.PrevBlock
	}
}

// ---- consultas para a rede ----

// Locator: hashes da ponta para trás, com passos que dobram após os 10
// primeiros. Permite achar o ponto de divergência com O(log n) hashes.
func (c *Chain) Locator() []Hash {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var loc []Hash
	step := int64(1)
	for h := c.tip().height; h > 0; h -= step {
		loc = append(loc, c.active[h].hash)
		if len(loc) >= 10 {
			step *= 2
		}
	}
	return append(loc, c.genesis.hash)
}

// BlocksAfter responde getblocks: acha o primeiro hash do locator que está na
// nossa cadeia ativa e devolve os hashes seguintes.
func (c *Chain) BlocksAfter(locator []Hash, stop Hash, max int) []Hash {
	c.mu.RLock()
	defer c.mu.RUnlock()
	start := int64(1)
	for _, h := range locator {
		if n := c.index[h]; n != nil && c.isActive(n) {
			start = n.height + 1
			break
		}
	}
	var out []Hash
	for h := start; h < int64(len(c.active)) && len(out) < max; h++ {
		out = append(out, c.active[h].hash)
		if c.active[h].hash == stop {
			break
		}
	}
	return out
}

func (c *Chain) HasBlock(h Hash) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, a := c.index[h]
	_, b := c.orphans[h]
	return a || b
}

func (c *Chain) GetBlock(h Hash) *Block {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if n := c.index[h]; n != nil {
		return n.block
	}
	if o := c.orphans[h]; o != nil {
		return o.block
	}
	return nil
}

func (c *Chain) BlockAtHeight(height int64) *Block {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if height < 0 || height >= int64(len(c.active)) {
		return nil
	}
	return c.active[height].block
}

// NextBlockInfo dá ao minerador o que ele precisa para montar o próximo bloco.
type NextBlockInfo struct {
	PrevHash Hash
	Height   int64
	Bits     uint32
	MinTime  int64
}

func (c *Chain) NextBlock() NextBlockInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	t := c.tip()
	return NextBlockInfo{PrevHash: t.hash, Height: t.height + 1, Bits: c.nextBits(t), MinTime: c.medianTimePast(t) + 1}
}

// errMissingInputs sinaliza que alguma entrada não foi encontrada (nem na
// cadeia, nem na mempool): pode ser gasto duplo OU uma tx cujo pai ainda não
// chegou. A mempool usa isso para decidir se guarda a tx como órfã.
var errMissingInputs = errors.New("entrada inexistente ou já gasta")

// checkTxInputs valida uma transação solta contra um "view" de UTXOs
// (cadeia + o que mais o chamador quiser, como saídas da mempool).
func checkTxInputs(tx *Tx, lookup func(OutPoint) (UtxoEntry, bool), nextHeight int64, p *Params) (int64, error) {
	if err := tx.CheckSanity(); err != nil {
		return 0, err
	}
	if tx.IsCoinbase() {
		return 0, errors.New("coinbase solta não é aceita")
	}
	sigHash := tx.SigHash()
	var in, out int64
	for i, input := range tx.Inputs {
		e, ok := lookup(input.Prev)
		if !ok {
			return 0, fmt.Errorf("entrada %s: %w", input.Prev, errMissingInputs)
		}
		if e.Coinbase && nextHeight-e.Height < p.CoinbaseMaturity {
			return 0, fmt.Errorf("coinbase imatura: faltam %d blocos", p.CoinbaseMaturity-(nextHeight-e.Height))
		}
		if err := tx.VerifyInput(i, e.Out, sigHash); err != nil {
			return 0, err
		}
		in += e.Out.Value
	}
	for _, o := range tx.Outputs {
		out += o.Value
	}
	if in < out {
		return 0, fmt.Errorf("saídas (%d) maiores que entradas (%d)", out, in)
	}
	return in - out, nil
}

// ValidateTx valida uma transação solta só contra o UTXO da ponta.
func (c *Chain) ValidateTx(tx *Tx) (int64, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	lookup := func(op OutPoint) (UtxoEntry, bool) { e, ok := c.utxo[op]; return e, ok }
	return checkTxInputs(tx, lookup, c.tip().height+1, c.p)
}

// LookupUtxo consulta uma saída não gasta da cadeia ativa.
func (c *Chain) LookupUtxo(op OutPoint) (UtxoEntry, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, ok := c.utxo[op]
	return e, ok
}

type AddressUtxo struct {
	OutPoint OutPoint `json:"outpoint"`
	Value    int64    `json:"value"`
	Height   int64    `json:"height"`
	Coinbase bool     `json:"coinbase"`
	Mature   bool     `json:"mature"`
}

func (c *Chain) UtxosFor(addr string) []AddressUtxo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	next := c.tip().height + 1
	var out []AddressUtxo
	for op, e := range c.utxo {
		if e.Out.Address == addr {
			out = append(out, AddressUtxo{op, e.Out.Value, e.Height, e.Coinbase, !e.Coinbase || next-e.Height >= c.p.CoinbaseMaturity})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Height < out[j].Height })
	return out
}

// Balances agrega o UTXO set por endereço (para o explorador).
func (c *Chain) Balances() map[string]int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	m := map[string]int64{}
	for _, e := range c.utxo {
		m[e.Out.Address] += e.Out.Value
	}
	return m
}

// TreeNode é a visão da árvore de blocos para o explorador (inclui forks).
type TreeNode struct {
	Hash     Hash   `json:"hash"`
	Prev     Hash   `json:"prev"`
	Height   int64  `json:"height"`
	Time     int64  `json:"time"`
	Bits     uint32 `json:"bits"`
	Txs      int    `json:"txs"`
	Miner    string `json:"miner"`
	Active   bool   `json:"active"`
	Invalid  bool   `json:"invalid"`
	Work     string `json:"work"`
	Received int64  `json:"received"`
}

// Tree devolve todos os blocos (de todos os ramos) com altura >= minHeight.
func (c *Chain) Tree(minHeight int64) []TreeNode {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []TreeNode
	for _, n := range c.index {
		if n.height < minHeight {
			continue
		}
		miner := ""
		if len(n.block.Txs[0].Outputs) > 0 {
			miner = n.block.Txs[0].Outputs[0].Address
		}
		out = append(out, TreeNode{n.hash, n.header.PrevBlock, n.height, n.header.Timestamp, n.header.Bits,
			len(n.block.Txs), miner, c.isActive(n), n.invalid, n.chainWork.Text(10), n.received.UnixMilli()})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Height != out[j].Height {
			return out[i].Height < out[j].Height
		}
		return out[i].Hash.String() < out[j].Hash.String()
	})
	return out
}

func (c *Chain) Stats() (blocks, orphans, utxos int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.index), len(c.orphans), len(c.utxo)
}

func (c *Chain) IsActiveBlock(h Hash) (bool, int64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	n := c.index[h]
	if n == nil {
		return false, -1
	}
	return c.isActive(n), n.height
}

// ---- índice de transações e histórico por endereço ----

type txLoc struct {
	node *blockNode
	tx   *Tx
}

// indexBlock mantém o txindex em sincronia com a cadeia ativa.
func (c *Chain) indexBlock(n *blockNode, add bool) {
	for _, tx := range n.block.Txs {
		if add {
			c.txIndex[tx.ID()] = txLoc{n, tx}
		} else {
			delete(c.txIndex, tx.ID())
		}
	}
}

// TxOutput devolve uma saída de uma tx confirmada (gasta ou não).
func (c *Chain) TxOutput(op OutPoint) (TxOut, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.txOutputLocked(op)
}

func (c *Chain) txOutputLocked(op OutPoint) (TxOut, bool) {
	loc, ok := c.txIndex[op.TxID]
	if !ok || int(op.Index) >= len(loc.tx.Outputs) {
		return TxOut{}, false
	}
	return loc.tx.Outputs[op.Index], true
}

type HistoryItem struct {
	TxID          Hash   `json:"txid"`
	Height        int64  `json:"height"`
	Confirmations int64  `json:"confirmations"`
	Time          int64  `json:"time"`
	Received      int64  `json:"received"` // soma das saídas para o endereço
	Sent          int64  `json:"sent"`     // soma das entradas que eram do endereço
	Coinbase      bool   `json:"coinbase"`
	Counterparty  string `json:"counterparty"` // outro endereço envolvido (o 1º)
}

// HistoryFor varre os últimos maxBlocks blocos da cadeia ativa procurando
// transações que pagam ou gastam o endereço (sem índice por endereço: um nó
// real usaria um "address index" ou a carteira guardaria o próprio histórico).
func (c *Chain) HistoryFor(addr string, maxBlocks int64) []HistoryItem {
	c.mu.RLock()
	defer c.mu.RUnlock()
	tip := c.tip().height
	var out []HistoryItem
	for h := tip; h >= 0 && h > tip-maxBlocks; h-- {
		n := c.active[h]
		for i, tx := range n.block.Txs {
			item := HistoryItem{TxID: tx.ID(), Height: h, Confirmations: tip - h + 1, Time: n.header.Timestamp, Coinbase: i == 0}
			var otherOut, otherIn string
			for _, o := range tx.Outputs {
				if o.Address == addr {
					item.Received += o.Value
				} else if otherOut == "" {
					otherOut = o.Address
				}
			}
			if i > 0 {
				for _, in := range tx.Inputs {
					if a := AddressFromPubKey(in.PubKey); a != addr {
						if otherIn == "" {
							otherIn = a
						}
					} else if prev, ok := c.txOutputLocked(in.Prev); ok {
						item.Sent += prev.Value
					}
				}
			}
			// Enviei: a contraparte é o destino. Recebi: é quem assinou.
			if item.Sent > 0 {
				item.Counterparty = otherOut
			} else {
				item.Counterparty = otherIn
			}
			if item.Received > 0 || item.Sent > 0 {
				out = append(out, item)
			}
		}
	}
	return out
}

// TxLocation diz em que bloco da cadeia ativa uma tx está.
type TxLocation struct {
	BlockHash     Hash  `json:"blockHash"`
	Height        int64 `json:"height"`
	Confirmations int64 `json:"confirmations"`
	BlockTime     int64 `json:"blockTime"`
	Index         int   `json:"index"` // posição no bloco (0 = coinbase)
}

func (c *Chain) LocateTx(id Hash) (*Tx, *TxLocation) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	loc, ok := c.txIndex[id]
	if !ok {
		return nil, nil
	}
	idx := 0
	for i, tx := range loc.node.block.Txs {
		if tx == loc.tx {
			idx = i
			break
		}
	}
	return loc.tx, &TxLocation{loc.node.hash, loc.node.height, c.tip().height - loc.node.height + 1, loc.node.header.Timestamp, idx}
}

// BlockFees calcula a taxa de cada tx de um bloco da cadeia ativa
// (entradas - saídas, com as entradas resolvidas pelo txindex). -1 = não
// calculável (bloco fora da cadeia ativa). A coinbase fica com 0.
func (c *Chain) BlockFees(b *Block) (perTx []int64, total int64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	perTx = make([]int64, len(b.Txs))
	for i, tx := range b.Txs {
		if i == 0 {
			continue
		}
		var in, out int64
		for _, input := range tx.Inputs {
			prev, ok := c.txOutputLocked(input.Prev)
			if !ok {
				in = -1
				break
			}
			in += prev.Value
		}
		if in < 0 {
			perTx[i] = -1
			continue
		}
		for _, o := range tx.Outputs {
			out += o.Value
		}
		perTx[i] = in - out
		total += in - out
	}
	return perTx, total
}
