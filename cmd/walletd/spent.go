package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Memória de gastos (proteção do PAGADOR HONESTO contra gasto duplo acidental).
//
// A carteira grava, em disco, cada moeda (outpoint) que ELA gastou, e se recusa
// a gastá-la de novo mesmo que o nó diga que está livre (ex.: o nó está numa
// partição que nunca viu o envio anterior). A reserva só sai quando a moeda
// deixa de existir no UTXO set (foi gasta de fato) ou quando o usuário a
// abandona explicitamente (como o "abandontransaction" do Bitcoin Core) ou
// depois de reservationTTL.
//
// A reserva NUNCA é liberada só porque a moeda sumiu do UTXO set na visão de um
// nó: "gasta de fato" só vale naquela partição. Liberar por isso foi um bug real
// (uma carteira do lado A apagou a reserva e outra, do lado C, gastou de novo).
// Reserva de moeda que não aparece na visão atual é inofensiva; ela só importa
// na hora de gastar: moeda visível como livre + reservada = recusar.
//
// Limite: isso não protege QUEM RECEBE contra um pagador malicioso, que pode
// usar outra carteira. Essa proteção é do recebedor (confirmações, detecção de
// partição, múltiplas fontes).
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
	return &spentMemory{path: filepath.Join(dir, ".gastos.json")}
}

// load relê do disco a cada uso: várias carteiras (processos) no mesmo
// diretório enxergam as reservas umas das outras.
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

// Abandon libera as moedas reservadas por uma tx (o usuário assume o risco).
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
