package node

import (
	"math"
	"testing"
)

func TestPoissonCDF(t *testing.T) {
	// P(X<=30 | λ=30) ~ 0.548 ; P(X<=10 | λ=30) ~ 7.1e-5 (partição com 1/3 do hashrate)
	if p := poissonCDF(30, 30); math.Abs(p-0.548) > 0.01 {
		t.Fatalf("P(X<=30|30) = %v", p)
	}
	if p := poissonCDF(10, 30); p > partitionPValue {
		t.Fatalf("1/3 dos blocos esperados deveria disparar o alerta: p=%v", p)
	}
	if p := poissonCDF(22, 30); p < partitionPValue {
		t.Fatalf("variação normal não deveria disparar: p=%v", p)
	}
}

func TestPeerDropWarning(t *testing.T) {
	n := newTestNode(t, "x")
	// simula histórico com 8 peers e queda para 2
	n.partition.samples = []peerSample{{n.started, 8}}
	ws := n.Warnings() // agora há 0 peers reais
	found := false
	for _, w := range ws {
		if w.Kind == "perda-de-peers" {
			found = true
		}
	}
	if !found {
		t.Fatalf("queda de 8 para 0 peers deveria gerar alerta: %+v", ws)
	}
	n.partition.samples = nil
	for _, w := range n.Warnings() {
		if w.Kind == "perda-de-peers" {
			t.Fatal("sem queda recente, o alerta deveria se encerrar")
		}
	}
}
