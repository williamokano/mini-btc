package p2p

import (
	"bufio"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"sync"
	"time"

	"minibtc/internal/core"
)

type Peer struct {
	s       *Server
	conn    net.Conn
	inbound bool
	addr    string // dialed address (outbound) or remote address (inbound)

	send chan *Message
	quit chan struct{}
	once sync.Once

	mu            sync.Mutex
	ver           *VersionMsg
	ready         bool
	listenAddr    string // where THIS peer accepts connections
	height        int64
	work          *big.Int
	lastRecv      time.Time
	connectedAt   time.Time
	known         map[core.Hash]struct{} // inventory the peer already knows
	syncStop      core.Hash              // last hash of a full inv batch
	lastGetBlocks time.Time
	lastLocTip    core.Hash
}

func newPeer(s *Server, conn net.Conn, inbound bool, addr string) *Peer {
	return &Peer{
		s: s, conn: conn, inbound: inbound, addr: addr,
		send: make(chan *Message, 256), quit: make(chan struct{}),
		work: big.NewInt(0), lastRecv: time.Now(), connectedAt: time.Now(),
		known: map[core.Hash]struct{}{},
	}
}

func (p *Peer) Send(m *Message) {
	select {
	case p.send <- m:
	case <-p.quit:
	case <-time.After(30 * time.Second):
		p.Close("send queue stuck")
	}
}

func (p *Peer) Close(reason string) {
	p.once.Do(func() {
		close(p.quit)
		p.conn.Close()
		p.s.removePeer(p, reason)
	})
}

func (p *Peer) writeLoop() {
	for {
		select {
		case m := <-p.send:
			data, err := json.Marshal(m)
			if err != nil {
				continue
			}
			p.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if _, err := p.conn.Write(append(data, '\n')); err != nil {
				p.Close("write error: " + err.Error())
				return
			}
		case <-p.quit:
			return
		}
	}
}

func (p *Peer) readLoop() {
	sc := bufio.NewScanner(p.conn)
	sc.Buffer(make([]byte, 64<<10), MaxMessageSize)
	for {
		p.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		if !sc.Scan() {
			err := sc.Err()
			if err == nil {
				err = errors.New("connection closed")
			}
			p.Close(err.Error())
			return
		}
		var m Message
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			p.Close("malformed message")
			return
		}
		p.mu.Lock()
		p.lastRecv = time.Now()
		ready := p.ready
		p.mu.Unlock()
		// Before the handshake, only version/verack are accepted.
		if !ready && m.Type != MsgVersion && m.Type != MsgVerack {
			continue
		}
		p.s.handle(p, &m)
	}
}

func (p *Peer) markKnown(h core.Hash) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.known) > 20000 {
		p.known = map[core.Hash]struct{}{}
	}
	p.known[h] = struct{}{}
}

func (p *Peer) knows(h core.Hash) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.known[h]
	return ok
}

func (p *Peer) nodeID() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ver == nil {
		return 0
	}
	return p.ver.NodeID
}

// PeerInfo is the public view of a peer (API / explorer).
type PeerInfo struct {
	Addr        string `json:"addr"`
	ListenAddr  string `json:"listenAddr"`
	Inbound     bool   `json:"inbound"`
	NodeID      string `json:"nodeId"`
	UserAgent   string `json:"userAgent"`
	Height      int64  `json:"height"`
	ConnectedAt int64  `json:"connectedAt"`
}

func (p *Peer) Info() PeerInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	info := PeerInfo{Addr: p.addr, ListenAddr: p.listenAddr, Inbound: p.inbound, Height: p.height, ConnectedAt: p.connectedAt.Unix()}
	if p.ver != nil {
		info.NodeID = formatNodeID(p.ver.NodeID)
		info.UserAgent = p.ver.UserAgent
	}
	return info
}
