// Command monitor: a network observer (it does NOT take part in P2P). It is
// attached to every Docker network, polls the HTTP API of every node and offers:
//
//	/              real-time topology page (SSE)
//	/explorer/     the explorer, pointed at every node via the proxy
//	/api/snapshot  aggregated state (nodes, edges, tips, partitions)
//	/api/stream    the same snapshot, pushed every interval (Server-Sent Events)
//	/api/nodes     list of nodes and their proxy URLs
//	/node/{name}/  reverse proxy to each node's API
//
// It discovers nodes by resolving DNS names (e.g. the compose services "a", "b",
// "c"), like a "crawler" that sees every partition at the same time.
package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"minibtc/internal/node"
	"minibtc/internal/p2p"
)

//go:embed ui
var uiFS embed.FS

type NodeView struct {
	Name       string   `json:"name"`
	IP         string   `json:"ip"`
	NodeID     string   `json:"nodeId"`
	Online     bool     `json:"online"`
	Height     int64    `json:"height"`
	Tip        string   `json:"tip"`
	Work       string   `json:"work"`
	Peers      int      `json:"peers"`
	Inbound    int      `json:"inbound"`
	Outbound   int      `json:"outbound"`
	KnownAddrs int      `json:"knownAddrs"`
	Mempool    int      `json:"mempool"`
	Difficulty float64  `json:"difficulty"`
	Hashrate   float64  `json:"hashrate"`
	Blocks     int      `json:"blocks"`
	Component  int      `json:"component"`
	TipChanged int64    `json:"tipChanged"` // ms of the last tip advance
	Warnings   []string `json:"warnings"`   // the node's partition warnings (kinds)
}

type Edge struct {
	From string `json:"from"` // who dialed (outbound)
	To   string `json:"to"`
}

type ChainView struct {
	Tip    string   `json:"tip"`
	Height int64    `json:"height"`
	Work   string   `json:"work"`
	Nodes  []string `json:"nodes"`
}

type Snapshot struct {
	Time       int64       `json:"time"`
	Nodes      []NodeView  `json:"nodes"`
	Edges      []Edge      `json:"edges"`
	Chains     []ChainView `json:"chains"` // sorted by work (most first)
	Components int         `json:"components"`
}

type monitor struct {
	targets  []string
	port     string
	interval time.Duration
	client   *http.Client

	mu      sync.RWMutex
	known   map[string]*NodeView // by IP
	snap    Snapshot
	subs    map[chan []byte]struct{}
	byName  map[string]string // name -> IP (for the proxy)
	tipSeen map[string]string // IP -> last tip seen
}

func main() {
	listen := flag.String("listen", ":8080", "HTTP address")
	targets := flag.String("targets", "a,b,c,late", "DNS names that resolve to the nodes")
	port := flag.String("port", "8080", "nodes' HTTP API port")
	interval := flag.Duration("interval", time.Second, "polling interval")
	flag.Parse()
	log.SetFlags(log.Ltime)
	log.SetPrefix("[monitor] ")

	m := &monitor{
		targets: strings.Split(*targets, ","), port: *port, interval: *interval,
		client: &http.Client{Timeout: 800 * time.Millisecond},
		known:  map[string]*NodeView{}, subs: map[chan []byte]struct{}{},
		byName: map[string]string{}, tipSeen: map[string]string{},
	}
	go m.loop()

	mux := http.NewServeMux()
	ui, _ := fs.Sub(uiFS, "ui")
	mux.Handle("GET /", http.FileServerFS(ui))
	mux.Handle("GET /explorer/", http.StripPrefix("/explorer/", http.FileServerFS(node.UI())))
	mux.HandleFunc("GET /api/snapshot", func(w http.ResponseWriter, r *http.Request) {
		m.mu.RLock()
		defer m.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(m.snap)
	})
	mux.HandleFunc("GET /api/nodes", func(w http.ResponseWriter, r *http.Request) {
		m.mu.RLock()
		var out []map[string]string
		for _, n := range m.snap.Nodes {
			out = append(out, map[string]string{"name": n.Name, "url": "/node/" + n.Name})
		}
		m.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /api/stream", m.stream)
	mux.HandleFunc("GET /node/{name}/", m.proxy)
	mux.HandleFunc("POST /node/{name}/", m.proxy)
	log.Printf("monitor at http://%s (targets: %s)", *listen, *targets)
	log.Fatal(http.ListenAndServe(*listen, mux))
}

// stream: Server-Sent Events. The browser keeps the connection open and receives
// a new snapshot every interval (and reconnects on its own if it drops).
func (m *monitor) stream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	ch := make(chan []byte, 4)
	m.mu.Lock()
	m.subs[ch] = struct{}{}
	first, _ := json.Marshal(m.snap)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.subs, ch)
		m.mu.Unlock()
	}()
	fmt.Fprintf(w, "data: %s\n\n", first)
	flusher.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case data := <-ch:
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
}

