// Command walletd: a wallet with a graphical interface (in the spirit of MetaMask).
//
// The keys live HERE (in the wallets directory, the same one the CLI uses); the
// node only receives already-signed transactions. Each account's state is pushed
// to the browser in real time via Server-Sent Events.
//
//	walletd -node http://localhost:18081 -listen 127.0.0.1:18090
package main

import (
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"minibtc/internal/client"
	"minibtc/internal/core"
	"minibtc/internal/node"
	"minibtc/internal/wallet"
)

//go:embed ui
var uiFS embed.FS

type server struct {
	spent *spentMemory
	store wallet.Store
	api   *client.Client
	mu    sync.RWMutex
	confs int64 // confirmations required for "available"
}

func main() {
	listen := flag.String("listen", "127.0.0.1:18090", "UI listen address")
	nodeURL := flag.String("node", envOr("MINIBTC_NODE", "http://localhost:18081"), "node API URL")
	dir := flag.String("wallets", wallet.DefaultDir(), "wallets directory")
	confs := flag.Int64("confirmations", 6, "confirmations before a balance counts as available")
	flag.Parse()
	log.SetFlags(log.Ltime)
	log.SetPrefix("[walletd] ")

	s := &server{store: wallet.Store{Dir: *dir}, api: client.New(*nodeURL), confs: *confs, spent: newSpentMemory(*dir)}
	mux := http.NewServeMux()
	ui, _ := fs.Sub(uiFS, "ui")
	mux.Handle("GET /", http.FileServerFS(ui))
	mux.HandleFunc("GET /api/accounts", s.listAccounts)
	mux.HandleFunc("POST /api/accounts", s.createAccount)
	mux.HandleFunc("POST /api/accounts/import", s.importAccount)
	mux.HandleFunc("POST /api/accounts/{name}/reveal", s.reveal)
	mux.HandleFunc("DELETE /api/accounts/{name}", s.removeAccount)
	mux.HandleFunc("GET /api/stream", s.stream)
	mux.HandleFunc("POST /api/send", s.send)
	mux.HandleFunc("POST /api/settings", s.settings)
	mux.HandleFunc("POST /api/abandon", s.abandon)
	log.Printf("wallet at http://%s  (node: %s, wallets: %s)", *listen, *nodeURL, *dir)
	log.Fatal(http.ListenAndServe(*listen, mux))
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	writeJSON(w, 400, map[string]string{"error": err.Error()})
}

// ---------------- accounts ----------------

type account struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

func (s *server) accounts() []account {
	ws, _ := s.store.List()
	out := []account{}
	for _, w := range ws {
		out = append(out, account{w.Name, w.Address})
	}
	return out
}

func (s *server) listAccounts(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.accounts())
}

func (s *server) createAccount(w http.ResponseWriter, r *http.Request) {
	var req struct{ Name string }
	json.NewDecoder(r.Body).Decode(&req)
	acc, err := s.store.Create(req.Name)
	if err != nil {
		fail(w, err)
		return
	}
	s.api.Post("/api/label", map[string]string{"address": acc.Address, "name": acc.Name}, nil)
	writeJSON(w, 200, account{acc.Name, acc.Address})
}

func (s *server) importAccount(w http.ResponseWriter, r *http.Request) {
	var req struct{ Name, Seed string }
	json.NewDecoder(r.Body).Decode(&req)
	acc, err := s.store.Import(req.Name, req.Seed)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, account{acc.Name, acc.Address})
}

func (s *server) reveal(w http.ResponseWriter, r *http.Request) {
	acc, err := s.store.Load(r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]string{"seed": acc.Seed, "pubkey": acc.PubKey})
}

func (s *server) removeAccount(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Remove(r.PathValue("name")); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]string{"ok": "archived in .removed"})
}

func (s *server) settings(w http.ResponseWriter, r *http.Request) {
	var req struct{ Confirmations int64 }
	json.NewDecoder(r.Body).Decode(&req)
	if req.Confirmations < 1 || req.Confirmations > 100 {
		fail(w, errors.New("confirmations must be between 1 and 100"))
		return
	}
	s.mu.Lock()
	s.confs = req.Confirmations
	s.mu.Unlock()
	writeJSON(w, 200, map[string]int64{"confirmations": req.Confirmations})
}

// ---------------- account state ----------------

// Balances splits the balance by the "degree of certainty" of each coin.
type Balances struct {
	Available  int64 `json:"available"`  // confirmed with >= N confirmations: spendable
	Confirming int64 `json:"confirming"` // confirmed with < N: may vanish in a reorg
	Immature   int64 `json:"immature"`   // mining reward before maturity
	Locked     int64 `json:"locked"`     // already being spent by a pending tx
	Reserved   int64 `json:"reserved"`   // reserved by this wallet's spent-coin memory
	PendingIn  int64 `json:"pendingIn"`  // incoming via the mempool (includes change)
	PendingOut int64 `json:"pendingOut"` // outgoing via the mempool
	Total      int64 `json:"total"`      // confirmed + net pending
}

