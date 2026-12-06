package core

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Mempool: transações válidas aguardando um minerador.
//
// Como no Bitcoin Core, uma tx pode gastar saídas de OUTRA tx que ainda está
// na mempool (cadeia de tx não confirmadas). Isso é essencial numa reorg:
// quando um ramo é desfeito, uma tx e todas as suas descendentes voltam
// juntas para a mempool.
//
// Tx que chegam antes do pai (comum na propagação P2P) ficam num pool de
// órfãs até o pai aparecer. Não há RBF (substituição por taxa).
type Mempool struct {
	mu      sync.Mutex
	chain   *Chain
	txs     map[Hash]*MempoolEntry
	spends  map[OutPoint]Hash // quem na mempool gasta cada saída
	orphans map[Hash]*orphanTx
	max     int

	journal MempoolJournal // opcional: WAL (registra cada mudança na hora)
	quiet   bool           // suprime o journal durante reconstruções
}

// SetJournal liga um write-ahead log (ver mempool_wal.go).
func (m *Mempool) SetJournal(j MempoolJournal) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.journal = j
}

type MempoolEntry struct {
	Tx    *Tx       `json:"tx"`
	ID    Hash      `json:"id"`
	Fee   int64     `json:"fee"`
	Size  int       `json:"size"`
	Added time.Time `json:"added"`
	Depth int       `json:"depth"` // 0 = só gasta saídas confirmadas; n = n ancestrais na mempool
}

type orphanTx struct {
	tx    *Tx
	added time.Time
}

const (
	maxMempoolDepth = 50   // limite de gerações não confirmadas (o Core usa 25 ancestrais)
	maxOrphanTxs    = 2000 // limite do pool de órfãs
	orphanTTL       = 20 * time.Minute
)

var (
	ErrKnownTx = errors.New("transação já conhecida")
	// ErrOrphanTx: alguma entrada não existe nem na cadeia nem na mempool.
	// A tx fica guardada esperando o pai (o nó pode pedi-lo aos peers).
	ErrOrphanTx = errors.New("tx órfã: entrada desconhecida, aguardando a tx pai")
)

func NewMempool(c *Chain) *Mempool {
	return &Mempool{chain: c, txs: map[Hash]*MempoolEntry{}, spends: map[OutPoint]Hash{}, orphans: map[Hash]*orphanTx{}, max: 20000}
}

// Add tenta aceitar a tx. Devolve os IDs aceitos: a própria tx seguida das
// órfãs que ela "destravou". Se a tx for órfã, devolve ErrOrphanTx.
func (m *Mempool) Add(tx *Tx) ([]Hash, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	id, err := m.addLocked(tx, now)
	if errors.Is(err, ErrOrphanTx) {
		m.stashOrphan(id, tx, now)
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	return append([]Hash{id}, m.adoptOrphans(id, now)...), nil
}

func (m *Mempool) addLocked(tx *Tx, added time.Time) (Hash, error) {
	id := tx.ID()
	if _, ok := m.txs[id]; ok {
		return id, ErrKnownTx
	}
	if len(m.txs) >= m.max {
		return id, errors.New("mempool cheia")
	}
	for _, in := range tx.Inputs {
		if other, ok := m.spends[in.Prev]; ok {
			return id, fmt.Errorf("conflito: %s já é gasta pela tx %s na mempool", in.Prev, other.Short())
		}
	}
	// "View" = UTXO da cadeia + saídas das tx da mempool.
	nextHeight := m.chain.Tip().Height + 1
	depth := 0
	lookup := func(op OutPoint) (UtxoEntry, bool) {
		if parent := m.txs[op.TxID]; parent != nil {
			if int(op.Index) >= len(parent.Tx.Outputs) {
				return UtxoEntry{}, false
			}
			depth = max(depth, parent.Depth+1)
			return UtxoEntry{Out: parent.Tx.Outputs[op.Index], Height: nextHeight}, true
		}
		return m.chain.LookupUtxo(op)
	}
	fee, err := checkTxInputs(tx, lookup, nextHeight, m.chain.Params())
	if errors.Is(err, errMissingInputs) {
		return id, ErrOrphanTx
	}
	if err != nil {
		return id, err
	}
	if depth > maxMempoolDepth {
		return id, fmt.Errorf("cadeia de tx não confirmadas longa demais (%d)", depth)
	}
	m.txs[id] = &MempoolEntry{Tx: tx, ID: id, Fee: fee, Size: tx.Size(), Added: added, Depth: depth}
	for _, in := range tx.Inputs {
		m.spends[in.Prev] = id
	}
	if m.journal != nil && !m.quiet {
		m.journal.RecordAdd(tx, added)
	}
	return id, nil
}

func (m *Mempool) stashOrphan(id Hash, tx *Tx, added time.Time) {
	if _, ok := m.orphans[id]; ok {
		return
	}
	for k, o := range m.orphans { // órfãs expiram (o pai provavelmente nunca virá)
		if added.Sub(o.added) > orphanTTL {
			delete(m.orphans, k)
		}
	}
	if len(m.orphans) >= maxOrphanTxs { // despeja a mais antiga
		var oldest Hash
		var ot time.Time
		for k, o := range m.orphans {
			if ot.IsZero() || o.added.Before(ot) {
				oldest, ot = k, o.added
			}
		}
		delete(m.orphans, oldest)
	}
	m.orphans[id] = &orphanTx{tx, added}
}

// adoptOrphans tenta aceitar as órfãs que gastam saídas de parent, em cascata.
func (m *Mempool) adoptOrphans(parent Hash, now time.Time) []Hash {
	var adopted []Hash
	queue := []Hash{parent}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for oid, o := range m.orphans {
			if !spendsFrom(o.tx, p) {
				continue
			}
			delete(m.orphans, oid)
			id, err := m.addLocked(o.tx, o.added)
			if errors.Is(err, ErrOrphanTx) { // ainda falta outro pai
				m.orphans[oid] = o
				continue
			}
			if err == nil {
				adopted = append(adopted, id)
				queue = append(queue, id)
			}
		}
	}
	return adopted
}

