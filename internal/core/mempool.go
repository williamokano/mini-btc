package core

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Mempool: valid transactions waiting for a miner.
//
// As in Bitcoin Core, a tx may spend outputs of ANOTHER tx that is still in
// the mempool (a chain of unconfirmed txs). This is essential in a reorg:
// when a branch is undone, a tx and all of its descendants return to the
// mempool together.
//
// Txs that arrive before their parent (common in P2P propagation) wait in an
// orphan pool until the parent shows up. There is no RBF (replace-by-fee).
type Mempool struct {
	mu      sync.Mutex
	chain   *Chain
	txs     map[Hash]*MempoolEntry
	spends  map[OutPoint]Hash // which mempool tx spends each output
	orphans map[Hash]*orphanTx
	max     int

	journal MempoolJournal // optional: WAL (records each change as it happens)
	quiet   bool           // suppresses the journal during rebuilds
}

// SetJournal attaches a write-ahead log (see mempool_wal.go).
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
	Depth int       `json:"depth"` // 0 = spends only confirmed outputs; n = n ancestors in the mempool
}

type orphanTx struct {
	tx    *Tx
	added time.Time
}

const (
	maxMempoolDepth = 50   // max unconfirmed generations (Core uses 25 ancestors)
	maxOrphanTxs    = 2000 // orphan pool limit
	orphanTTL       = 20 * time.Minute
)

var (
	ErrKnownTx = errors.New("transaction already known")
	// ErrOrphanTx: some input exists neither in the chain nor in the mempool.
	// The tx is kept waiting for its parent (the node may request it from peers).
	ErrOrphanTx = errors.New("orphan tx: unknown input, waiting for the parent tx")
)

func NewMempool(c *Chain) *Mempool {
	return &Mempool{chain: c, txs: map[Hash]*MempoolEntry{}, spends: map[OutPoint]Hash{}, orphans: map[Hash]*orphanTx{}, max: 20000}
}

// Add tries to accept the tx. Returns the accepted IDs: the tx itself followed by
// the orphans it "unlocked". If the tx is an orphan, returns ErrOrphanTx.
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
		return id, errors.New("mempool full")
	}
	for _, in := range tx.Inputs {
		if other, ok := m.spends[in.Prev]; ok {
			return id, fmt.Errorf("conflict: %s is already spent by tx %s in the mempool", in.Prev, other.Short())
		}
	}
	// "View" = chain UTXOs + outputs of mempool txs.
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
		return id, fmt.Errorf("chain of unconfirmed txs too long (%d)", depth)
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
	for k, o := range m.orphans { // orphans expire (the parent will probably never arrive)
		if added.Sub(o.added) > orphanTTL {
			delete(m.orphans, k)
		}
	}
	if len(m.orphans) >= maxOrphanTxs { // evict the oldest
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

// adoptOrphans tries to accept the orphans that spend outputs of parent, cascading.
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
			if errors.Is(err, ErrOrphanTx) { // still missing another parent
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

// MissingParents returns the txids of the missing parents of an orphan tx.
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

// Update is called when the tip changes. It rebuilds the mempool:
//   - txs from blocks DISCONNECTED in a reorg come back (with their descendants);
//   - txs confirmed on the new branch, or conflicting with it, are dropped;
//   - orphans whose parent just showed up are adopted.
//
// Reinsertion is done in several passes to respect parent -> child order
// even if the candidates arrive out of order.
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
	// res.Disconnected goes from the tip backwards: reverse it so parents come before children.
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
	// Silent rebuild: at the end, the journal receives only the DIFFERENCE (what
	// left and what entered); otherwise the WAL would grow by the whole mempool on every block.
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
				next = append(next, c) // the parent may get in on a later pass
			} // other errors (already confirmed, conflict...) = dropped
		}
		pending = next
	}
	// Left over without inputs: if it was already an orphan, it keeps waiting for
	// its parent. If it came from an undone block or the old mempool, its inputs
	// were spent or do not exist on the new branch (e.g. already confirmed, or it
	// spent a coinbase from the losing branch): it is dropped.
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

// Entries returns the mempool in the order a miner should include it:
// prioritizes fee per byte, but ALWAYS places parents before children (a
// block in which the child comes before the parent is invalid). Pulling the
// parent forward because of a well-paying child is the idea behind CPFP
// (child pays for parent).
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
		return a.ID.String() < b.ID.String() // deterministic tie-break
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

// PendingItem: the effect of an unconfirmed tx on an address.
type PendingItem struct {
	TxID         Hash      `json:"txid"`
	Received     int64     `json:"received"`
	Sent         int64     `json:"sent"`
	Fee          int64     `json:"fee"`
	Added        time.Time `json:"added"`
	Depth        int       `json:"depth"`
	Counterparty string    `json:"counterparty"`
}

// PendingFor lists the mempool txs that pay or spend the address.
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

// SpentInMempool reports whether an output is already being spent by a pending tx.
func (m *Mempool) SpentInMempool(op OutPoint) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.spends[op]
	return ok
}

// ---------- persistence (optional) ----------

// SavedTx is a mempool tx as written to disk.
type SavedTx struct {
	Tx     *Tx       `json:"tx"`
	Added  time.Time `json:"added"`
	Orphan bool      `json:"orphan,omitempty"`
}

// Snapshot returns the mempool in parent -> child order (+ orphans), ready to write.
func (m *Mempool) Snapshot() []SavedTx {
	entries := m.Entries() // already topological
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

// Restore puts saved txs back, REVALIDATING each one against the current chain:
// whatever got confirmed or became invalid while the node was off is dropped.
// Returns how many returned to the mempool and how many became orphans.
func (m *Mempool) Restore(saved []SavedTx) (restored, orphans int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.quiet = true // the restored state becomes a checkpoint right afterwards
	defer func() { m.quiet = false }()
	pending := saved
	for progress := true; progress && len(pending) > 0; { // several passes: parent before child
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
		if s.Orphan { // only txs that were already orphans keep waiting for their parent
			m.stashOrphan(s.Tx.ID(), s.Tx, s.Added)
			orphans++
		}
	}
	return restored, orphans
}
