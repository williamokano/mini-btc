package core

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestWALRecoversAfterCrash(t *testing.T) {
	a := newKey(t, 1)
	c, b1 := matureChain(t, a)
	dir := t.TempDir()
	wal, err := OpenMempoolWAL(dir, 0) // fsync a cada registro
	if err != nil {
		t.Fatal(err)
	}
	mp := NewMempool(c)
	mp.SetJournal(wal)
	parent := spendOut(a, b1.Txs[0], 0, a.addr, 1000)
	child := spendOut(a, parent, 0, a.addr, 1000)
	b2 := c.BlockAtHeight(2)
	other := spendOut(a, b2.Txs[0], 0, a.addr, 1000)
	for _, tx := range []*Tx{parent, child, other} {
		if _, err := mp.Add(tx); err != nil {
			t.Fatal(err)
		}
	}
	before := wal.Records()
	tip := c.Tip()
	blk := mine(t, c, tip.Hash, tip.Height+1, a.addr, ts(tip.Height+1), parent)
	mp.Update(mustProcess(t, c, blk))
	if d := wal.Records() - before; d != 1 {
		t.Fatalf("um bloco deveria gerar só o 'del' do pai no WAL, gerou %d registros", d)
	}
	// "queda de energia": sem checkpoint, sem Close.
	saved, replayed, err := LoadMempoolState(dir)
	if err != nil || replayed != 4 {
		t.Fatalf("replay: %d registros, err %v", replayed, err)
	}
	ids := map[Hash]bool{}
	for _, s := range saved {
		ids[s.Tx.ID()] = true
	}
	if ids[parent.ID()] || !ids[child.ID()] || !ids[other.ID()] {
		t.Fatalf("estado recuperado errado: %v", ids)
	}
	fresh := NewMempool(c)
	if n, _ := fresh.Restore(saved); n != 2 {
		t.Fatalf("deveriam voltar 2 tx, voltaram %d", n)
	}
}

func TestWALCheckpointWithConcurrentWrites(t *testing.T) {
	dir := t.TempDir()
	wal, _ := OpenMempoolWAL(dir, 5*time.Millisecond)
	var mu sync.Mutex
	state := map[Hash]SavedTx{}
	record := func(i int) {
		tx := NewCoinbase(int64(i), nil, []TxOut{{Value: 1, Address: "0000000000000000000000000000000000000000"}})
		mu.Lock()
		state[tx.ID()] = SavedTx{Tx: tx}
		mu.Unlock()
		wal.RecordAdd(tx, time.Now())
	}
	snapshot := func() []SavedTx {
		mu.Lock()
		defer mu.Unlock()
		out := []SavedTx{}
		for _, s := range state {
			out = append(out, s)
		}
		return out
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			record(i)
		}
	}()
	for i := 0; i < 5; i++ {
		if err := wal.Checkpoint(snapshot); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	wal.Close()
	saved, _, err := LoadMempoolState(dir)
	if err != nil || len(saved) != 2000 {
		t.Fatalf("esperava 2000 tx após checkpoints concorrentes, veio %d (%v)", len(saved), err)
	}
}

func TestWALTruncatedTailIsIgnored(t *testing.T) {
	dir := t.TempDir()
	wal, _ := OpenMempoolWAL(dir, 0)
	tx := NewCoinbase(1, nil, []TxOut{{Value: 1, Address: "0000000000000000000000000000000000000000"}})
	wal.RecordAdd(tx, time.Now())
	wal.Close()
	f, _ := os.OpenFile(filepath.Join(dir, "mempool.wal"), os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString(`{"op":"add","tx":{"vers`) // queda no meio de uma escrita
	f.Close()
	saved, _, err := LoadMempoolState(dir)
	if err != nil || len(saved) != 1 {
		t.Fatalf("linha cortada deveria ser ignorada: %d %v", len(saved), err)
	}
}
