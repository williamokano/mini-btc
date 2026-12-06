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
	n.Stop() // writes the mempool

	again := nodeWithDir(t, dir, "disk")
	defer again.Stop()
	if !again.Mempool.Has(tx.ID()) {
		t.Fatal("in disk mode the pending tx should survive the restart")
	}

	mem := nodeWithDir(t, t.TempDir(), "memory")
	defer mem.Stop()
	if mem.Mempool.Len() != 0 {
		t.Fatal("in memory mode the mempool starts empty")
	}
}

func TestMempoolDiskNeedsDataDir(t *testing.T) {
	if _, err := New(Config{Params: core.TestParams, Mempool: "disk"}); err == nil {
		t.Fatal("-mempool disk without -datadir should fail")
	}
	if _, err := New(Config{Params: core.TestParams, Mempool: "redis"}); err == nil {
		t.Fatal("an unknown mode should fail")
	}
}

// Copying the datadir "hot" (no Stop, no checkpoint) is like pulling the
// plug: whatever already went through the group commit must be recovered from the WAL.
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
	time.Sleep(50 * time.Millisecond) // past the group commit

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
		t.Fatal("the tx should be recovered from the WAL after the 'power loss'")
	}
}
