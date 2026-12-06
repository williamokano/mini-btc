// Comando node: um nó completo. Valida tudo, guarda a cadeia, conversa com
// outros nós e atende o minerador/carteira via HTTP.
package main

import (
	"context"
	"flag"
	"log"
	"net"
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

// defaultName tenta usar o nome do container (ex.: "minibtc-a-3" -> "a-3"),
// perguntando ao DNS embutido do Docker (127.0.0.11) o nome reverso do
// próprio IP. Útil com "deploy.replicas". Fora do Docker: hostname.
func defaultName() string {
	host, _ := os.Hostname()
	ips, err := net.LookupHost(host)
	if err != nil {
		return host
	}
	for _, ip := range ips {
		name, err := ptrLookup("127.0.0.11:53", ip)
		if err != nil || name == "" {
			continue
		}
		n := strings.SplitN(name, ".", 2)[0]
		if i := strings.Index(n, "-"); i > 0 && strings.Count(n, "-") >= 2 {
			n = n[i+1:] // remove o prefixo do projeto compose
		}
		return n
	}
	return host
}

func main() {
	name := flag.String("name", "", "nome do nó (só exibição; padrão: nome do container via DNS reverso, ou hostname)")
	datadir := flag.String("datadir", "", "diretório para persistir blocos (vazio = memória)")
	listen := flag.String("listen", ":8333", "endereço P2P")
	httpAddr := flag.String("http", ":8080", "endereço da API HTTP / explorador")
	seeds := flag.String("dnsseed", "", "DNS seeds separados por vírgula (ex.: seed ou seed:8333)")
	peers := flag.String("addnode", "", "peers fixos host:porta separados por vírgula")
	beacon := flag.String("beacon", "", "URL do canal secundário de detecção de partição (opcional)")
	mempool := flag.String("mempool", envOr("MINIBTC_MEMPOOL", "memory"), "memory (laboratório) ou disk (WAL + checkpoints no -datadir)")
	mempoolFsync := flag.Duration("mempool-fsync", 200*time.Millisecond, "modo disk: intervalo do group commit do WAL (0 = fsync a cada registro)")
	flag.Parse()
	if *name == "" {
		*name = defaultName()
	}

	log.SetFlags(log.Ltime | log.Lmicroseconds)
	log.SetPrefix("[" + *name + "] ")

	n, err := node.New(node.Config{
		Name: *name, DataDir: *datadir, P2PListen: *listen, HTTPListen: *httpAddr,
		DNSSeeds: splitList(*seeds), Peers: splitList(*peers), Beacon: *beacon, Mempool: *mempool, MempoolFsync: *mempoolFsync,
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

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
