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

// BeaconSummary é o resumo leve (~1,5 KB) que cada nó publica no canal
// secundário: o suficiente para outro nó saber se está atrás, desde quando
// (ponto de divergência, via locator) e verificar que o anúncio custou PoW.
type BeaconSummary struct {
	Network   string           `json:"network"`
	NodeID    string           `json:"nodeId"`
	Name      string           `json:"name"`
	Height    int64            `json:"height"`
	Work      string           `json:"work"`
	TipHeader core.BlockHeader `json:"tipHeader"` // 84 bytes: prova de trabalho da ponta
	Locator   []core.Hash      `json:"locator"`   // O(log n) hashes: acha o ponto de divergência
	Received  int64            `json:"received,omitempty"`
}

var beaconInterval = 10 * time.Second // variável para os testes

const beaconPersist = 2 // rodadas seguidas vendo a cadeia maior antes de alertar

func (n *Node) beaconLoop(url string) {
	api := client.New(url)
	streak := 0
	for range time.Tick(beaconInterval) {
		tip := n.Chain.Tip()
		tipBlock := n.Chain.GetBlock(tip.Hash)
		me := BeaconSummary{Network: n.cfg.Params.NetworkID, NodeID: n.P2P.NodeID(), Name: n.cfg.Name,
			Height: tip.Height, Work: tip.Work.String(), TipHeader: tipBlock.Header, Locator: n.Chain.Locator()}
		if err := api.Post("/announce", me, nil); err != nil {
			continue // canal secundário fora do ar: sem alerta (e sem falso positivo)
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

// evaluateBeacon procura um anúncio VERIFICADO de cadeia mais pesada que este
// nó não conhece, e explica: quanto mais pesada, desde quando divergimos e
// por que provavelmente não a recebemos pelo P2P.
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
			continue // anúncio sem PoW válido: ignorado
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
	return fmt.Sprintf("o canal secundário mostra uma cadeia %.2f%% mais pesada (altura %d, anunciada por %s) que este nó NÃO recebe pelo P2P. "+
		"As cadeias divergem desde a altura %d: os últimos %d bloco(s) deste nó, e as transações confirmadas só neles, serão revertidos quando a rede se reconectar. Motivo provável: %s",
		p*100, best.Height, strings.Join(names, ", "), fork, tip.Height-fork, n.reachabilityHint(best)), true
}

func verifyHeader(s *BeaconSummary, p *core.Params) error {
	target := core.CompactToBig(s.TipHeader.Bits)
	if target.Sign() <= 0 || target.Cmp(p.PowLimit) > 0 || core.HashToBig(s.TipHeader.Hash()).Cmp(target) > 0 {
		return errors.New("cabeçalho anunciado sem proof-of-work válido")
	}
	return nil
}

// reachabilityHint olha o AddrBook: conhecemos endereços de outros grupos de
// rede e as conexões falham (sem rota), ou nem os conhecemos (descoberta)?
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
		return fmt.Sprintf("este nó conhece %d endereço(s) em outros grupos de rede (%s), mas as conexões falham: não há rota TCP até eles (partição de rede).",
			failing, strings.Join(gs, ", "))
	}
	return "este nó não conhece nenhum endereço fora do seu grupo de rede: falha de descoberta ou isolamento total."
}

func (d *partitionDetector) setExternal(n *Node, on bool, msg string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active == nil {
		d.active, d.notified = map[string]Warning{}, map[string]bool{}
	}
	const kind = "cadeia-maior-externa"
	if !on {
		if _, was := d.active[kind]; was {
			n.recordEvent("partition", "alerta encerrado: "+kind)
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