type Activity struct {
	TxID          string  `json:"txid"`
	Status        string  `json:"status"` // pending | confirming | confirmed
	Confirmations int64   `json:"confirmations"`
	Net           int64   `json:"net"`
	Fee           int64   `json:"fee,omitempty"`
	Coinbase      bool    `json:"coinbase"`
	Counterparty  string  `json:"counterparty"`
	Time          int64   `json:"time"`
	Height        int64   `json:"height,omitempty"`
	ReversalRisk  float64 `json:"reversalRisk"` // §11 with a 10% attacker
}

type State struct {
	Warnings     []node.Warning    `json:"warnings"`
	BaseRequired int64             `json:"baseRequired"`
	Reservations []resView         `json:"reservations"`
	Account      account           `json:"account"`
	Accounts     []account         `json:"accounts"`
	Required     int64             `json:"required"`
	Node         *node.Status      `json:"node"`
	NodeError    string            `json:"nodeError,omitempty"`
	Balances     Balances          `json:"balances"`
	Activity     []Activity        `json:"activity"`
	Utxos        []node.WalletUtxo `json:"utxos"`
	Maturity     int64             `json:"maturity"`
	Spacing      int64             `json:"spacing"`
	Labels       map[string]string `json:"labels"`
}

// attackerSuccess: the whitepaper's §11 formula (probability that an
// attacker with fraction q of the computing power reverses z confirmations).
func attackerSuccess(q float64, z int64) float64 {
	p := 1 - q
	lambda := float64(z) * (q / p)
	sum := 1.0
	for k := int64(0); k <= z; k++ {
		poisson := math.Exp(-lambda)
		for i := int64(1); i <= k; i++ {
			poisson *= lambda / float64(i)
		}
		sum -= poisson * (1 - math.Pow(q/p, float64(z-k)))
	}
	return math.Max(0, sum)
}

type resView struct {
	Outpoint string `json:"outpoint"`
	TxID     string `json:"txid"`
	Value    int64  `json:"value"`
	Time     int64  `json:"time"`
}

func outpointKey(op core.OutPoint) string { return fmt.Sprintf("%s:%d", op.TxID, op.Index) }

func (s *server) state(name string) State {
	s.mu.RLock()
	need := s.confs
	s.mu.RUnlock()
	st := State{Accounts: s.accounts(), Required: need, BaseRequired: need, Activity: []Activity{}, Utxos: []node.WalletUtxo{},
		Labels: map[string]string{}, Warnings: []node.Warning{}, Reservations: []resView{}}
	for _, a := range st.Accounts {
		st.Labels[a.Address] = a.Name
	}
	acc, err := s.store.Load(name)
	if err != nil {
		if len(st.Accounts) == 0 {
			return st
		}
		acc, _ = s.store.Load(st.Accounts[0].Name)
	}
	st.Account = account{acc.Name, acc.Address}

	var ns node.Status
	if err := s.api.Get("/api/status", &ns); err != nil {
		st.NodeError = err.Error()
		return st
	}
	st.Node = &ns
	// (b) when a partition is suspected, require 3x more confirmations.
	if ns.PartitionSuspected {
		st.Warnings = ns.Warnings
		need *= 3
		st.Required = need
	}
	var info node.WalletInfo
	if err := s.api.Get("/api/address/"+acc.Address+"/wallet", &info); err != nil {
		st.NodeError = "the node did not provide the account data: " + err.Error()
		if strings.Contains(err.Error(), "404") {
			st.NodeError = "node " + ns.Name + " runs an old version without /api/address/{addr}/wallet: connect the wallet to an up-to-date node"
		}
		return st
	}
	var nodeLabels struct{ Labels map[string]string }
	if s.api.Get("/api/balances", &nodeLabels) == nil {
		for a, l := range nodeLabels.Labels {
			if _, mine := st.Labels[a]; !mine {
				st.Labels[a] = l
			}
		}
	}
	st.Maturity, st.Spacing, st.Utxos = info.CoinbaseMaturity, info.TargetSpacing, info.Utxos

	b := &st.Balances
	reserved := s.spent.All()
	for _, u := range info.Utxos {
		res, isReserved := reserved[outpointKey(u.OutPoint)]
		isReserved = isReserved && res.Account == acc.Name
		if isReserved {
			st.Reservations = append(st.Reservations, resView{outpointKey(u.OutPoint), res.TxID, u.Value, res.Time})
		}
		switch {
		case u.SpentInMempool:
			b.Locked += u.Value
		case isReserved:
			// the node says it is free, but THIS wallet already spent it: never reuse
			b.Reserved += u.Value
		case !u.Mature:
			b.Immature += u.Value
		case u.Confirmations >= need:
			b.Available += u.Value
		default:
			b.Confirming += u.Value
		}
	}
	for _, p := range info.Pending {
		b.PendingIn += p.Received
		b.PendingOut += p.Sent
		st.Activity = append(st.Activity, Activity{TxID: p.TxID.String(), Status: "pending", Net: p.Received - p.Sent,
			Fee: feeIfSender(p.Sent, p.Fee), Counterparty: p.Counterparty, Time: p.Added.Unix(), ReversalRisk: 1})
	}
	b.Total = b.Available + b.Confirming + b.Immature + b.Locked + b.Reserved + b.PendingIn - b.PendingOut
	for _, h := range info.History {
		status := "confirmed"
		if h.Confirmations < need {
			status = "confirming"
		}
		st.Activity = append(st.Activity, Activity{TxID: h.TxID.String(), Status: status, Confirmations: h.Confirmations,
			Net: h.Received - h.Sent, Coinbase: h.Coinbase, Counterparty: h.Counterparty, Time: h.Time, Height: h.Height,
			ReversalRisk: attackerSuccess(0.10, h.Confirmations)})
	}
	sort.SliceStable(st.Activity, func(i, j int) bool { return st.Activity[i].Time > st.Activity[j].Time })
	if len(st.Activity) > 200 {
		st.Activity = st.Activity[:200]
	}
	return st
}

