package node

import (
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"math/big"
	"net/http"
	"strconv"
	"time"

	"minibtc/internal/core"
)

//go:embed ui
var uiFS embed.FS

// Template é o "getblocktemplate": tudo que o minerador precisa para montar
// um bloco. O minerador escolhe as tx, monta a coinbase e o merkle root.
type Template struct {
	Height   int64        `json:"height"`
	PrevHash core.Hash    `json:"prevHash"`
	Bits     uint32       `json:"bits"`
	Target   string       `json:"target"`
	MinTime  int64        `json:"minTime"`
	CurTime  int64        `json:"curTime"`
	Subsidy  int64        `json:"subsidy"`
	MaxTxs   int          `json:"maxTxs"`
	Txs      []TemplateTx `json:"txs"`
}

type TemplateTx struct {
	Tx   *core.Tx  `json:"tx"`
	ID   core.Hash `json:"id"`
	Fee  int64     `json:"fee"`
	Size int       `json:"size"`
}

type Status struct {
	Name        string    `json:"name"`
	NodeID      string    `json:"nodeId"`
	Network     string    `json:"network"`
	Genesis     core.Hash `json:"genesis"`
	Height      int64     `json:"height"`
	Tip         core.Hash `json:"tip"`
	TipTime     int64     `json:"tipTime"`
	Work        string    `json:"work"`
	Bits        string    `json:"bits"`
	Difficulty  float64   `json:"difficulty"`
	NetHashrate float64   `json:"netHashrate"` // hashes/s estimados
	Peers       int       `json:"peers"`
	KnownAddrs  int       `json:"knownAddrs"`
	Mempool     int       `json:"mempool"`
	Blocks      int       `json:"blocks"` // todos os ramos
	Orphans     int       `json:"orphans"`
	Utxos       int       `json:"utxos"`
	Uptime      int64     `json:"uptime"`
	// Alertas de possível partição (ver partition.go).
	Warnings           []Warning `json:"warnings"`
	PartitionSuspected bool      `json:"partitionSuspected"`
}

func (n *Node) Status() Status {
	tip := n.Chain.Tip()
	blocks, orphans, utxos := n.Chain.Stats()
	st := Status{
		Name: n.cfg.Name, NodeID: n.P2P.NodeID(), Network: n.cfg.Params.NetworkID, Genesis: n.Chain.GenesisHash(),
		Height: tip.Height, Tip: tip.Hash, TipTime: tip.Timestamp, Work: tip.Work.String(),
		Bits: strconv.FormatUint(uint64(tip.Bits), 16), Difficulty: core.Difficulty(tip.Bits, n.cfg.Params),
		NetHashrate: n.netHashrate(20), Peers: len(n.P2P.Peers()), KnownAddrs: n.P2P.Book().Len(),
		Mempool: n.Mempool.Len(), Blocks: blocks, Orphans: orphans, Utxos: utxos,
		Uptime: int64(time.Since(n.started).Seconds()),
	}
	st.Warnings = n.Warnings()
	st.PartitionSuspected = len(st.Warnings) > 0
	return st
}

// netHashrate: trabalho dos últimos k blocos / tempo que levaram.
func (n *Node) netHashrate(k int64) float64 {
	tip := n.Chain.Tip()
	if tip.Height < 2 {
		return 0
	}
	from := max(tip.Height-k, 1)
	first := n.Chain.BlockAtHeight(from)
	if first == nil {
		return 0
	}
	work := new(big.Int)
	for h := from + 1; h <= tip.Height; h++ {
		if b := n.Chain.BlockAtHeight(h); b != nil {
			work.Add(work, core.CalcWork(b.Header.Bits))
		}
	}
	dt := tip.Timestamp - first.Header.Timestamp
	if dt <= 0 {
		return 0
	}
	f, _ := new(big.Float).Quo(new(big.Float).SetInt(work), big.NewFloat(float64(dt))).Float64()
	return f
}

