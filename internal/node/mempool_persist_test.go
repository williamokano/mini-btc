package node

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"minibtc/internal/core"
	"minibtc/internal/wallet"
)

func nodeWithDir(t *testing.T, dir, mode string) *Node {
	t.Helper()
	n, err := New(Config{Name: "p", P2PListen: "127.0.0.1:0", Params: core.TestParams, DataDir: dir, Mempool: mode,
		Logf: log.New(io.Discard, "", 0).Printf})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMempoolSurvivesRestartInDiskMode(t *testing.T) {
	dir := t.TempDir()
	alice, _ := wallet.New("alice")
	n := nodeWithDir(t, dir, "disk")
	mineOn(t, n, alice.Address, 1+int(core.TestParams.CoinbaseMaturity))
	tx, err := wallet.BuildTx(alice, n.Chain.UtxosFor(alice.Address), alice.Address, core.Coin, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.SubmitTx(tx); err != nil {
		t.Fatal(err)
	}
	n.Stop() // grava a mempool

	again := nodeWithDir(t, dir, "disk")
	defer again.Stop()
	if !again.Mempool.Has(tx.ID()) {
		t.Fatal("no modo disk a tx pendente deveria sobreviver ao reinício")
	}

	mem := nodeWithDir(t, t.TempDir(), "memory")
	defer mem.Stop()
	if mem.Mempool.Len() != 0 {
		t.Fatal("no modo memory a mempool começa vazia")
	}
}

func TestMempoolDiskNeedsDataDir(t *testing.T) {
	if _, err := New(Config{Params: core.TestParams, Mempool: "disk"}); err == nil {
		t.Fatal("-mempool disk sem -datadir deveria falhar")
	}
	if _, err := New(Config{Params: core.TestParams, Mempool: "redis"}); err == nil {
		t.Fatal("modo desconhecido deveria falhar")
	}
}

// Copiar o datadir "a quente" (sem Stop, sem checkpoint) equivale a puxar a
// tomada: o que já passou pelo group commit tem de ser recuperado do WAL.
func TestMempoolRecoveredFromWALAfterPowerLoss(t *testing.T) {
	dir := t.TempDir()
	alice, _ := wallet.New("alice")
	n, err := New(Config{Name: "p", P2PListen: "127.0.0.1:0", Params: core.TestParams, DataDir: dir, Mempool: "disk",
		MempoolFsync: 10 * time.Millisecond, Logf: log.New(io.Discard, "", 0).Printf})
	if err != nil {
		t.Fatal(err)
	}
	n.Start()
	defer n.Stop()
	mineOn(t, n, alice.Address, 1+int(core.TestParams.CoinbaseMaturity))
	tx, _ := wallet.BuildTx(alice, n.Chain.UtxosFor(alice.Address), alice.Address, core.Coin, 1000)
	if _, err := n.SubmitTx(tx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // passa do group commit

	crash := t.TempDir()
	for _, name := range []string{"blocks.jsonl", "mempool.jsonl", "mempool.wal"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(crash, name), data, 0o644)
	}
	again := nodeWithDir(t, crash, "disk")
	defer again.Stop()
	if !again.Mempool.Has(tx.ID()) {
		t.Fatal("a tx deveria ser recuperada do WAL após a 'queda de energia'")
	}
}