func feeIfSender(sent, fee int64) int64 {
	if sent > 0 {
		return fee
	}
	return 0
}

// stream: Server-Sent Events with the account state every second.
func (s *server) stream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	name := r.URL.Query().Get("account")
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		data, _ := json.Marshal(s.state(name))
		fmt.Fprintf(w, "data: %s\n\n", data)
		flusher.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
		}
	}
}

// ---------------- send ----------------

func (s *server) send(w http.ResponseWriter, r *http.Request) {
	var req struct{ From, To, Amount, Fee string }
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, err)
		return
	}
	acc, err := s.store.Load(req.From)
	if err != nil {
		fail(w, err)
		return
	}
	to, err := s.store.ResolveAddress(req.To)
	if err != nil {
		fail(w, err)
		return
	}
	amount, err := wallet.ParseCoins(req.Amount)
	if err != nil {
		fail(w, err)
		return
	}
	fee, err := wallet.ParseCoins(req.Fee)
	if err != nil {
		fail(w, err)
		return
	}
	var info node.WalletInfo
	if err := s.api.Get("/api/address/"+acc.Address+"/wallet", &info); err != nil {
		fail(w, err)
		return
	}
	// Only spend the AVAILABLE balance: mature, with >= N confirmations and not
	// already being spent by another pending tx (otherwise it would be a double spend).
	s.mu.RLock()
	need := s.confs
	s.mu.RUnlock()
	var ns node.Status
	if s.api.Get("/api/status", &ns) == nil && ns.PartitionSuspected {
		need *= 3 // (b) partition suspected: only spend well-confirmed coins
	}
	reserved := s.spent.All()
	var usable []core.AddressUtxo
	var reservedValue int64
	var reservedBy string
	for _, u := range info.Utxos {
		if u.SpentInMempool {
			continue // already being spent by a pending tx (the node itself knows)
		}
		if res, ok := reserved[outpointKey(u.OutPoint)]; ok && res.Account == acc.Name {
			reservedValue += u.Value
			reservedBy = res.TxID
			continue // (c) this wallet already spent this coin: never reuse
		}
		if u.Mature && u.Confirmations >= need {
			usable = append(usable, u.AddressUtxo)
		}
	}
	tx, err := wallet.BuildTx(acc, usable, to, amount, fee)
	if err != nil {
		if reservedValue > 0 {
			err = fmt.Errorf("%v. There are %s in coins that THIS wallet already spent (tx %s…) and that the node still sees as free: the node did not see the previous send (partition?). To avoid a double spend they stay reserved; use \"abandon\" only if you are sure the previous send will never confirm",
				err, wallet.FormatCoins(reservedValue), reservedBy[:12])
		}
		fail(w, err)
		return
	}
	var res struct{ Txid core.Hash }
	if err := s.api.Post("/api/tx", tx, &res); err != nil {
		fail(w, err)
		return
	}
	var ops []string
	for _, in := range tx.Inputs {
		ops = append(ops, outpointKey(in.Prev))
	}
	s.spent.Reserve(acc.Name, res.Txid.String(), ops)
	writeJSON(w, 200, map[string]string{"txid": res.Txid.String()})
}

func (s *server) abandon(w http.ResponseWriter, r *http.Request) {
	var req struct{ TxID string }
	json.NewDecoder(r.Body).Decode(&req)
	writeJSON(w, 200, map[string]int{"released": s.spent.Abandon(req.TxID)})
}
