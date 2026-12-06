// Comando txgen: gerador de carga. Gasta UTXOs maduras das carteiras de
// origem dividindo cada uma em várias saídas para carteiras aleatórias. Como
// a mempool só aceita tx que gastam saídas confirmadas, a divisão multiplica
// as UTXOs disponíveis a cada bloco e sustenta um volume alto de transações.
//
//	txgen -node http://n1:8080 -from bob,dave -to alice,bob,carol,dave,zoe -rate 20 -duration 2m
package main

import (
	"encoding/json"
	"flag"
	"log"
	"math/rand"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"minibtc/internal/client"
	"minibtc/internal/core"
	"minibtc/internal/node"
	"minibtc/internal/wallet"
)

type addrResp struct {
	Utxos []core.AddressUtxo `json:"utxos"`
}

func main() {
	nodeURL := flag.String("node", envOr("MINIBTC_NODE", "http://localhost:18081"), "URL da API do nó")
	from := flag.String("from", "bob,dave", "carteiras que gastam")
	to := flag.String("to", "alice,bob,carol,dave,zoe,yuri,xavi,wanda", "carteiras que recebem (criadas se não existirem)")
	rate := flag.Float64("rate", 20, "transações por segundo")
	duration := flag.Duration("duration", 2*time.Minute, "por quanto tempo gerar")
	outputs := flag.Int("outputs", 4, "saídas por transação (fan-out)")
	feeStr := flag.String("fee", "0.0001", "taxa por transação (nível baixo)")
	feeHighStr := flag.String("fee-high", "", "taxa do nível alto (vazio = um nível só)")
	highPct := flag.Float64("high-pct", 20, "porcentagem de tx que pagam a taxa alta")
	logPath := flag.String("log", "", "arquivo JSONL com cada tx enviada (para análise)")
	dir := flag.String("wallets", wallet.DefaultDir(), "diretório das carteiras")
	flag.Parse()
	log.SetFlags(log.Ltime)
	log.SetPrefix("[txgen] ")

	fee, err := wallet.ParseCoins(*feeStr)
	if err != nil {
		log.Fatal(err)
	}
	feeHigh := fee
	if *feeHighStr != "" {
		if feeHigh, err = wallet.ParseCoins(*feeHighStr); err != nil {
			log.Fatal(err)
		}
	}
	var out *json.Encoder
	if *logPath != "" {
		f, err := os.Create(*logPath)
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		out = json.NewEncoder(f)
	}
	var tipHeight atomic.Int64 // altura atual, para medir a espera em blocos
	go func() {
		for {
			var st node.Status
			if client.New(*nodeURL).Get("/api/status", &st) == nil {
				tipHeight.Store(st.Height)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}()
	store := wallet.Store{Dir: *dir}
	api := client.New(*nodeURL)
	load := func(names string) []*wallet.Wallet {
		var ws []*wallet.Wallet
		for _, n := range strings.Split(names, ",") {
			w, _, err := store.LoadOrCreate(strings.TrimSpace(n))
			if err != nil {
				log.Fatal(err)
			}
			api.Post("/api/label", map[string]string{"address": w.Address, "name": w.Name}, nil)
			ws = append(ws, w)
		}
		return ws
	}
	sources, dests := load(*from), load(*to)

	type candidate struct {
		w *wallet.Wallet
		u core.AddressUtxo
	}
	used := map[core.OutPoint]bool{}
	var queue []candidate
	var lastRefresh time.Time
	refresh := func() {
		queue = queue[:0]
		for _, w := range sources {
			var r addrResp
			if err := api.Get("/api/address/"+w.Address, &r); err != nil {
				continue
			}
			for _, u := range r.Utxos {
				if u.Mature && !used[u.OutPoint] && u.Value > feeHigh*2 {
					queue = append(queue, candidate{w, u})
				}
			}
		}
		rand.Shuffle(len(queue), func(i, j int) { queue[i], queue[j] = queue[j], queue[i] })
		lastRefresh = time.Now()
	}

	var sent, failed int
	deadline := time.Now().Add(*duration)
	tick := time.NewTicker(time.Duration(float64(time.Second) / *rate))
	report := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	log.Printf("gerando ~%.0f tx/s por %s em %s; origens %s", *rate, *duration, *nodeURL, *from)
	for time.Now().Before(deadline) {
		select {
		case <-report.C:
			var st node.Status
			api.Get("/api/status", &st)
			log.Printf("enviadas %d, rejeitadas %d | nó %s altura %d, mempool %d, UTXOs na fila %d", sent, failed, st.Name, st.Height, st.Mempool, len(queue))
			continue
		case <-tick.C:
		}
		if len(queue) == 0 {
			if time.Since(lastRefresh) > 2*time.Second {
				refresh()
			}
			continue
		}
		c := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		used[c.u.OutPoint] = true

		tier, txFee := "baixa", fee
		if *feeHighStr != "" && rand.Float64()*100 < *highPct {
			tier, txFee = "alta", feeHigh
		}
		k := *outputs
		spend := c.u.Value - txFee
		for k > 1 && spend/int64(k) < core.Coin/1000 { // saídas de no mínimo 0.001
			k--
		}
		outs := make([]core.TxOut, k)
		for i := range outs {
			outs[i] = core.TxOut{Value: spend / int64(k), Address: dests[rand.Intn(len(dests))].Address}
		}
		outs[k-1].Value += spend % int64(k)
		tx, err := wallet.BuildCustomTx(c.w, []core.AddressUtxo{c.u}, outs)
		if err == nil {
			err = api.Post("/api/tx", tx, nil)
		}
		if err != nil {
			failed++
			if failed%50 == 1 {
				log.Printf("rejeitada: %v", err)
			}
			continue
		}
		sent++
		if out != nil {
			out.Encode(map[string]any{"txid": tx.ID(), "tier": tier, "fee": txFee, "size": tx.Size(),
				"feeRate": float64(txFee) / float64(tx.Size()), "sentMs": time.Now().UnixMilli(), "sentHeight": tipHeight.Load()})
		}
	}
	log.Printf("fim: %d transações enviadas, %d rejeitadas", sent, failed)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
