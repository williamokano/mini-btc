// Comando node: um nó completo. Valida tudo, guarda a cadeia, conversa com
// outros nós e atende o minerador/carteira via HTTP.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"minibtc/internal/node"
)

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func main() {
	host, _ := os.Hostname()
	name := flag.String("name", host, "nome do nó (só para exibição)")
	datadir := flag.String("datadir", "", "diretório para persistir blocos (vazio = memória)")
	listen := flag.String("listen", ":8333", "endereço P2P")
	httpAddr := flag.String("http", ":8080", "endereço da API HTTP / explorador")
	seeds := flag.String("dnsseed", "", "DNS seeds separados por vírgula (ex.: seed ou seed:8333)")
	peers := flag.String("addnode", "", "peers fixos host:porta separados por vírgula")
	flag.Parse()

	log.SetFlags(log.Ltime | log.Lmicroseconds)
	log.SetPrefix("[" + *name + "] ")

	n, err := node.New(node.Config{
		Name: *name, DataDir: *datadir, P2PListen: *listen, HTTPListen: *httpAddr,
		DNSSeeds: splitList(*seeds), Peers: splitList(*peers),
	})
	if err != nil {
		log.Fatal(err)
	}
	if err := n.Start(); err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Addr: *httpAddr, Handler: n.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		log.Printf("API/explorador em http://%s", *httpAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	log.Print("desligando...")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	srv.Shutdown(ctx)
	n.Stop()
}