func (n *Node) BuildTemplate() Template {
	next := n.Chain.NextBlock()
	t := Template{
		Height: next.Height, PrevHash: next.PrevHash, Bits: next.Bits,
		Target:  hex.EncodeToString(func() []byte { b := core.TargetBytes(next.Bits); return b[:] }()),
		MinTime: next.MinTime, CurTime: max(time.Now().Unix(), next.MinTime),
		Subsidy: n.cfg.Params.BlockSubsidy(next.Height), MaxTxs: n.cfg.Params.MaxBlockTxs,
	}
	for _, e := range n.Mempool.Entries() {
		t.Txs = append(t.Txs, TemplateTx{e.Tx, e.ID, e.Fee, e.Size})
	}
	return t
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func cors(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (n *Node) Handler() http.Handler {
	mux := http.NewServeMux()
	ui, _ := fs.Sub(uiFS, "ui")
	mux.Handle("GET /", http.FileServerFS(ui))

	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, n.Status())
	})
	mux.HandleFunc("GET /api/template", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, n.BuildTemplate())
	})
	mux.HandleFunc("POST /api/block", func(w http.ResponseWriter, r *http.Request) {
		var b core.Block
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&b); err != nil {
			writeErr(w, 400, err)
			return
		}
		if len(b.Txs) == 0 {
			writeErr(w, 400, errors.New("bloco sem transações"))
			return
		}
		res, err := n.SubmitBlock(&b)
		if err != nil {
			writeErr(w, 422, err)
			return
		}
		writeJSON(w, 200, map[string]any{"hash": res.Hash, "status": res.Status})
	})
	mux.HandleFunc("POST /api/tx", func(w http.ResponseWriter, r *http.Request) {
		var tx core.Tx
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&tx); err != nil {
			writeErr(w, 400, err)
			return
		}
		id, err := n.SubmitTx(&tx)
		if err != nil {
			writeErr(w, 422, err)
			return
		}
		writeJSON(w, 200, map[string]any{"txid": id})
	})
	mux.HandleFunc("GET /api/tree", func(w http.ResponseWriter, r *http.Request) {
		depth, _ := strconv.ParseInt(r.URL.Query().Get("depth"), 10, 64)
		if depth <= 0 {
			depth = 40
		}
		tip := n.Chain.Tip()
		writeJSON(w, 200, n.Chain.Tree(tip.Height-depth))
	})
	mux.HandleFunc("GET /api/block/{hash}", func(w http.ResponseWriter, r *http.Request) {
		h, err := core.HashFromHex(r.PathValue("hash"))
		if err != nil {
			writeErr(w, 400, err)
			return
		}
		b := n.Chain.GetBlock(h)
		if b == nil {
			writeErr(w, 404, errors.New("bloco não encontrado"))
			return
		}
		active, height := n.Chain.IsActiveBlock(h)
		txids := make([]core.Hash, len(b.Txs))
		inputAddrs := make([][]string, len(b.Txs)) // quem gastou cada entrada
		for i, tx := range b.Txs {
			txids[i] = tx.ID()
			for _, in := range tx.Inputs {
				addr := ""
				if !tx.IsCoinbase() {
					addr = core.AddressFromPubKey(in.PubKey)
				}
				inputAddrs[i] = append(inputAddrs[i], addr)
			}
		}
		fees, totalFees := n.Chain.BlockFees(b)
		sizes := make([]int, len(b.Txs))
		for i, tx := range b.Txs {
			sizes[i] = tx.Size()
		}
		writeJSON(w, 200, map[string]any{"hash": h, "height": height, "active": active, "block": b, "txids": txids,
			"inputAddrs": inputAddrs, "fees": fees, "totalFees": totalFees, "sizes": sizes})
	})
	mux.HandleFunc("GET /api/block-at/{height}", func(w http.ResponseWriter, r *http.Request) {
		height, _ := strconv.ParseInt(r.PathValue("height"), 10, 64)
		b := n.Chain.BlockAtHeight(height)
		if b == nil {
			writeErr(w, 404, errors.New("altura fora da cadeia ativa"))
			return
		}
		writeJSON(w, 200, map[string]any{"hash": b.Hash(), "height": height, "block": b})
	})
	mux.HandleFunc("GET /api/peers", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"nodeId": n.P2P.NodeID(), "peers": n.P2P.PeerInfos(), "addrBook": n.P2P.Book().All()})
	})
	mux.HandleFunc("POST /api/addnode", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Addr string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Addr == "" {
			writeErr(w, 400, errors.New(`envie {"addr":"host:porta"}`))
			return
		}
		n.P2P.AddNode(req.Addr)
		writeJSON(w, 200, map[string]string{"ok": req.Addr})
	})
	mux.HandleFunc("GET /api/mempool", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, n.Mempool.Entries())
	})
	mux.HandleFunc("GET /api/address/{addr}", func(w http.ResponseWriter, r *http.Request) {
		addr := r.PathValue("addr")
		if !core.ValidAddress(addr) {
			writeErr(w, 400, errors.New("endereço inválido"))
			return
		}
		utxos := n.Chain.UtxosFor(addr)
		var total, spendable int64
		for _, u := range utxos {
			total += u.Value
			if u.Mature {
				spendable += u.Value
			}
		}
		writeJSON(w, 200, map[string]any{"address": addr, "balance": total, "spendable": spendable, "utxos": utxos})
	})
	mux.HandleFunc("GET /api/address/{addr}/wallet", n.walletHandler)
	mux.HandleFunc("GET /api/tx/{txid}", n.txHandler)
	mux.HandleFunc("GET /api/blocks", n.blocksHandler)
	mux.HandleFunc("GET /api/balances", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"balances": n.Chain.Balances(), "labels": n.Labels()})
	})
	mux.HandleFunc("POST /api/label", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Address, Name string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !core.ValidAddress(req.Address) || len(req.Name) > 32 {
			writeErr(w, 400, errors.New(`envie {"address":"...","name":"..."}`))
			return
		}
		n.SetLabel(req.Address, req.Name)
		writeJSON(w, 200, map[string]string{"ok": req.Name})
	})
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		writeJSON(w, 200, n.Events(since))
	})
	return cors(mux)
}

// UI expõe os arquivos do explorador (usado também pelo monitor).
func UI() fs.FS {
	sub, _ := fs.Sub(uiFS, "ui")
	return sub
}
