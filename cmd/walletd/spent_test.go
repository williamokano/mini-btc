package main

import "testing"

func TestSpentMemoryIsSharedAndNeverAutoReleased(t *testing.T) {
	dir := t.TempDir()
	a, b := newSpentMemory(dir), newSpentMemory(dir) // two wallets, same directory
	a.Reserve("william", "tx1", []string{"op1", "op2"})
	if r := b.All(); r["op1"].TxID != "tx1" || r["op2"].Account != "william" {
		t.Fatalf("the other wallet should see the reservation: %+v", r)
	}
	b.Reserve("william", "tx2", []string{"op3"})
	if len(a.All()) != 3 {
		t.Fatal("reservations from different wallets must add up, not overwrite each other")
	}
	if n := a.Abandon("tx1"); n != 2 || len(b.All()) != 1 {
		t.Fatal("only an explicit abandon releases the reservation")
	}
}