func (m *monitor) proxy(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	m.mu.RLock()
	ip, ok := m.byName[name]
	m.mu.RUnlock()
	if !ok {
		http.Error(w, "unknown node", 404)
		return
	}
	target, _ := url.Parse("http://" + net.JoinHostPort(ip, m.port))
	rp := httputil.NewSingleHostReverseProxy(target)
	r.URL.Path = strings.TrimPrefix(r.URL.Path, "/node/"+name)
	if r.URL.Path == "" {
		r.URL.Path = "/"
	}
	rp.ServeHTTP(w, r)
}

func (m *monitor) loop() {
	for {
		m.collect()
		time.Sleep(m.interval)
	}
}

type peersResp struct {
	NodeID string         `json:"nodeId"`
	Peers  []p2p.PeerInfo `json:"peers"`
}

func (m *monitor) collect() {
	// 1. discover IPs from the DNS names (old nodes remain, as offline)
	for _, t := range m.targets {
		ips, _ := net.LookupHost(strings.TrimSpace(t))
		m.mu.Lock()
		for _, ip := range ips {
			if _, ok := m.known[ip]; !ok {
				m.known[ip] = &NodeView{IP: ip, Name: ip}
			}
		}
		m.mu.Unlock()
	}
	// 2. poll all of them in parallel
	m.mu.RLock()
	ips := make([]string, 0, len(m.known))
	for ip := range m.known {
		ips = append(ips, ip)
	}
	m.mu.RUnlock()
	type result struct {
		ip    string
		st    *node.Status
		peers *peersResp
	}
	results := make(chan result, len(ips))
	for _, ip := range ips {
		go func(ip string) {
			base := "http://" + net.JoinHostPort(ip, m.port)
			var st node.Status
			var pr peersResp
			r := result{ip: ip}
			if m.getJSON(base+"/api/status", &st) == nil && m.getJSON(base+"/api/peers", &pr) == nil {
				r.st, r.peers = &st, &pr
			}
			results <- r
		}(ip)
	}
	now := time.Now().UnixMilli()
	peerLists := map[string][]p2p.PeerInfo{}
	m.mu.Lock()
	for range ips {
		r := <-results
		n := m.known[r.ip]
		if r.st == nil {
			n.Online = false
			continue
		}
		s := r.st
		in := 0
		for _, p := range r.peers.Peers {
			if p.Inbound {
				in++
			}
		}
		if m.tipSeen[r.ip] != s.Tip.String() {
			m.tipSeen[r.ip] = s.Tip.String()
			n.TipChanged = now
		}
		*n = NodeView{Name: s.Name, IP: r.ip, NodeID: s.NodeID, Online: true, Height: s.Height, Tip: s.Tip.String(),
			Work: s.Work, Peers: s.Peers, Inbound: in, Outbound: s.Peers - in, KnownAddrs: s.KnownAddrs,
			Mempool: s.Mempool, Difficulty: s.Difficulty, Hashrate: s.NetHashrate, Blocks: s.Blocks, TipChanged: n.TipChanged}
		for _, w := range s.Warnings {
			n.Warnings = append(n.Warnings, w.Kind)
		}
		peerLists[s.NodeID] = r.peers.Peers
		m.byName[s.Name] = r.ip
	}
	// Bridges have one IP per network: the same node shows up with 2+ IPs. Keep
	// one entry per NodeID (the lowest IP, which is stable) and forget the rest.
	byID := map[string]string{}
	for ip, n := range m.known {
		if !n.Online || n.NodeID == "" {
			continue
		}
		if other, dup := byID[n.NodeID]; dup {
			drop := ip
			if ip < other {
				drop, byID[n.NodeID] = other, ip
			}
			delete(m.known, drop)
			delete(m.tipSeen, drop)
			continue
		}
		byID[n.NodeID] = ip
	}
	for name, ip := range m.byName {
		if _, ok := m.known[ip]; !ok {
			if keep, ok := byID[m.knownID(name)]; ok {
				m.byName[name] = keep
			}
		}
	}
	m.snap = buildSnapshot(m.known, peerLists, now)
	data, _ := json.Marshal(m.snap)
	for ch := range m.subs {
		select {
		case ch <- data:
		default: // slow client: skip this frame
		}
	}
	m.mu.Unlock()
}