func spendsFrom(tx *Tx, parent Hash) bool {
	for _, in := range tx.Inputs {
		if in.Prev.TxID == parent {
			return true
		}
	}
	return false
}

// MissingParents devolve os txids dos pais que faltam para uma tx órfã.
func (m *Mempool) MissingParents(tx *Tx) []Hash {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Hash
	seen := map[Hash]bool{}
	for _, in := range tx.Inputs {
		p := in.Prev.TxID
		if seen[p] || m.txs[p] != nil {
			continue
		}
		if _, ok := m.chain.LookupUtxo(in.Prev); ok {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// Update é chamado quando a ponta muda. Reconstrói a mempool:
//   - tx de blocos DESCONECTADOS numa reorg voltam (com suas descendentes);
//   - tx confirmadas no novo ramo, ou que conflitam com ele, caem;
//   - órfãs cujo pai acabou de aparecer são adotadas.
//
// A reinserção é feita em várias passadas para respeitar a ordem
// pai -> filha mesmo que os candidatos venham fora de ordem.
func (m *Mempool) Update(res *ProcessResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	type cand struct {
		tx       *Tx
		added    time.Time
		wasOrphn bool
	}
	var cands []cand
	now := time.Now()
	// res.Disconnected vem da ponta para trás: invertemos para pais antes de filhas.
	for i := len(res.Disconnected) - 1; i >= 0; i-- {
		for _, tx := range res.Disconnected[i].Txs[1:] {
			cands = append(cands, cand{tx, now, false})
		}
	}
	old := make([]*MempoolEntry, 0, len(m.txs))
	for _, e := range m.txs {
		old = append(old, e)
	}
	sort.Slice(old, func(i, j int) bool {
		if old[i].Depth != old[j].Depth {
			return old[i].Depth < old[j].Depth
		}
		return old[i].Added.Before(old[j].Added)
	})
	for _, e := range old {
		cands = append(cands, cand{e.Tx, e.Added, false})
	}
	for _, o := range m.orphans {
		cands = append(cands, cand{o.tx, o.added, true})
	}
	before := m.txs
	m.txs = map[Hash]*MempoolEntry{}
	m.spends = map[OutPoint]Hash{}
	m.orphans = map[Hash]*orphanTx{}
	// Reconstrução silenciosa: no fim, o journal recebe só a DIFERENÇA (o que
	// saiu e o que entrou), senão o WAL cresceria com a mempool inteira a cada bloco.
	m.quiet = true
	defer func() {
		m.quiet = false
		if m.journal == nil {
			return
		}
		for id := range before {
			if _, still := m.txs[id]; !still {
				m.journal.RecordDel(id)
			}
		}
		for id, e := range m.txs {
			if _, was := before[id]; !was {
				m.journal.RecordAdd(e.Tx, e.Added)
			}
		}
	}()

	pending := cands
	for progress := true; progress && len(pending) > 0; {
		progress = false
		var next []cand
		for _, c := range pending {
			_, err := m.addLocked(c.tx, c.added)
			switch {
			case err == nil:
				progress = true
			case errors.Is(err, ErrOrphanTx):
				next = append(next, c) // talvez o pai entre numa passada seguinte
			} // demais erros (já confirmada, conflito...) = descartada
		}
		pending = next
	}
	// Sobrou sem entradas: se já era órfã, segue esperando o pai. Se veio de
	// um bloco desfeito ou da mempool antiga, as entradas foram gastas ou não
	// existem no novo ramo (ex.: já confirmada, ou gastava coinbase do ramo
	// perdedor): é descartada.
	for _, c := range pending {
		if c.wasOrphn {
			m.stashOrphan(c.tx.ID(), c.tx, c.added)
		}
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

// Entries devolve a mempool na ordem em que um minerador deve incluí-la:
// prioriza taxa por byte, mas SEMPRE coloca os pais antes das filhas (um
// bloco em que a filha vem antes do pai é inválido). Puxar o pai para frente
// por causa de uma filha bem paga é a ideia do CPFP (child pays for parent).
func (m *Mempool) Entries() []*MempoolEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	byRate := make([]*MempoolEntry, 0, len(m.txs))
	for _, e := range m.txs {
		byRate = append(byRate, e)
	}
	sort.Slice(byRate, func(i, j int) bool {
		a, b := byRate[i], byRate[j]
		if l, r := a.Fee*int64(b.Size), b.Fee*int64(a.Size); l != r {
			return l > r
		}
		return a.ID.String() < b.ID.String() // desempate determinístico
	})
	out := make([]*MempoolEntry, 0, len(byRate))
	emitted := make(map[Hash]bool, len(byRate))
	var visit func(e *MempoolEntry)
	visit = func(e *MempoolEntry) {
		if emitted[e.ID] {
			return
		}
		emitted[e.ID] = true
		for _, in := range e.Tx.Inputs {
			if p := m.txs[in.Prev.TxID]; p != nil {
				visit(p)
			}
		}
		out = append(out, e)
	}
	for _, e := range byRate {
		visit(e)
	}
	return out
}

func (m *Mempool) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.txs)
}

func (m *Mempool) OrphanCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.orphans)
}

