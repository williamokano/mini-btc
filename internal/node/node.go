// Package node junta cadeia + mempool + rede e expõe uma API HTTP (o
// equivalente ao RPC do bitcoind) usada pelo minerador, pela carteira e pelo
// explorador visual.
package node

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"minibtc/internal/core"
	"minibtc/internal/p2p"
)

type Config struct {
	Name       string
	DataDir    string // vazio = só memória
	P2PListen  string
	HTTPListen string
	DNSSeeds   []string
	Peers      []string
	Beacon     string // URL do canal secundário (opcional)
	// Mempool: "memory" (padrão; tx pendentes somem se o nó reiniciar) ou
	// "disk" (write-ahead log em DataDir/mempool.wal + checkpoints em
	// mempool.jsonl; ao subir, recarrega revalidando tudo).
	Mempool string
	// MempoolFsync: intervalo do group commit do WAL (0 = fsync a cada registro).
	MempoolFsync time.Duration
	Params       *core.Params
	Logf         func(format string, args ...any)
}

type Event struct {
	Seq  int64  `json:"seq"`
	Time int64  `json:"time"` // ms
	Kind string `json:"kind"`
	Msg  string `json:"msg"`
}

type Node struct {
	cfg     Config
	Chain   *core.Chain
	Mempool *core.Mempool
	P2P     *p2p.Server
	store   *core.Store
	started time.Time

	evMu   sync.Mutex
	events []Event
	evSeq  int64

	labelMu sync.Mutex
	labels  map[string]string // endereço -> nome (cosmético, local)

	partition partitionDetector

	wal       *core.MempoolWAL // nil = mempool só em memória
	stopSaver chan struct{}
}

func New(cfg Config) (*Node, error) {
	if cfg.Params == nil {
		cfg.Params = core.DevParams
	}
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	n := &Node{cfg: cfg, Chain: core.NewChain(cfg.Params), labels: map[string]string{}, started: time.Now()}
	if cfg.DataDir != "" {
		store, blocks, err := core.OpenStore(cfg.DataDir)
		if err != nil {
			return nil, err
		}
		for _, b := range blocks {
			n.Chain.ProcessBlock(b)
		}
		n.Chain.AttachStore(store)
		n.store = store
		if len(blocks) > 0 {
			t := n.Chain.Tip()
			n.event("chain", "recarregados %d blocos do disco; altura %d", len(blocks), t.Height)
		}
	}
	n.Mempool = core.NewMempool(n.Chain)
	switch cfg.Mempool {
	case "", "memory":
	case "disk":
		if cfg.DataDir == "" {
			return nil, errors.New("-mempool disk exige -datadir")
		}
		saved, replayed, err := core.LoadMempoolState(cfg.DataDir)
		if err != nil {
			return nil, fmt.Errorf("lendo a mempool salva: %w", err)
		}
		if len(saved) > 0 || replayed > 0 {
			restored, orphans := n.Mempool.Restore(saved)
			n.event("mempool", "mempool recuperada do disco (checkpoint + %d registros do WAL): %d tx, %d voltaram, %d órfãs, %d descartadas (confirmadas ou inválidas enquanto o nó estava fora)",
				replayed, len(saved), restored, orphans, len(saved)-restored-orphans)
		}
		wal, err := core.OpenMempoolWAL(cfg.DataDir, cfg.MempoolFsync)
		if err != nil {
			return nil, err
		}
		n.wal = wal
		n.Mempool.SetJournal(wal)
		if err := wal.Checkpoint(n.Mempool.Snapshot); err != nil { // começa com WAL limpo
			return nil, err
		}
	default:
		return nil, fmt.Errorf("-mempool deve ser memory ou disk (veio %q)", cfg.Mempool)
	}
	n.P2P = p2p.NewServer(p2p.Config{
		Network:    cfg.Params.NetworkID,
		ListenAddr: cfg.P2PListen,
		DNSSeeds:   cfg.DNSSeeds,
		Peers:      cfg.Peers,
		UserAgent:  "/minibtc:0.1/" + cfg.Name,
		Logf:       cfg.Logf,
		OnEvent:    func(kind, msg string) { n.recordEvent(kind, msg) },
	}, n)
	return n, nil
}

