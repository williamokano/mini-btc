package p2p

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"math/rand"
	"net"
	"strconv"
	"sync"
	"time"

	"minibtc/internal/core"
)

// Backend is what the network needs from the node (chain + mempool).
type Backend interface {
	Tip() core.TipInfo
	GenesisHash() core.Hash
	Locator() []core.Hash
	BlocksAfter(locator []core.Hash, stop core.Hash, max int) []core.Hash
	HasBlock(core.Hash) bool
	GetBlock(core.Hash) *core.Block
	HasTx(core.Hash) bool
	GetTx(core.Hash) *core.Tx
	MempoolIDs() []core.Hash
	ProcessBlock(b *core.Block, source string) (*core.ProcessResult, error)
	AcceptTx(tx *core.Tx, source string) (core.Hash, error)
	MissingParents(tx *core.Tx) []core.Hash
}

type Config struct {
	Network     string
	ListenAddr  string   // e.g. ":8333"
	DNSSeeds    []string // names that resolve to several IPs (round-robin DNS)
	Peers       []string // static addnode entries "host:port"
	DefaultPort int
	MaxOutbound int
	MaxInbound  int
	UserAgent   string
	Logf        func(format string, args ...any)
	OnEvent     func(kind, msg string)
}

type Server struct {
	cfg     Config
	backend Backend
	nodeID  uint64
	book    *AddrBook
	ln      net.Listener

	mu      sync.Mutex
	peers   map[*Peer]struct{}
	dialing map[string]bool
	lastDNS time.Time

	extraInFlight bool // a diversity connection is being dialed

	quit chan struct{}
	wg   sync.WaitGroup
}

func NewServer(cfg Config, backend Backend) *Server {
	if cfg.MaxOutbound == 0 {
		cfg.MaxOutbound = 8
	}
	if cfg.MaxInbound == 0 {
		cfg.MaxInbound = 32
	}
	if cfg.DefaultPort == 0 {
		cfg.DefaultPort = 8333
	}
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	if cfg.OnEvent == nil {
		cfg.OnEvent = func(string, string) {}
	}
	return &Server{
		cfg: cfg, backend: backend, nodeID: rand.Uint64(), book: NewAddrBook(),
		peers: map[*Peer]struct{}{}, dialing: map[string]bool{}, quit: make(chan struct{}),
	}
}

func formatNodeID(id uint64) string { return fmt.Sprintf("%016x", id) }

func (s *Server) NodeID() string  { return formatNodeID(s.nodeID) }
func (s *Server) Book() *AddrBook { return s.book }

func (s *Server) event(kind, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	s.cfg.Logf("[p2p] %s", msg)
	s.cfg.OnEvent(kind, msg)
}

func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return err
	}
	s.ln = ln
	for _, p := range s.cfg.Peers {
		s.book.Add(p, "addnode", true)
	}
	s.wg.Add(3)
	go s.acceptLoop()
	go s.connLoop()
	go s.pingLoop()
	return nil
}

func (s *Server) Stop() {
	close(s.quit)
	s.ln.Close()
	for _, p := range s.Peers() {
		p.Close("shutting down")
	}
	s.wg.Wait()
}

func (s *Server) Addr() string { return s.ln.Addr().String() }

func (s *Server) listenPort() int {
	_, port, _ := net.SplitHostPort(s.ln.Addr().String())
	n, _ := strconv.Atoi(port)
	return n
}

// AddNode is the equivalent of "bitcoin-cli addnode": a persistent manual connection.
func (s *Server) AddNode(addr string) {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, strconv.Itoa(s.cfg.DefaultPort))
	}
	s.book.Add(addr, "addnode", true)
	go s.dial(addr)
}

func (s *Server) Peers() []*Peer {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Peer, 0, len(s.peers))
	for p := range s.peers {
		out = append(out, p)
	}
	return out
}

func (s *Server) PeerInfos() []PeerInfo {
	var out []PeerInfo
	for _, p := range s.Peers() {
		out = append(out, p.Info())
	}
	return out
}

