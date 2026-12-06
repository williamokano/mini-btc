package core

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Mempool: transações válidas aguardando um minerador. Simplificação: só
// aceitamos tx que gastam saídas JÁ confirmadas (sem cadeias de tx não
// confirmadas, sem RBF/CPFP).
type Mempool struct {
	mu     sync.Mutex
	chain  *Chain
	txs    map[Hash]*MempoolEntry
	spends map[OutPoint]Hash
	max    int
}

type MempoolEntry struct {
	Tx    *Tx       `json:"tx"`
	ID    Hash      `json:"id"`
	Fee   int64     `json:"fee"`
	Size  int       `json:"size"`
	Added time.Time `json:"added"`
}

var ErrKnownTx = errors.New("transação já conhecida")

func NewMempool(c *Chain) *Mempool {
	return &Mempool{chain: c, txs: map[Hash]*MempoolEntry{}, spends: map[OutPoint]Hash{}, max: 5000}
}

func (m *Mempool) Add(tx *Tx) (Hash, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.addLocked(tx, time.Now())
}

func (m *Mempool) addLocked(tx *Tx, added time.Time) (Hash, error) {
	id := tx.ID()
	if _, ok := m.txs[id]; ok {
		return id, ErrKnownTx
	}
	if len(m.txs) >= m.max {
		return id, errors.New("mempool cheia")
	}
	fee, err := m.chain.ValidateTx(tx)
	if err != nil {
		return id, err
	}
	for _, in := range tx.Inputs {
		if other, ok := m.spends[in.Prev]; ok {
			return id, fmt.Errorf("conflito: %s já é gasta pela tx %s na mempool", in.Prev, other.Short())
		}
	}
	m.txs[id] = &MempoolEntry{Tx: tx, ID: id, Fee: fee, Size: tx.Size(), Added: added}
	for _, in := range tx.Inputs {
		m.spends[in.Prev] = id
	}
	return id, nil
}

// Update é chamado quando a ponta muda: remove o que foi minerado ou ficou
// inválido, e devolve à mempool as tx de blocos desconectados numa reorg
// (elas não "somem": voltam a esperar por um bloco).
func (m *Mempool) Update(res *ProcessResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	type cand struct {
		tx    *Tx
		added time.Time
	}
	var cands []cand
	for _, b := range res.Disconnected {
		for _, tx := range b.Txs[1:] {
			cands = append(cands, cand{tx, time.Now()})
		}
	}
	old := make([]*MempoolEntry, 0, len(m.txs))
	for _, e := range m.txs {
		old = append(old, e)
	}
	sort.Slice(old, func(i, j int) bool { return old[i].Added.Before(old[j].Added) })
	for _, e := range old {
		cands = append(cands, cand{e.Tx, e.Added})
	}
	m.txs = map[Hash]*MempoolEntry{}
	m.spends = map[OutPoint]Hash{}
	for _, c := range cands {
		m.addLocked(c.tx, c.added) // tx confirmadas/inválidas falham e são descartadas
	}
}

func (m *Mempool) Get(id Hash) *Tx {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.txs[id]; e != nil {
		return e.Tx
	}
	return nil
}

func (m *Mempool) Has(id Hash) bool { return m.Get(id) != nil }

// Entries ordenadas por taxa por byte (o que um minerador racional prefere).
func (m *Mempool) Entries() []*MempoolEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*MempoolEntry, 0, len(m.txs))
	for _, e := range m.txs {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Fee*int64(out[j].Size) > out[j].Fee*int64(out[i].Size)
	})
	return out
}

func (m *Mempool) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.txs)
}
