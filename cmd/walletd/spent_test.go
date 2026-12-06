package main

import "testing"

func TestSpentMemoryIsSharedAndNeverAutoReleased(t *testing.T) {
	dir := t.TempDir()
	a, b := newSpentMemory(dir), newSpentMemory(dir) // duas carteiras, mesmo diretório
	a.Reserve("william", "tx1", []string{"op1", "op2"})
	if r := b.All(); r["op1"].TxID != "tx1" || r["op2"].Account != "william" {
		t.Fatalf("a outra carteira deveria ver a reserva: %+v", r)
	}
	b.Reserve("william", "tx2", []string{"op3"})
	if len(a.All()) != 3 {
		t.Fatal("reservas de carteiras diferentes devem se somar, não se sobrescrever")
	}
	if n := a.Abandon("tx1"); n != 2 || len(b.All()) != 1 {
		t.Fatal("só abandonar explicitamente libera a reserva")
	}
}