func (s *Server) counts() (in, out int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for p := range s.peers {
		if p.inbound {
			in++
		} else {
			out++
		}
	}
	return in, out + len(s.dialing)
}

// ---------------- discovery and connections ----------------

func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			select {
			case <-s.quit:
				return
			default:
				continue
			}
		}
		if in, _ := s.counts(); in >= s.cfg.MaxInbound {
			conn.Close()
			continue
		}
		s.startPeer(conn, true, conn.RemoteAddr().String())
	}
}

// connLoop keeps the node connected: queries DNS seeds, dials addresses from the
// AddrBook and reconnects static peers. This is what lets a decentralized network
// "find itself" without a central server.
func (s *Server) connLoop() {
	defer s.wg.Done()
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		s.maintainConnections()
		select {
		case <-s.quit:
			return
		case <-t.C:
		}
	}
}

func (s *Server) maintainConnections() {
	// DNS seeds: the first time, when the address book is empty, or every 30s
	// (cheap, and it helps partitioned networks find each other again).
	s.mu.Lock()
	needDNS := time.Since(s.lastDNS) > 30*time.Second
	if needDNS {
		s.lastDNS = time.Now()
	}
	s.mu.Unlock()
	if needDNS || s.book.Len() == 0 {
		s.querySeeds()
	}

	connected := map[uint64]bool{}
	connectedAddr := map[string]bool{}
	outByGroup := map[string]int{} // outbound connections (and dials) per network group
	for _, p := range s.Peers() {
		connected[p.nodeID()] = true
		connectedAddr[p.addr] = true
		p.mu.Lock()
		connectedAddr[p.listenAddr] = true
		p.mu.Unlock()
		if !p.inbound {
			outByGroup[NetGroup(p.addr)]++
		}
	}
	s.mu.Lock()
	for addr := range s.dialing {
		outByGroup[NetGroup(addr)]++
	}
	s.mu.Unlock()
	cands := s.book.Candidates(func(a *AddrInfo) bool {
		return connectedAddr[a.Addr] || (a.NodeID != 0 && connected[a.NodeID])
	})
	_, out := s.counts()

	// 1st pass: network groups where we have nobody yet (diversity).
	// 2nd pass: fill the remaining slots with whoever is left.
	for pass := 0; pass < 2; pass++ {
		for _, addr := range cands {
			g := NetGroup(addr)
			if pass == 0 && outByGroup[g] > 0 {
				continue
			}
			extra := false
			if out >= s.cfg.MaxOutbound {
				// Slots full: only an EXTRA connection to a new group is allowed, and
				// only if all outbound connections are concentrated in few groups.
				if pass != 0 || len(outByGroup) >= 2 || s.extraDialing() {
					continue
				}
				extra = true
			}
			s.mu.Lock()
			busy := s.dialing[addr]
			s.mu.Unlock()
			if busy {
				continue
			}
			out++
			outByGroup[g]++
			if extra {
				go s.dialExtra(addr)
			} else {
				go s.dial(addr)
			}
		}
	}
}

// NetGroup groups addresses by network "neighborhood", like Bitcoin Core
// (which uses /16 for IPv4): nodes in the same group tend to fall together in a
// partition, so connections to different groups make the network more robust.
func NetGroup(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return host
	}
	if v4 := ip.To4(); v4 != nil {
		return fmt.Sprintf("%d.%d", v4[0], v4[1])
	}
	return ip.Mask(net.CIDRMask(32, 128)).String()
}

func (s *Server) extraDialing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.extraInFlight
}

// dialExtra: a diversity connection above the limit. If it completes the
// handshake, onVerack drops an outbound connection from the most represented group.
func (s *Server) dialExtra(addr string) {
	s.mu.Lock()
	s.extraInFlight = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.extraInFlight = false
		s.mu.Unlock()
	}()
	s.dial(addr)
}

