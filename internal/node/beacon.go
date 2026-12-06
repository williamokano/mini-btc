package node

import (
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"minibtc/internal/client"
	"minibtc/internal/core"
	"minibtc/internal/p2p"
)

// BeaconSummary is the lightweight summary (~1.5 KB) each node publishes on the
// secondary channel: enough for another node to tell whether it is behind, since
// when (divergence point, via the locator), and to verify the announcement cost PoW.
type BeaconSummary struct {
	Network   string           `json:"network"`
	NodeID    string           `json:"nodeId"`
	Name      string           `json:"name"`
	Height    int64            `json:"height"`
	Work      string           `json:"work"`
	TipHeader core.BlockHeader `json:"tipHeader"` // 84 bytes: proof of work of the tip
	Locator   []core.Hash      `json:"locator"`   // O(log n) hashes: finds the divergence point
	Received  int64            `json:"received,omitempty"`
}

var beaconInterval = 10 * time.Second // variable so tests can override it

const beaconPersist = 2 // consecutive rounds seeing the heavier chain before warning

func (n *Node) beaconLoop(url string) {
	api := client.New(url)
	streak := 0
	for range time.Tick(beaconInterval) {
		tip := n.Chain.Tip()
		tipBlock := n.Chain.GetBlock(tip.Hash)
		me := BeaconSummary{Network: n.cfg.Params.NetworkID, NodeID: n.P2P.NodeID(), Name: n.cfg.Name,
			Height: tip.Height, Work: tip.Work.String(), TipHeader: tipBlock.Header, Locator: n.Chain.Locator()}
		if err := api.Post("/announce", me, nil); err != nil {
			continue // secondary channel down: no warning (and no false positive)
		}
		var others []BeaconSummary
		if err := api.Get("/summaries?network="+me.Network, &others); err != nil {
			continue
		}
		msg, behind := n.evaluateBeacon(others)
		if behind {
			streak++
		} else {
			streak = 0
		}
		n.partition.setExternal(n, streak >= beaconPersist, msg)
	}
}

// evaluateBeacon looks for a VERIFIED announcement of a heavier chain this node
// does not know about, and explains: how much heavier, since when we diverged,
// and why we probably are not receiving it over P2P.
func (n *Node) evaluateBeacon(others []BeaconSummary) (string, bool) {
	tip := n.Chain.Tip()
	var best *BeaconSummary
	bestWork := new(big.Int).Set(tip.Work)
	var names []string
	for i := range others {
		s := &others[i]
		if s.NodeID == n.P2P.NodeID() {
			continue
		}
		w, ok := new(big.Int).SetString(s.Work, 10)
		if !ok || w.Cmp(tip.Work) <= 0 || n.Chain.HasBlock(s.TipHeader.Hash()) {
			continue
		}
		if err := verifyHeader(s, n.cfg.Params); err != nil {
			continue // announcement without valid PoW: ignored
		}
		names = append(names, s.Name)
		if w.Cmp(bestWork) > 0 {
			best, bestWork = s, w
		}
	}
	if best == nil {
		return "", false
	}
	fork := int64(0)
	for _, h := range best.Locator {
		if active, height := n.Chain.IsActiveBlock(h); active {
			fork = height
			break
		}
	}
	pct := new(big.Float).Quo(new(big.Float).SetInt(new(big.Int).Sub(bestWork, tip.Work)), new(big.Float).SetInt(tip.Work))
	p, _ := pct.Float64()
	sort.Strings(names)
	return fmt.Sprintf("the secondary channel shows a chain %.2f%% heavier (height %d, announced by %s) that this node is NOT receiving over P2P. "+
		"The chains diverge since height %d: this node's last %d block(s), and the transactions confirmed only in them, will be reverted when the network reconnects. Likely cause: %s",
		p*100, best.Height, strings.Join(names, ", "), fork, tip.Height-fork, n.reachabilityHint(best)), true
}

func verifyHeader(s *BeaconSummary, p *core.Params) error {
	target := core.CompactToBig(s.TipHeader.Bits)
	if target.Sign() <= 0 || target.Cmp(p.PowLimit) > 0 || core.HashToBig(s.TipHeader.Hash()).Cmp(target) > 0 {
		return errors.New("announced header has no valid proof-of-work")
	}
	return nil
}

// reachabilityHint looks at the AddrBook: do we know addresses in other network
// groups whose connections fail (no route), or do we not know them at all (discovery)?
func (n *Node) reachabilityHint(_ *BeaconSummary) string {
	myGroups := map[string]bool{}
	for _, p := range n.P2P.PeerInfos() {
		myGroups[p2p.NetGroup(p.Addr)] = true
	}
	failing, groups := 0, map[string]bool{}
	for _, a := range n.P2P.Book().All() {
		g := p2p.NetGroup(a.Addr)
		if myGroups[g] || a.Self {
			continue
		}
		if a.Attempts > 0 && a.LastSuccess.Before(a.LastAttempt) {
			failing++
			groups[g] = true
		}
	}
	if failing > 0 {
		var gs []string
		for g := range groups {
			gs = append(gs, g+".x.x")
		}
		sort.Strings(gs)
		return fmt.Sprintf("this node knows %d address(es) in other network groups (%s), but connections fail: there is no TCP route to them (network partition).",
			failing, strings.Join(gs, ", "))
	}
	return "this node knows no address outside its own network group: discovery failure or total isolation."
}

func (d *partitionDetector) setExternal(n *Node, on bool, msg string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active == nil {
		d.active, d.notified = map[string]Warning{}, map[string]bool{}
	}
	const kind = "heavier-external-chain"
	if !on {
		if _, was := d.active[kind]; was {
			n.recordEvent("partition", "warning cleared: "+kind)
			delete(d.active, kind)
		}
		return
	}
	w, was := d.active[kind]
	if !was {
		w = Warning{Kind: kind, Since: time.Now().Unix()}
		n.recordEvent("partition", "⚠ "+msg)
	}
	w.Msg = msg
	d.active[kind] = w
}
