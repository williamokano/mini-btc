// Comando wallet: cria carteiras (pares de chaves Ed25519), consulta saldos e
// envia moedas. Exemplo:
//
//	wallet new alice
//	wallet list -node http://localhost:8081
//	wallet send -from miner -to alice -amount 12.5 -fee 0.001
package main

import (
	"flag"
	"fmt"
	"os"
	"text/tabwriter"

	"minibtc/internal/client"
	"minibtc/internal/core"
	"minibtc/internal/wallet"
)

func usage() {
	fmt.Fprint(os.Stderr, `uso: wallet <comando> [opções]

comandos:
  new <nome> [<nome>...]      cria carteira(s) (par de chaves Ed25519)
  list                        lista carteiras locais (e saldos, se o nó responder)
  show <nome> [-private]      mostra endereço/chave pública (e a privada com -private)
  balance <nome|endereço>     saldo e UTXOs segundo o nó
  send -from A -to B -amount X [-fee F]   envia moedas
  label <nome>                registra o nome da carteira no explorador do nó

opções globais (após o comando): -dir <diretório> -node <url>
variáveis: MINIBTC_WALLETS (diretório), MINIBTC_NODE (url do nó)
`)
	os.Exit(2)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	dir := fs.String("dir", wallet.DefaultDir(), "diretório das carteiras")
	nodeURL := fs.String("node", envOr("MINIBTC_NODE", "http://localhost:18081"), "URL da API do nó")
	from := fs.String("from", "", "carteira de origem")
	to := fs.String("to", "", "carteira ou endereço de destino")
	amount := fs.String("amount", "", "valor em moedas (ex.: 1.5)")
	fee := fs.String("fee", "0.0001", "taxa para o minerador")
	private := fs.Bool("private", false, "mostra a chave privada")
	// permite flags antes ou depois dos argumentos posicionais
	var pos []string
	args := os.Args[2:]
	for len(args) > 0 {
		fs.Parse(args)
		args = fs.Args()
		if len(args) > 0 {
			pos = append(pos, args[0])
			args = args[1:]
		}
	}
	store := wallet.Store{Dir: *dir}
	api := client.New(*nodeURL)

	switch cmd {
	case "new":
		if len(pos) == 0 {
			usage()
		}
		for _, name := range pos {
			w, err := store.Create(name)
			check(err)
			fmt.Printf("carteira %-10s endereço %s\n", w.Name, w.Address)
			api.Post("/api/label", map[string]string{"address": w.Address, "name": w.Name}, nil)
		}
		fmt.Printf("chaves salvas em %s (a seed é a chave privada: não compartilhe)\n", store.Dir)

	case "list":
		ws, err := store.List()
		check(err)
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NOME\tENDEREÇO\tSALDO\tGASTÁVEL")
		for _, w := range ws {
			bal, sp := "?", "?"
			var r addrResp
			if api.Get("/api/address/"+w.Address, &r) == nil {
				bal, sp = wallet.FormatCoins(r.Balance), wallet.FormatCoins(r.Spendable)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", w.Name, w.Address, bal, sp)
		}
		tw.Flush()

	case "show":
		if len(pos) != 1 {
			usage()
		}
		w, err := store.Load(pos[0])
		check(err)
		fmt.Printf("nome:     %s\nendereço: %s\npubkey:   %s\n", w.Name, w.Address, w.PubKey)
		if *private {
			fmt.Printf("seed:     %s\n", w.Seed)
		}

	case "label":
		if len(pos) != 1 {
			usage()
		}
		w, err := store.Load(pos[0])
		check(err)
		check(api.Post("/api/label", map[string]string{"address": w.Address, "name": w.Name}, nil))
		fmt.Println("ok")

	case "balance":
		if len(pos) != 1 {
			usage()
		}
		addr, err := store.ResolveAddress(pos[0])
		check(err)
		var r addrResp
		check(api.Get("/api/address/"+addr, &r))
		fmt.Printf("endereço %s\nsaldo    %s (gastável %s)\n", addr, wallet.FormatCoins(r.Balance), wallet.FormatCoins(r.Spendable))
		for _, u := range r.Utxos {
			note := ""
			if u.Coinbase && !u.Mature {
				note = " (coinbase imatura)"
			}
			fmt.Printf("  utxo %s  %s  altura %d%s\n", u.OutPoint, wallet.FormatCoins(u.Value), u.Height, note)
		}

	case "send":
		if *from == "" || *to == "" || *amount == "" {
			usage()
		}
		w, err := store.Load(*from)
		check(err)
		dest, err := store.ResolveAddress(*to)
		check(err)
		amt, err := wallet.ParseCoins(*amount)
		check(err)
		f, err := wallet.ParseCoins(*fee)
		check(err)
		var r addrResp
		check(api.Get("/api/address/"+w.Address, &r))
		tx, err := wallet.BuildTx(w, r.Utxos, dest, amt, f)
		check(err)
		var res struct{ Txid core.Hash }
		check(api.Post("/api/tx", tx, &res))
		fmt.Printf("tx %s enviada: %s de %s para %s (taxa %s)\n", res.Txid, wallet.FormatCoins(amt), w.Name, *to, wallet.FormatCoins(f))

	default:
		usage()
	}
}

type addrResp struct {
	Balance   int64              `json:"balance"`
	Spendable int64              `json:"spendable"`
	Utxos     []core.AddressUtxo `json:"utxos"`
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "erro:", err)
		os.Exit(1)
	}
}