func (n *Node) Start() error {
	if err := n.P2P.Start(); err != nil {
		return err
	}
	if n.cfg.Beacon != "" {
		go n.beaconLoop(n.cfg.Beacon)
	}
	if n.wal != nil {
		n.stopSaver = make(chan struct{})
		go func() { // checkpoints: a cada intervalo ou quando o WAL fica grande
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			last := time.Now()
			for {
				select {
				case <-t.C:
					if time.Since(last) >= checkpointInterval || n.wal.Records() >= checkpointRecords {
						n.checkpointMempool()
						last = time.Now()
					}
				case <-n.stopSaver:
					return
				}
			}
		}()
	}
	go func() { // avalia os sinais de partição periodicamente (gera eventos)
		for range time.Tick(10 * time.Second) {
			n.Warnings()
		}
	}()
	n.event("node", "nó %s iniciado; p2p em %s; gênesis %s", n.cfg.Name, n.P2P.Addr(), n.Chain.GenesisHash().Short())
	return nil
}

var (
	checkpointInterval = 60 * time.Second
	checkpointRecords  = 50_000
)

// checkpointMempool grava o estado completo e recomeça o WAL (modo "disk").
func (n *Node) checkpointMempool() {
	if n.wal == nil {
		return
	}
	if err := n.wal.Checkpoint(n.Mempool.Snapshot); err != nil {
		n.event("mempool", "erro no checkpoint da mempool: %v", err)
	}
}

func (n *Node) Stop() {
	if n.stopSaver != nil {
		close(n.stopSaver)
	}
	if n.wal != nil {
		n.checkpointMempool()
		n.wal.Close()
		n.cfg.Logf("[mempool] checkpoint final: %d tx gravadas", n.Mempool.Len())
	}
	n.P2P.Stop()
	if n.store != nil {
		n.store.Close()
	}
}

func (n *Node) event(kind, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	n.cfg.Logf("[%s] %s", kind, msg)
	n.recordEvent(kind, msg)
}

func (n *Node) recordEvent(kind, msg string) {
	n.evMu.Lock()
	defer n.evMu.Unlock()
	n.evSeq++
	n.events = append(n.events, Event{n.evSeq, time.Now().UnixMilli(), kind, msg})
	if len(n.events) > 300 {
		n.events = n.events[len(n.events)-300:]
	}
}

func (n *Node) Events(since int64) []Event {
	n.evMu.Lock()
	defer n.evMu.Unlock()
	var out []Event
	for _, e := range n.events {
		if e.Seq > since {
			out = append(out, e)
		}
	}
	return out
}

// ---- p2p.Backend ----

func (n *Node) Tip() core.TipInfo                { return n.Chain.Tip() }
func (n *Node) GenesisHash() core.Hash           { return n.Chain.GenesisHash() }
func (n *Node) Locator() []core.Hash             { return n.Chain.Locator() }
func (n *Node) HasBlock(h core.Hash) bool        { return n.Chain.HasBlock(h) }
func (n *Node) GetBlock(h core.Hash) *core.Block { return n.Chain.GetBlock(h) }
func (n *Node) HasTx(h core.Hash) bool           { return n.Mempool.Has(h) }
func (n *Node) GetTx(h core.Hash) *core.Tx       { return n.Mempool.Get(h) }
func (n *Node) BlocksAfter(l []core.Hash, s core.Hash, max int) []core.Hash {
	return n.Chain.BlocksAfter(l, s, max)
}

