package p2p

import (
	"math/rand"
	"sort"
	"sync"
	"time"
)

// AddrBook é o "caderninho de endereços" do nó (peers.dat no Bitcoin Core).
// Endereços chegam de 3 fontes: DNS seeds, mensagens addr de outros peers e
// configuração manual (addnode). O nó tenta conectar com backoff exponencial.
type AddrBook struct {
	mu sync.Mutex
	m  map[string]*AddrInfo
}

type AddrInfo struct {
	Addr        string    `json:"addr"`
	Source      string    `json:"source"`
	FirstSeen   time.Time `json:"firstSeen"`
	LastAttempt time.Time `json:"lastAttempt"`
	LastSuccess time.Time `json:"lastSuccess"`
	Attempts    int       `json:"attempts"`
	NodeID      uint64    `json:"nodeId"`
	Self        bool      `json:"self"`
	Static      bool      `json:"static"`
}

const maxBookSize = 2000

func NewAddrBook() *AddrBook { return &AddrBook{m: map[string]*AddrInfo{}} }

// Add devolve true se o endereço é novo.
func (b *AddrBook) Add(addr, source string, static bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a, ok := b.m[addr]; ok {
		if static {
			a.Static = true
		}
		return false
	}
	if len(b.m) >= maxBookSize {
		b.evictLocked()
	}
	b.m[addr] = &AddrInfo{Addr: addr, Source: source, FirstSeen: time.Now(), Static: static}
	return true
}

func (b *AddrBook) evictLocked() {
	for k, a := range b.m { // remove um endereço que nunca funcionou
		if a.LastSuccess.IsZero() && !a.Static {
			delete(b.m, k)
			return
		}
	}
}

func (b *AddrBook) Attempt(addr string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a := b.m[addr]; a != nil {
		a.Attempts++
		a.LastAttempt = time.Now()
	}
}

func (b *AddrBook) Good(addr string, nodeID uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a := b.m[addr]; a != nil {
		a.Attempts = 0
		a.LastSuccess = time.Now()
		a.NodeID = nodeID
	}
}

func (b *AddrBook) MarkSelf(addr string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a := b.m[addr]; a != nil {
		a.Self = true
	}
}

func (b *AddrBook) SetNodeID(addr string, id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a := b.m[addr]; a != nil {
		a.NodeID = id
	}
}

// backoff: 2s, 4s, 8s... até 60s. Endereços estáticos nunca são esquecidos.
func backoff(attempts int) time.Duration {
	d := 2 * time.Second << min(attempts, 5)
	return min(d, 60*time.Second)
}

// Candidates devolve endereços elegíveis para discagem, embaralhados.
func (b *AddrBook) Candidates(skip func(*AddrInfo) bool) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	var out []string
	for _, a := range b.m {
		if a.Self || skip(a) {
			continue
		}
		if !a.LastAttempt.IsZero() && now.Sub(a.LastAttempt) < backoff(a.Attempts) {
			continue
		}
		out = append(out, a.Addr)
	}
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	// estáticos primeiro
	sort.SliceStable(out, func(i, j int) bool { return b.m[out[i]].Static && !b.m[out[j]].Static })
	return out
}

// Sample devolve até n endereços para responder getaddr.
func (b *AddrBook) Sample(n int) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, a := range b.m {
		if !a.Self && (a.Attempts < 3 || !a.LastSuccess.IsZero()) {
			out = append(out, a.Addr)
		}
	}
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	if len(out) > n {
		out = out[:n]
	}
	return out
}

func (b *AddrBook) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.m)
}

func (b *AddrBook) All() []AddrInfo {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]AddrInfo, 0, len(b.m))
	for _, a := range b.m {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Addr < out[j].Addr })
	return out
}
