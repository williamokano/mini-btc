package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Spent-coin memory (protects the HONEST PAYER against an accidental double spend).
//
// The wallet records on disk every coin (outpoint) that IT spent, and refuses to
// spend it again even if the node says it is free (e.g. the node is in a
// partition that never saw the previous send). A reservation is only released
// when the user explicitly abandons it (like Bitcoin Core's
// "abandontransaction") or after reservationTTL.
//
// A reservation is NEVER released just because the coin vanished from the UTXO
// set in one node's view: "actually spent" only holds in that partition.
// Releasing on that basis was a real bug (a wallet on side A cleared the
// reservation and another one, on side C, spent the coin again). A reservation
// for a coin that does not appear in the current view is harmless; it only
// matters at spend time: coin visible as free + reserved = refuse.
//
// Limitation: this does not protect the RECIPIENT against a malicious payer, who
// can use another wallet. That protection belongs to the recipient
// (confirmations, partition detection, multiple sources).
type reservation struct {
	Account string `json:"account"`
	TxID    string `json:"txid"`
	Time    int64  `json:"time"`
}

type spentMemory struct {
	mu   sync.Mutex
	path string
}

func newSpentMemory(dir string) *spentMemory {
	return &spentMemory{path: filepath.Join(dir, ".spent.json")}
}

// load rereads from disk on every use: several wallets (processes) in the same
// directory see each other's reservations.
func (m *spentMemory) load() map[string]reservation {
	out := map[string]reservation{}
	if data, err := os.ReadFile(m.path); err == nil {
		json.Unmarshal(data, &out)
	}
	cutoff := time.Now().Add(-reservationTTL).Unix()
	for op, r := range out {
		if r.Time < cutoff {
			delete(out, op)
		}
	}
	return out
}

const reservationTTL = 30 * 24 * time.Hour

func (m *spentMemory) save(r map[string]reservation) {
	data, _ := json.MarshalIndent(r, "", "  ")
	tmp := m.path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		os.Rename(tmp, m.path)
	}
}

func (m *spentMemory) Reserve(account, txid string, outpoints []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.load()
	for _, op := range outpoints {
		r[op] = reservation{account, txid, time.Now().Unix()}
	}
	m.save(r)
}

func (m *spentMemory) All() map[string]reservation {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.load()
}

// Abandon releases the coins reserved by a tx (the user takes on the risk).
func (m *spentMemory) Abandon(txid string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.load()
	n := 0
	for op, res := range r {
		if res.TxID == txid {
			delete(r, op)
			n++
		}
	}
	m.save(r)
	return n
}
