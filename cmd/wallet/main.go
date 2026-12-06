// Command wallet: creates wallets (Ed25519 key pairs), checks balances and
// sends coins. Example:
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
	fmt.Fprint(os.Stderr, `usage: wallet <command> [options]

commands:
  new <name> [<name>...]      create wallet(s) (Ed25519 key pair)
  list                        list local wallets (and balances, if the node responds)
  show <name> [-private]      show address/public key (and the private key with -private)
  balance <name|address>      balance and UTXOs according to the node
  send -from A -to B -amount X [-fee F]   send coins
  label <name>                register the wallet name in the node's explorer

global options (after the command): -dir <directory> -node <url>
environment: MINIBTC_WALLETS (directory), MINIBTC_NODE (node url)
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
	dir := fs.String("dir", wallet.DefaultDir(), "wallets directory")
	nodeURL := fs.String("node", envOr("MINIBTC_NODE", "http://localhost:18081"), "node API URL")
	from := fs.String("from", "", "source wallet")
	to := fs.String("to", "", "destination wallet or address")
	amount := fs.String("amount", "", "amount in coins (e.g. 1.5)")
	fee := fs.String("fee", "0.0001", "fee for the miner")
	private := fs.Bool("private", false, "show the private key")
	// allow flags before or after the positional arguments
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
			fmt.Printf("wallet %-10s address %s\n", w.Name, w.Address)
			api.Post("/api/label", map[string]string{"address": w.Address, "name": w.Name}, nil)
		}
		fmt.Printf("keys saved in %s (the seed is the private key: do not share it)\n", store.Dir)

	case "list":
		ws, err := store.List()
		check(err)
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tADDRESS\tBALANCE\tSPENDABLE")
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
		fmt.Printf("name:     %s\naddress:  %s\npubkey:   %s\n", w.Name, w.Address, w.PubKey)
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
		fmt.Printf("address  %s\nbalance  %s (spendable %s)\n", addr, wallet.FormatCoins(r.Balance), wallet.FormatCoins(r.Spendable))
		for _, u := range r.Utxos {
			note := ""
			if u.Coinbase && !u.Mature {
				note = " (immature coinbase)"
			}
			fmt.Printf("  utxo %s  %s  height %d%s\n", u.OutPoint, wallet.FormatCoins(u.Value), u.Height, note)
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
		fmt.Printf("tx %s sent: %s from %s to %s (fee %s)\n", res.Txid, wallet.FormatCoins(amt), w.Name, *to, wallet.FormatCoins(f))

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
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