// rebalance: if we exceeded the outbound limit (because of a diversity
// connection), drop an outbound connection from the group with the most
// connections, keeping the new one.
func (s *Server) rebalance(keep *Peer) {
	byGroup := map[string][]*Peer{}
	total := 0
	for _, p := range s.Peers() {
		p.mu.Lock()
		ready := p.ready
		p.mu.Unlock()
		if !p.inbound && ready {
			g := NetGroup(p.addr)
			byGroup[g] = append(byGroup[g], p)
			total++
		}
	}
	if total <= s.cfg.MaxOutbound {
		return
	}
	var victimGroup string
	for g, ps := range byGroup {
		if g != NetGroup(keep.addr) && len(ps) > len(byGroup[victimGroup]) {
			victimGroup = g
		}
	}
	if ps := byGroup[victimGroup]; len(ps) > 1 {
		v := ps[rand.Intn(len(ps))]
		s.event("peer", "diversity: new connection to group %s; freeing the slot of %s (group %s had %d outbound)",
			NetGroup(keep.addr), v.addr, victimGroup, len(ps))
		v.Close("network group rebalancing")
	}
}

func (s *Server) querySeeds() {
	for _, seed := range s.cfg.DNSSeeds {
		host, port := seed, strconv.Itoa(s.cfg.DefaultPort)
		if h, p, err := net.SplitHostPort(seed); err == nil {
			host, port = h, p
		}
		ips, err := net.LookupHost(host)
		if err != nil {
			continue
		}
		fresh := 0
		for _, ip := range ips {
			if s.book.Add(net.JoinHostPort(ip, port), "dns:"+host, false) {
				fresh++
			}
		}
		if fresh > 0 {
			s.event("discovery", "DNS seed %q returned %d addresses (%d new)", host, len(ips), fresh)
		}
	}
}

func (s *Server) dial(addr string) {
	s.mu.Lock()
	if s.dialing[addr] {
		s.mu.Unlock()
		return
	}
	s.dialing[addr] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.dialing, addr)
		s.mu.Unlock()
	}()
	s.book.Attempt(addr)
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return
	}
	s.startPeer(conn, false, addr)
}

func (s *Server) startPeer(conn net.Conn, inbound bool, addr string) {
	p := newPeer(s, conn, inbound, addr)
	s.mu.Lock()
	s.peers[p] = struct{}{}
	s.mu.Unlock()
	go p.writeLoop()
	go p.readLoop()
	if !inbound {
		p.Send(s.versionMsg())
	}
	// The handshake must finish within 10s.
	time.AfterFunc(10*time.Second, func() {
		p.mu.Lock()
		ready := p.ready
		p.mu.Unlock()
		if !ready {
			p.Close("handshake timeout")
		}
	})
}

func (s *Server) removePeer(p *Peer, reason string) {
	s.mu.Lock()
	_, existed := s.peers[p]
	delete(s.peers, p)
	s.mu.Unlock()
	p.mu.Lock()
	ready := p.ready
	p.mu.Unlock()
	if existed && ready {
		s.event("peer", "peer %s disconnected: %s", p.addr, reason)
	}
}

func (s *Server) versionMsg() *Message {
	tip := s.backend.Tip()
	return newMessage(MsgVersion, VersionMsg{
		Network: s.cfg.Network, Protocol: ProtocolVersion, Genesis: s.backend.GenesisHash(),
		NodeID: s.nodeID, ListenPort: s.listenPort(), Height: tip.Height, Work: tip.Work.String(),
		UserAgent: s.cfg.UserAgent, Time: time.Now().Unix(),
	})
}

func (s *Server) pingLoop() {
	defer s.wg.Done()
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.quit:
			return
		case <-t.C:
		}
		tip := s.backend.Tip()
		ping := newMessage(MsgPing, PingMsg{Nonce: rand.Uint64(), Height: tip.Height, Work: tip.Work.String()})
		for _, p := range s.Peers() {
			p.mu.Lock()
			idle := time.Since(p.lastRecv)
			p.mu.Unlock()
			if idle > 45*time.Second {
				p.Close("no response")
				continue
			}
			p.Send(ping)
		}
	}
}

