package node

import (
	"errors"
	"net/http"
	"strconv"

	"minibtc/internal/core"
)

// WalletUtxo é uma UTXO com o que uma carteira precisa para decidir se pode gastá-la.
type WalletUtxo struct {
	core.AddressUtxo
	Confirmations  int64 `json:"confirmations"`
	SpentInMempool bool  `json:"spentInMempool"` // já há uma tx pendente gastando
}

// WalletInfo é a visão de um endereço para carteiras (GUI): UTXOs com
// confirmações, tx pendentes na mempool e histórico recente.
type WalletInfo struct {
	Address          string             `json:"address"`
	TipHeight        int64              `json:"tipHeight"`
	TipTime          int64              `json:"tipTime"`
	TargetSpacing    int64              `json:"targetSpacing"`    // segundos
	CoinbaseMaturity int64              `json:"coinbaseMaturity"` // blocos
	Utxos            []WalletUtxo       `json:"utxos"`
	Pending          []core.PendingItem `json:"pending"`
	History          []core.HistoryItem `json:"history"`
}

func (n *Node) WalletInfo(addr string, historyBlocks int64) WalletInfo {
	tip := n.Chain.Tip()
	p := n.cfg.Params
	info := WalletInfo{
		Address: addr, TipHeight: tip.Height, TipTime: tip.Timestamp,
		TargetSpacing: int64(p.TargetSpacing.Seconds()), CoinbaseMaturity: p.CoinbaseMaturity,
		Utxos: []WalletUtxo{}, Pending: n.Mempool.PendingFor(addr), History: n.Chain.HistoryFor(addr, historyBlocks),
	}
	for _, u := range n.Chain.UtxosFor(addr) {
		info.Utxos = append(info.Utxos, WalletUtxo{u, tip.Height - u.Height + 1, n.Mempool.SpentInMempool(u.OutPoint)})
	}
	if info.Pending == nil {
		info.Pending = []core.PendingItem{}
	}
	if info.History == nil {
		info.History = []core.HistoryItem{}
	}
	return info
}

func (n *Node) walletHandler(w http.ResponseWriter, r *http.Request) {
	addr := r.PathValue("addr")
	if !core.ValidAddress(addr) {
		writeErr(w, 400, errors.New("endereço inválido"))
		return
	}
	blocks, _ := strconv.ParseInt(r.URL.Query().Get("blocks"), 10, 64)
	if blocks <= 0 || blocks > 5000 {
		blocks = 500
	}
	writeJSON(w, 200, n.WalletInfo(addr, blocks))
}

// BlockSummary: resumo de um bloco para listagens (explorador / análises).
type BlockSummary struct {
	Height     int64     `json:"height"`
	Hash       core.Hash `json:"hash"`
	Time       int64     `json:"time"`
	Interval   int64     `json:"interval"` // segundos desde o bloco anterior
	Txs        int       `json:"txs"`
	Fees       int64     `json:"fees"`
	Reward     int64     `json:"reward"` // subsídio + taxas pagos na coinbase
	Miner      string    `json:"miner"`
	MinFeeRate float64   `json:"minFeeRate"` // sat/byte da tx mais barata incluída
	MaxFeeRate float64   `json:"maxFeeRate"`
	Size       int       `json:"size"`
}

func (n *Node) summarize(height int64) *BlockSummary {
	b := n.Chain.BlockAtHeight(height)
	if b == nil {
		return nil
	}
	s := &BlockSummary{Height: height, Hash: b.Hash(), Time: b.Header.Timestamp, Txs: len(b.Txs)}
	if prev := n.Chain.BlockAtHeight(height - 1); prev != nil {
		s.Interval = b.Header.Timestamp - prev.Header.Timestamp
	}
	for _, o := range b.Txs[0].Outputs {
		s.Reward += o.Value
		if s.Miner == "" {
			s.Miner = o.Address
		}
	}
	fees, total := n.Chain.BlockFees(b)
	s.Fees = total
	for i, tx := range b.Txs {
		size := tx.Size()
		s.Size += size
		if i == 0 || fees[i] < 0 {
			continue
		}
		r := float64(fees[i]) / float64(size)
		if s.MinFeeRate == 0 || r < s.MinFeeRate {
			s.MinFeeRate = r
		}
		if r > s.MaxFeeRate {
			s.MaxFeeRate = r
		}
	}
	return s
}

func (n *Node) blocksHandler(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.ParseInt(r.URL.Query().Get("limit"), 10, 64)
	if limit <= 0 || limit > 500 {
		limit = 20
	}
	tip := n.Chain.Tip().Height
	if v, err := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64); err == nil && v <= tip {
		tip = v
	}
	out := []*BlockSummary{}
	for h := tip; h >= 0 && h > tip-limit; h-- {
		if s := n.summarize(h); s != nil {
			out = append(out, s)
		}
	}
	writeJSON(w, 200, out)
}

// txHandler: onde está uma transação? Mempool (com tempo de espera) ou bloco.
func (n *Node) txHandler(w http.ResponseWriter, r *http.Request) {
	id, err := core.HashFromHex(r.PathValue("txid"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	for _, e := range n.Mempool.Entries() {
		if e.ID == id {
			writeJSON(w, 200, map[string]any{"txid": id, "status": "mempool", "tx": e.Tx, "fee": e.Fee, "size": e.Size,
				"feeRate": float64(e.Fee) / float64(e.Size), "added": e.Added.Unix(), "depth": e.Depth})
			return
		}
	}
	tx, loc := n.Chain.LocateTx(id)
	if tx == nil {
		writeErr(w, 404, errors.New("transação desconhecida (nem na mempool, nem na cadeia ativa)"))
		return
	}
	fees, _ := n.Chain.BlockFees(n.Chain.GetBlock(loc.BlockHash))
	writeJSON(w, 200, map[string]any{"txid": id, "status": "confirmed", "tx": tx, "fee": fees[loc.Index], "size": tx.Size(),
		"feeRate": float64(fees[loc.Index]) / float64(tx.Size()), "location": loc})
}
