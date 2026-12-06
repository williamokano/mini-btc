package node

import (
	"fmt"
	"math"
	"sync"
	"time"
)

// Detector de partição: o nó NÃO consegue saber se existe outra parte da
// rede minerando em paralelo, mas consegue ver sintomas. Quem recebe
// pagamentos usa isso para exigir mais confirmações ou suspender entregas
// (a proteção contra um pagador malicioso tem de ficar com quem recebe).
//
// Sinais:
//  1. taxa de blocos improvavelmente baixa (teste de Poisson), como o antigo
//     PartitionCheck do Bitcoin Core: com 1/3 do hashrate, saem ~1/3 dos blocos;
//  2. perda brusca de peers: metade ou mais das conexões sumiu em 2 minutos.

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

// poissonCDF = P(X <= k) para X ~ Poisson(lambda).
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

// blocksInWindow conta blocos da cadeia ativa com timestamp na janela.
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

// Warnings avalia os sinais e devolve os alertas ativos.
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
				n.recordEvent("partition", "alerta encerrado: "+kind)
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

	// 1. taxa de blocos (só depois de o nó estar de pé há uma janela inteira)
	spacing := n.cfg.Params.TargetSpacing
	expected := float64(partitionWindow) / float64(spacing)
	got := n.blocksInWindow(now)
	p := poissonCDF(got, expected)
	set("blocos-lentos", time.Since(n.started) > partitionWindow && p < partitionPValue,
		fmt.Sprintf("só %d blocos nos últimos %s (esperado ~%.0f; chance de isso ocorrer com o hashrate normal: %.2g). Possível partição da rede ou perda de hashrate: exija mais confirmações.",
			got, partitionWindow, expected, p))

	// 2. perda brusca de peers
	maxPeers := 0
	for _, s := range d.samples {
		maxPeers = max(maxPeers, s.peers)
	}
	drop := maxPeers >= 4 && float64(peers) <= float64(maxPeers)*(1-peerDropFraction)
	set("perda-de-peers", drop,
		fmt.Sprintf("conexões caíram de %d para %d nos últimos %s: parte da rede pode ter ficado inacessível.", maxPeers, peers, peerDropWindow))

	out := []Warning{}
	for _, w := range d.active { // inclui "cadeia-maior-externa" (beacon.go)
		out = append(out, w)
	}
	return out
}
