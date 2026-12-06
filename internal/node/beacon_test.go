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
	small, big := newTestNode(t, "pequena"), newTestNode(t, "grande")
	mineOn(t, small, m.Address, 3) // sem conexão P2P entre elas: partição
	mineOn(t, big, m.Address, 6)
	go small.beaconLoop(srv.URL)
	go big.beaconLoop(srv.URL)

	waitFor(t, "alerta na partição menor", func() bool {
		for _, w := range small.Warnings() {
			if w.Kind == "cadeia-maior-externa" && strings.Contains(w.Msg, "grande") && strings.Contains(w.Msg, "divergem desde a altura 0") {
				return true
			}
		}
		return false
	})
	for _, w := range big.Warnings() {
		if w.Kind == "cadeia-maior-externa" {
			t.Fatal("a partição maior não deveria alertar")
		}
	}
	// Reconectadas, o alerta some (a menor reorganiza e passa a conhecer a ponta).
	small.P2P.AddNode(big.P2P.Addr())
	waitFor(t, "alerta encerrado após reconexão", func() bool {
		for _, w := range small.Warnings() {
			if w.Kind == "cadeia-maior-externa" {
				return false
			}
		}
		return small.Tip().Hash == big.Tip().Hash
	})
}

func TestBeaconRejectsForgedHeader(t *testing.T) {
	n := newTestNode(t, "x")
	s := BeaconSummary{NodeID: "falso", Name: "mentiroso", Height: 999, Work: "999999999999999999999999"}
	s.TipHeader.Bits = 0x207fffff // target fora do limite
	if _, behind := n.evaluateBeacon([]BeaconSummary{s}); behind {
		t.Fatal("anúncio sem PoW válido não pode gerar alerta")
	}
}