// ProcessBlock: valida/insere o bloco e mantém a mempool coerente.
func (n *Node) ProcessBlock(b *core.Block, source string) (*core.ProcessResult, error) {
	res, err := n.Chain.ProcessBlock(b)
	if err != nil {
		return res, err
	}
	if res.TipChanged {
		n.Mempool.Update(res)
		// Tx de blocos desfeitos que voltaram à mempool precisam ser
		// reanunciadas (a outra partição pode nunca tê-las visto). Do bloco
		// mais antigo para o mais novo: pais são anunciados antes das filhas.
		returned, dropped := 0, 0
		for i := len(res.Disconnected) - 1; i >= 0; i-- {
			for _, tx := range res.Disconnected[i].Txs[1:] {
				if id := tx.ID(); n.Mempool.Has(id) {
					returned++
					n.P2P.AnnounceTx(id, nil)
				} else {
					dropped++
				}
			}
		}
		tip := n.Chain.Tip()
		if len(res.Disconnected) > 0 {
			n.event("reorg", "REORG! %d bloco(s) desconectado(s), %d conectado(s): o ramo de %s tem mais trabalho. Nova ponta %s (altura %d). Tx dos blocos desfeitos: %d voltaram à mempool, %d saíram (já confirmadas no novo ramo ou inválidas nele)",
				len(res.Disconnected), len(res.Connected), source, tip.Hash.Short(), tip.Height, returned, dropped)
		} else if len(res.Connected) == 1 || tip.Height%25 == 0 {
			n.event("block", "nova ponta %s altura %d (de %s, %d tx)", tip.Hash.Short(), tip.Height, source, len(b.Txs))
		}
	} else if res.Status == core.StatusSideChain {
		n.event("fork", "bloco %s de %s guardado num ramo lateral (menos trabalho)", res.Hash.Short(), source)
	} else if res.Status == core.StatusOrphan {
		n.event("orphan", "bloco órfão %s de %s: pai desconhecido, pedindo ancestrais", res.Hash.Short(), source)
	}
	return res, nil
}

// AcceptTx coloca a tx na mempool. Se ela "destravar" órfãs (filhas que
// chegaram antes dela), essas também são aceitas e anunciadas.
func (n *Node) AcceptTx(tx *core.Tx, source string) (core.Hash, error) {
	accepted, err := n.Mempool.Add(tx)
	if err != nil {
		return tx.ID(), err
	}
	for _, id := range accepted[1:] {
		n.P2P.AnnounceTx(id, nil)
	}
	return accepted[0], nil
}

// MissingParents: pais desconhecidos de uma tx órfã (a rede os pede ao peer).
func (n *Node) MissingParents(tx *core.Tx) []core.Hash { return n.Mempool.MissingParents(tx) }

// SubmitBlock é usado pelo minerador local (equivalente ao submitblock).
func (n *Node) SubmitBlock(b *core.Block) (*core.ProcessResult, error) {
	res, err := n.ProcessBlock(b, "minerador-local")
	if err == nil && res.Status == core.StatusNewTip {
		n.P2P.AnnounceBlock(res.Hash, nil)
	}
	return res, err
}

// SubmitTx é usado pela carteira (equivalente ao sendrawtransaction).
func (n *Node) SubmitTx(tx *core.Tx) (core.Hash, error) {
	id, err := n.AcceptTx(tx, "api")
	if err == nil {
		n.P2P.AnnounceTx(id, nil)
	}
	return id, err
}

func (n *Node) SetLabel(addr, name string) {
	n.labelMu.Lock()
	defer n.labelMu.Unlock()
	n.labels[addr] = name
}

func (n *Node) Labels() map[string]string {
	n.labelMu.Lock()
	defer n.labelMu.Unlock()
	out := make(map[string]string, len(n.labels))
	for k, v := range n.labels {
		out[k] = v
	}
	return out
}

func (n *Node) MempoolIDs() []core.Hash {
	var ids []core.Hash
	for _, e := range n.Mempool.Entries() {
		ids = append(ids, e.ID)
	}
	return ids
}