// PendingItem: efeito de uma tx não confirmada sobre um endereço.
type PendingItem struct {
	TxID         Hash      `json:"txid"`
	Received     int64     `json:"received"`
	Sent         int64     `json:"sent"`
	Fee          int64     `json:"fee"`
	Added        time.Time `json:"added"`
	Depth        int       `json:"depth"`
	Counterparty string    `json:"counterparty"`
}

// PendingFor lista as tx da mempool que pagam ou gastam o endereço.
func (m *Mempool) PendingFor(addr string) []PendingItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []PendingItem
	for _, e := range m.txs {
		it := PendingItem{TxID: e.ID, Fee: e.Fee, Added: e.Added, Depth: e.Depth}
		var otherOut, otherIn string
		for _, o := range e.Tx.Outputs {
			if o.Address == addr {
				it.Received += o.Value
			} else if otherOut == "" {
				otherOut = o.Address
			}
		}
		for _, in := range e.Tx.Inputs {
			if a := AddressFromPubKey(in.PubKey); a != addr {
				if otherIn == "" {
					otherIn = a
				}
				continue
			}
			if p := m.txs[in.Prev.TxID]; p != nil && int(in.Prev.Index) < len(p.Tx.Outputs) {
				it.Sent += p.Tx.Outputs[in.Prev.Index].Value
			} else if prev, ok := m.chain.TxOutput(in.Prev); ok {
				it.Sent += prev.Value
			}
		}
		if it.Received == 0 && it.Sent == 0 {
			continue
		}
		if it.Sent > 0 {
			it.Counterparty = otherOut
		} else {
			it.Counterparty = otherIn
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Added.After(out[j].Added) })
	return out
}

// SpentInMempool diz se uma saída já está sendo gasta por uma tx pendente.
func (m *Mempool) SpentInMempool(op OutPoint) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.spends[op]
	return ok
}

// ---------- persistência (opcional) ----------

// SavedTx é uma tx da mempool como gravada em disco.
type SavedTx struct {
	Tx     *Tx       `json:"tx"`
	Added  time.Time `json:"added"`
	Orphan bool      `json:"orphan,omitempty"`
}

// Snapshot devolve a mempool em ordem pai -> filha (+ órfãs), pronta para gravar.
func (m *Mempool) Snapshot() []SavedTx {
	entries := m.Entries() // já topológica
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]SavedTx, 0, len(entries)+len(m.orphans))
	for _, e := range entries {
		out = append(out, SavedTx{Tx: e.Tx, Added: e.Added})
	}
	for _, o := range m.orphans {
		out = append(out, SavedTx{Tx: o.tx, Added: o.added, Orphan: true})
	}
	return out
}

// Restore recoloca tx salvas, REVALIDANDO cada uma contra a cadeia atual: o
// que foi confirmado ou ficou inválido enquanto o nó estava desligado cai.
// Devolve quantas voltaram à mempool e quantas viraram órfãs.
func (m *Mempool) Restore(saved []SavedTx) (restored, orphans int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.quiet = true // o estado restaurado vira um checkpoint logo em seguida
	defer func() { m.quiet = false }()
	pending := saved
	for progress := true; progress && len(pending) > 0; { // várias passadas: pai antes de filha
		progress = false
		var next []SavedTx
		for _, s := range pending {
			_, err := m.addLocked(s.Tx, s.Added)
			switch {
			case err == nil:
				restored++
				progress = true
			case errors.Is(err, ErrOrphanTx):
				next = append(next, s)
			}
		}
		pending = next
	}
	for _, s := range pending {
		if s.Orphan { // só quem já era órfã continua esperando o pai
			m.stashOrphan(s.Tx.ID(), s.Tx, s.Added)
			orphans++
		}
	}
	return restored, orphans
}