// knownID returns the NodeID of the node with that name (if known).
func (m *monitor) knownID(name string) string {
	for _, n := range m.known {
		if n.Name == name {
			return n.NodeID
		}
	}
	return ""
}

func (m *monitor) getJSON(u string, v any) error {
	resp, err := m.client.Get(u)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(v)
}

func buildSnapshot(known map[string]*NodeView, peerLists map[string][]p2p.PeerInfo, now int64) Snapshot {
	snap := Snapshot{Time: now, Nodes: []NodeView{}, Edges: []Edge{}, Chains: []ChainView{}}
	ids := map[string]bool{}
	for _, n := range known {
		if n.Online {
			ids[n.NodeID] = true
		}
	}
	// edges: each connection is seen from both sides; we use the outbound side
	seen := map[string]bool{}
	adj := map[string][]string{}
	for id, peers := range peerLists {
		for _, p := range peers {
			if !ids[p.NodeID] {
				continue
			}
			from, to := id, p.NodeID
			if p.Inbound {
				from, to = p.NodeID, id
			}
			key := from + ">" + to
			if seen[key] {
				continue
			}
			seen[key] = true
			snap.Edges = append(snap.Edges, Edge{from, to})
			adj[from] = append(adj[from], to)
			adj[to] = append(adj[to], from)
		}
	}
	// connected components = network partitions
	comp := map[string]int{}
	for id := range ids {
		if _, ok := comp[id]; ok {
			continue
		}
		snap.Components++
		stack := []string{id}
		for len(stack) > 0 {
			x := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if _, ok := comp[x]; ok {
				continue
			}
			comp[x] = snap.Components
			stack = append(stack, adj[x]...)
		}
	}
	chains := map[string]*ChainView{}
	for _, n := range known {
		v := *n
		if v.Online {
			v.Component = comp[v.NodeID]
			c := chains[v.Tip]
			if c == nil {
				c = &ChainView{Tip: v.Tip, Height: v.Height, Work: v.Work}
				chains[v.Tip] = c
			}
			c.Nodes = append(c.Nodes, v.Name)
		}
		snap.Nodes = append(snap.Nodes, v)
	}
	sort.Slice(snap.Nodes, func(i, j int) bool { return natLess(snap.Nodes[i].Name, snap.Nodes[j].Name) })
	for _, c := range chains {
		sort.Slice(c.Nodes, func(i, j int) bool { return natLess(c.Nodes[i], c.Nodes[j]) })
		snap.Chains = append(snap.Chains, *c)
	}
	sort.Slice(snap.Chains, func(i, j int) bool {
		a, _ := new(big.Int).SetString(snap.Chains[i].Work, 10)
		b, _ := new(big.Int).SetString(snap.Chains[j].Work, 10)
		if a == nil || b == nil {
			return false
		}
		return a.Cmp(b) > 0
	})
	return snap
}

// natLess sorts "a-2" before "a-10".
func natLess(a, b string) bool {
	pa, pb := strings.LastIndex(a, "-"), strings.LastIndex(b, "-")
	if pa > 0 && pb > 0 && a[:pa] == b[:pb] {
		var x, y int
		fmt.Sscan(a[pa+1:], &x)
		fmt.Sscan(b[pb+1:], &y)
		return x < y
	}
	return a < b
}
