package node

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"minibtc/internal/wallet"
)

func TestBeaconWarnsTheLighterPartition(t *testing.T) {
	beaconInterval = 200 * time.Millisecond
	srv := httptest.NewServer(BeaconHandler(time.Minute))
	defer srv.Close()

	m, _ := wallet.New("m")
	small, big := newTestNode(t, "minority"), newTestNode(t, "majority")
	mineOn(t, small, m.Address, 3) // no P2P connection between them: partition
	mineOn(t, big, m.Address, 6)
	go small.beaconLoop(srv.URL)
	go big.beaconLoop(srv.URL)

	waitFor(t, "warning on the smaller partition", func() bool {
		for _, w := range small.Warnings() {
			if w.Kind == "heavier-external-chain" && strings.Contains(w.Msg, "majority") && strings.Contains(w.Msg, "diverge since height 0") {
				return true
			}
		}
		return false
	})
	for _, w := range big.Warnings() {
		if w.Kind == "heavier-external-chain" {
			t.Fatal("the larger partition should not warn")
		}
	}
	// Once reconnected, the warning goes away (the smaller one reorgs and learns the tip).
	small.P2P.AddNode(big.P2P.Addr())
	waitFor(t, "warning cleared after reconnection", func() bool {
		for _, w := range small.Warnings() {
			if w.Kind == "heavier-external-chain" {
				return false
			}
		}
		return small.Tip().Hash == big.Tip().Hash
	})
}

func TestBeaconRejectsForgedHeader(t *testing.T) {
	n := newTestNode(t, "x")
	s := BeaconSummary{NodeID: "fake", Name: "liar", Height: 999, Work: "999999999999999999999999"}
	s.TipHeader.Bits = 0x207fffff // target beyond the limit
	if _, behind := n.evaluateBeacon([]BeaconSummary{s}); behind {
		t.Fatal("an announcement without valid PoW must not raise a warning")
	}
}