// ---------------- message handling ----------------

func decode[T any](m *Message) (*T, error) {
	var v T
	err := json.Unmarshal(m.Payload, &v)
	return &v, err
}

func (s *Server) handle(p *Peer, m *Message) {
	switch m.Type {
	case MsgVersion:
		s.onVersion(p, m)
	case MsgVerack:
		s.onVerack(p)
	case MsgGetAddr:
		addrs := s.book.Sample(100)
		p.Send(newMessage(MsgAddr, AddrMsg{Addrs: addrs}))
	case MsgAddr:
		s.onAddr(p, m)
	case MsgInv:
		s.onInv(p, m)
	case MsgGetData:
		s.onGetData(p, m)
	case MsgBlock:
		s.onBlock(p, m)
	case MsgTx:
		s.onTx(p, m)
	case MsgGetBlocks:
		if msg, err := decode[GetBlocksMsg](m); err == nil {
			hashes := s.backend.BlocksAfter(msg.Locator, msg.Stop, MaxInvPerMsg)
			if len(hashes) > 0 {
				items := make([]InvItem, len(hashes))
				for i, h := range hashes {
					items[i] = InvItem{InvBlock, h}
				}
				p.Send(newMessage(MsgInv, InvMsg{items}))
			}
		}
	case MsgPing:
		if msg, err := decode[PingMsg](m); err == nil {
			p.Send(newMessage(MsgPong, PingMsg{Nonce: msg.Nonce}))
			s.updatePeerTip(p, msg.Height, msg.Work)
		}
	case MsgPong, MsgNotFound:
	}
}

func (s *Server) onVersion(p *Peer, m *Message) {
	v, err := decode[VersionMsg](m)
	if err != nil {
		p.Close("invalid version")
		return
	}
	if v.Network != s.cfg.Network || v.Genesis != s.backend.GenesisHash() {
		p.Close(fmt.Sprintf("different network (%s)", v.Network))
		return
	}
	if v.NodeID == s.nodeID { // I dialed myself (my IP came from the DNS seed)
		s.book.MarkSelf(p.addr)
		p.Close("connection to self")
		return
	}
	// Already connected to this node? Keep only one. If both sides dialed at the
	// same time, both pick the same one: the one initiated by the lower NodeID.
	initiator := func(q *Peer, remote uint64) uint64 {
		if q.inbound {
			return remote
		}
		return s.nodeID
	}
	for _, other := range s.Peers() {
		if other == p || other.nodeID() != v.NodeID {
			continue
		}
		s.book.SetNodeID(p.addr, v.NodeID)
		keepNew := initiator(p, v.NodeID) == min(s.nodeID, v.NodeID) &&
			initiator(other, v.NodeID) != initiator(p, v.NodeID)
		if !keepNew {
			p.Close("duplicate connection to the same node")
			return
		}
		other.Close("duplicate connection to the same node")
	}
	host, _, _ := net.SplitHostPort(p.conn.RemoteAddr().String())
	p.mu.Lock()
	p.ver = v
	p.listenAddr = net.JoinHostPort(host, strconv.Itoa(v.ListenPort))
	p.mu.Unlock()
	if p.inbound {
		p.Send(s.versionMsg())
	}
	p.Send(newMessage(MsgVerack, nil))
	s.updatePeerTip(p, v.Height, v.Work)
}

