// Command node: a full node. It validates everything, stores the chain, talks to
// other nodes and serves the miner/wallet over HTTP.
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

// defaultName tries to use the container name (e.g. "minibtc-a-3" -> "a-3"),
// asking Docker's embedded DNS (127.0.0.11) for the reverse name of its own
// IP. Useful with "deploy.replicas". Outside Docker: the hostname.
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
			n = n[i+1:] // strip the compose project prefix
		}
		return n
	}
	return host
}

func main() {
	name := flag.String("name", "", "node name (display only; default: container name via reverse DNS, or hostname)")
	datadir := flag.String("datadir", "", "directory to persist blocks in (empty = memory)")
	listen := flag.String("listen", ":8333", "P2P address")
	httpAddr := flag.String("http", ":8080", "HTTP API / explorer address")
	seeds := flag.String("dnsseed", "", "comma-separated DNS seeds (e.g. seed or seed:8333)")
	peers := flag.String("addnode", "", "comma-separated fixed peers host:port")
	beacon := flag.String("beacon", "", "URL of the secondary partition-detection channel (optional)")
	mempool := flag.String("mempool", envOr("MINIBTC_MEMPOOL", "memory"), "memory (lab) or disk (WAL + checkpoints in -datadir)")
	mempoolFsync := flag.Duration("mempool-fsync", 200*time.Millisecond, "disk mode: WAL group-commit interval (0 = fsync on every record)")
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
		log.Printf("API/explorer at http://%s", *httpAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	log.Print("shutting down...")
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
