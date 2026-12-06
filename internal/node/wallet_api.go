package node

import (
	"errors"
	"net/http"
	"strconv"

	"minibtc/internal/core"
)

// WalletUtxo is a UTXO plus what a wallet needs to decide whether it can spend it.
type WalletUtxo struct {
	core.AddressUtxo
	Confirmations  int64 `json:"confirmations"`
	SpentInMempool bool  `json:"spentInMempool"` // a pending tx already spends it
}

// WalletInfo is the wallet-facing (GUI) view of an address: UTXOs with
// confirmations, pending txs in the mempool, and recent history.
type WalletInfo struct {
	Address          string             `json:"address"`
	TipHeight        int64              `json:"tipHeight"`
	TipTime          int64              `json:"tipTime"`
	TargetSpacing    int64              `json:"targetSpacing"`    // seconds
	CoinbaseMaturity int64              `json:"coinbaseMaturity"` // blocks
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
		writeErr(w, 400, errors.New("invalid address"))
		return
	}
	blocks, _ := strconv.ParseInt(r.URL.Query().Get("blocks"), 10, 64)
	if blocks <= 0 || blocks > 5000 {
		blocks = 500
	}
	writeJSON(w, 200, n.WalletInfo(addr, blocks))
}

// BlockSummary: a block summary for listings (explorer / analyses).
type BlockSummary struct {
	Height     int64     `json:"height"`
	Hash       core.Hash `json:"hash"`
	Time       int64     `json:"time"`
	Interval   int64     `json:"interval"` // seconds since the previous block
	Txs        int       `json:"txs"`
	Fees       int64     `json:"fees"`
	Reward     int64     `json:"reward"` // subsidy + fees paid in the coinbase
	Miner      string    `json:"miner"`
	MinFeeRate float64   `json:"minFeeRate"` // sat/byte of the cheapest included tx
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

// txHandler: where is a transaction? Mempool (with waiting time) or a block.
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
		writeErr(w, 404, errors.New("unknown transaction (neither in the mempool nor in the active chain)"))
		return
	}
	fees, _ := n.Chain.BlockFees(n.Chain.GetBlock(loc.BlockHash))
	writeJSON(w, 200, map[string]any{"txid": id, "status": "confirmed", "tx": tx, "fee": fees[loc.Index], "size": tx.Size(),
		"feeRate": float64(fees[loc.Index]) / float64(tx.Size()), "location": loc})
}
