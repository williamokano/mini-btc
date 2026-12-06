package node

import (
	"math"
	"testing"
)

func TestPoissonCDF(t *testing.T) {
	// P(X<=30 | λ=30) ~ 0.548 ; P(X<=10 | λ=30) ~ 7.1e-5 (partition with 1/3 of the hashrate)
	if p := poissonCDF(30, 30); math.Abs(p-0.548) > 0.01 {
		t.Fatalf("P(X<=30|30) = %v", p)
	}
	if p := poissonCDF(10, 30); p > partitionPValue {
		t.Fatalf("1/3 of the expected blocks should trigger the warning: p=%v", p)
	}
	if p := poissonCDF(22, 30); p < partitionPValue {
		t.Fatalf("normal variation should not trigger: p=%v", p)
	}
}

func TestPeerDropWarning(t *testing.T) {
	n := newTestNode(t, "x")
	// simulate a history with 8 peers and a drop to 2
	n.partition.samples = []peerSample{{n.started, 8}}
	ws := n.Warnings() // there are now 0 real peers
	found := false
	for _, w := range ws {
		if w.Kind == "peer-loss" {
			found = true
		}
	}
	if !found {
		t.Fatalf("a drop from 8 to 0 peers should raise a warning: %+v", ws)
	}
	n.partition.samples = nil
	for _, w := range n.Warnings() {
		if w.Kind == "peer-loss" {
			t.Fatal("with no recent drop, the warning should clear")
		}
	}
}