func (s *Server) onVerack(p *Peer) {
	p.mu.Lock()
	if p.ver == nil || p.ready {
		p.mu.Unlock()
		return
	}
	p.ready = true
	nodeID, listen, height := p.ver.NodeID, p.listenAddr, p.height
	p.mu.Unlock()

	dir := "outbound"
	if p.inbound {
		dir = "inbound"
	}
	s.event("peer", "connected to %s (%s, height %d)", p.addr, dir, height)
	if !p.inbound {
		s.book.Good(p.addr, nodeID)
		s.rebalance(p)
	}
	// We learned where this node listens: it becomes a candidate and is advertised via addr.
	if s.book.Add(listen, "peer:"+p.addr, false) {
		s.relayAddrs([]string{listen}, p)
	}
	s.book.Good(listen, nodeID)
	p.Send(newMessage(MsgGetAddr, nil))
	s.maybeSync(p)
	// Tell the new peer which txs are pending (like the BIP35 "mempool" message).
	var items []InvItem
	for _, id := range s.backend.MempoolIDs() {
		if len(items) == MaxInvPerMsg {
			break
		}
		p.markKnown(id)
		items = append(items, InvItem{InvTx, id})
	}
	if len(items) > 0 {
		p.Send(newMessage(MsgInv, InvMsg{items}))
	}
}

func (s *Server) onAddr(p *Peer, m *Message) {
	msg, err := decode[AddrMsg](m)
	if err != nil || len(msg.Addrs) > MaxAddrPerMsg {
		return
	}
	var fresh []string
	for _, a := range msg.Addrs {
		if _, _, err := net.SplitHostPort(a); err != nil {
			continue
		}
		if s.book.Add(a, "addr:"+p.addr, false) {
			fresh = append(fresh, a)
		}
	}
	if len(fresh) > 0 {
		s.event("discovery", "peer %s told us about %d new address(es)", p.addr, len(fresh))
		if len(msg.Addrs) <= 10 { // small announcements are relayed (gossip)
			s.relayAddrs(fresh, p)
		}
	}
}

// relayAddrs relays new addresses to up to 2 random peers.
func (s *Server) relayAddrs(addrs []string, except *Peer) {
	peers := s.Peers()
	rand.Shuffle(len(peers), func(i, j int) { peers[i], peers[j] = peers[j], peers[i] })
	sent := 0
	for _, q := range peers {
		if q == except || sent >= 2 {
			continue
		}
		q.Send(newMessage(MsgAddr, AddrMsg{Addrs: addrs}))
		sent++
	}
}

func (s *Server) updatePeerTip(p *Peer, height int64, workStr string) {
	work, ok := new(big.Int).SetString(workStr, 10)
	if !ok {
		return
	}
	p.mu.Lock()
	if work.Cmp(p.work) > 0 {
		p.work, p.height = work, height
	}
	ready := p.ready
	p.mu.Unlock()
	if ready {
		s.maybeSync(p)
	}
}

// maybeSync: if the peer has more accumulated work, we request the blocks.
func (s *Server) maybeSync(p *Peer) {
	p.mu.Lock()
	more := p.work.Cmp(s.backend.Tip().Work) > 0
	p.mu.Unlock()
	if more {
		s.sendGetBlocks(p, false)
	}
}

// sendGetBlocks sends our locator. Rate-limited so the same request is not
// repeated in bursts (several orphans in a row would trigger several identical getblocks).
func (s *Server) sendGetBlocks(p *Peer, force bool) {
	loc := s.backend.Locator()
	p.mu.Lock()
	if !force && p.lastLocTip == loc[0] && time.Since(p.lastGetBlocks) < 3*time.Second {
		p.mu.Unlock()
		return
	}
	p.lastGetBlocks, p.lastLocTip = time.Now(), loc[0]
	p.mu.Unlock()
	p.Send(newMessage(MsgGetBlocks, GetBlocksMsg{Locator: loc}))
}

func (s *Server) onInv(p *Peer, m *Message) {
	msg, err := decode[InvMsg](m)
	if err != nil || len(msg.Items) > MaxInvPerMsg {
		return
	}
	var want []InvItem
	blocks := 0
	for _, it := range msg.Items {
		p.markKnown(it.Hash)
		switch it.Type {
		case InvBlock:
			blocks++
			if !s.backend.HasBlock(it.Hash) {
				want = append(want, it)
			}
		case InvTx:
			if !s.backend.HasTx(it.Hash) {
				want = append(want, it)
			}
		}
	}
	// Full batch = there are probably more; when the last one arrives, we ask again.
	if blocks == MaxInvPerMsg {
		p.mu.Lock()
		p.syncStop = msg.Items[len(msg.Items)-1].Hash
		p.mu.Unlock()
		if len(want) == 0 {
			s.sendGetBlocks(p, true)
		}
	}
	if len(want) > 0 {
		p.Send(newMessage(MsgGetData, InvMsg{want}))
	}
}

