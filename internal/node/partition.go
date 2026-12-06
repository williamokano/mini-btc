package node

import (
	"fmt"
	"math"
	"sync"
	"time"
)

// Partition detector: the node CANNOT know whether another part of the
// network is mining in parallel, but it can see symptoms. Whoever receives
// payments uses this to require more confirmations or suspend deliveries
// (protection against a malicious payer has to rest with the recipient).
//
// Signals:
//  1. an improbably low block rate (Poisson test), like Bitcoin Core's old
//     PartitionCheck: with 1/3 of the hashrate, ~1/3 of the blocks come out;
//  2. sudden peer loss: half or more of the connections vanished within 2 minutes.

type Warning struct {
	Kind  string `json:"kind"`
	Msg   string `json:"msg"`
	Since int64  `json:"since"`
}

const (
	partitionWindow  = 5 * time.Minute
	partitionPValue  = 0.001
	peerDropWindow   = 2 * time.Minute
	peerDropFraction = 0.5
)

type partitionDetector struct {
	mu       sync.Mutex
	samples  []peerSample
	active   map[string]Warning
	notified map[string]bool
}

type peerSample struct {
	t     time.Time
	peers int
}

// poissonCDF = P(X <= k) for X ~ Poisson(lambda).
func poissonCDF(k int, lambda float64) float64 {
	sum, term := 0.0, math.Exp(-lambda)
	for i := 0; i <= k; i++ {
		if i > 0 {
			term *= lambda / float64(i)
		}
		sum += term
	}
	return math.Min(1, sum)
}

// blocksInWindow counts active-chain blocks whose timestamp falls in the window.
func (n *Node) blocksInWindow(now time.Time) int {
	tip := n.Chain.Tip()
	from := now.Add(-partitionWindow).Unix()
	count := 0
	for h := tip.Height; h > 0; h-- {
		b := n.Chain.BlockAtHeight(h)
		if b == nil || b.Header.Timestamp < from {
			break
		}
		count++
	}
	return count
}

// Warnings evaluates the signals and returns the active warnings.
func (n *Node) Warnings() []Warning {
	d := &n.partition
	now := time.Now()
	peers := len(n.P2P.Peers())

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active == nil {
		d.active, d.notified = map[string]Warning{}, map[string]bool{}
	}
	d.samples = append(d.samples, peerSample{now, peers})
	for len(d.samples) > 0 && now.Sub(d.samples[0].t) > peerDropWindow {
		d.samples = d.samples[1:]
	}

	set := func(kind string, on bool, msg string) {
		if !on {
			if _, was := d.active[kind]; was {
				n.recordEvent("partition", "warning cleared: "+kind)
			}
			delete(d.active, kind)
			return
		}
		w, was := d.active[kind]
		if !was {
			w = Warning{Kind: kind, Since: now.Unix()}
			n.recordEvent("partition", "⚠ "+msg)
		}
		w.Msg = msg
		d.active[kind] = w
	}

	// 1. block rate (only once the node has been up for a full window)
	spacing := n.cfg.Params.TargetSpacing
	expected := float64(partitionWindow) / float64(spacing)
	got := n.blocksInWindow(now)
	p := poissonCDF(got, expected)
	set("slow-blocks", time.Since(n.started) > partitionWindow && p < partitionPValue,
		fmt.Sprintf("only %d blocks in the last %s (expected ~%.0f; probability of this with the normal hashrate: %.2g). Possible network partition or hashrate loss: require more confirmations.",
			got, partitionWindow, expected, p))

	// 2. sudden peer loss
	maxPeers := 0
	for _, s := range d.samples {
		maxPeers = max(maxPeers, s.peers)
	}
	drop := maxPeers >= 4 && float64(peers) <= float64(maxPeers)*(1-peerDropFraction)
	set("peer-loss", drop,
		fmt.Sprintf("connections dropped from %d to %d in the last %s: part of the network may have become unreachable.", maxPeers, peers, peerDropWindow))

	out := []Warning{}
	for _, w := range d.active { // includes "heavier-external-chain" (beacon.go)
		out = append(out, w)
	}
	return out
}