func (s *Server) onGetData(p *Peer, m *Message) {
	msg, err := decode[InvMsg](m)
	if err != nil || len(msg.Items) > MaxInvPerMsg {
		return
	}
	var missing []InvItem
	for _, it := range msg.Items {
		switch it.Type {
		case InvBlock:
			if b := s.backend.GetBlock(it.Hash); b != nil {
				p.markKnown(it.Hash)
				p.Send(newMessage(MsgBlock, BlockMsg{b}))
				continue
			}
		case InvTx:
			if tx := s.backend.GetTx(it.Hash); tx != nil {
				p.Send(newMessage(MsgTx, TxMsg{tx}))
				continue
			}
		}
		missing = append(missing, it)
	}
	if len(missing) > 0 {
		p.Send(newMessage(MsgNotFound, InvMsg{missing}))
	}
}

func (s *Server) onBlock(p *Peer, m *Message) {
	msg, err := decode[BlockMsg](m)
	if err != nil || msg.Block == nil || len(msg.Block.Txs) == 0 {
		return
	}
	h := msg.Block.Hash()
	p.markKnown(h)
	res, err := s.backend.ProcessBlock(msg.Block, p.addr)
	if err != nil {
		s.event("reject", "block %s from %s rejected: %v", h.Short(), p.addr, err)
		return
	}
	switch res.Status {
	case core.StatusOrphan:
		// We do not know the parent: ask the peer for what is missing, starting
		// from our locator. This is how a node that is behind (or from another
		// partition) discovers it needs to download an entire branch.
		s.sendGetBlocks(p, false)
	case core.StatusNewTip:
		s.AnnounceBlock(h, p)
	}
	p.mu.Lock()
	cont := p.syncStop == h
	if cont {
		p.syncStop = core.Hash{}
	}
	p.mu.Unlock()
	if cont {
		s.sendGetBlocks(p, true)
	}
}

func (s *Server) onTx(p *Peer, m *Message) {
	msg, err := decode[TxMsg](m)
	if err != nil || msg.Tx == nil {
		return
	}
	id := msg.Tx.ID()
	p.markKnown(id)
	_, err = s.backend.AcceptTx(msg.Tx, p.addr)
	switch {
	case err == nil:
		s.AnnounceTx(id, p)
	case errors.Is(err, core.ErrOrphanTx):
		// The child arrived before the parent: ask whoever sent us the child for the parent.
		var want []InvItem
		for _, parent := range s.backend.MissingParents(msg.Tx) {
			want = append(want, InvItem{InvTx, parent})
		}
		if len(want) > 0 {
			p.Send(newMessage(MsgGetData, InvMsg{want}))
		}
	}
}

// AnnounceBlock propagates (via inv) a block that became the tip. Section 5 of
// the paper: "when a node finds a proof-of-work, it broadcasts the block to
// all nodes".
func (s *Server) AnnounceBlock(h core.Hash, except *Peer) {
	s.announce(InvItem{InvBlock, h}, except)
}

func (s *Server) AnnounceTx(h core.Hash, except *Peer) {
	s.announce(InvItem{InvTx, h}, except)
}

func (s *Server) announce(it InvItem, except *Peer) {
	msg := newMessage(MsgInv, InvMsg{[]InvItem{it}})
	for _, p := range s.Peers() {
		p.mu.Lock()
		ready := p.ready
		p.mu.Unlock()
		if p == except || !ready || p.knows(it.Hash) {
			continue
		}
		p.markKnown(it.Hash)
		p.Send(msg)
	}
}
