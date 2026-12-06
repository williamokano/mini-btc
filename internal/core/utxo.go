package core

import (
	"errors"
	"fmt"
)

// UtxoEntry is a still-unspent output, with metadata for consensus rules.
type UtxoEntry struct {
	Out      TxOut `json:"out"`
	Height   int64 `json:"height"`
	Coinbase bool  `json:"coinbase"`
}

// UtxoSet is Bitcoin's "state": everything that can be spent right now.
type UtxoSet map[OutPoint]UtxoEntry

type spentOutput struct {
	op    OutPoint
	entry UtxoEntry
}

// blockUndo stores what is needed to UNDO a block during a reorg
// (Bitcoin Core keeps this in the rev*.dat files).
type blockUndo struct {
	spent   []spentOutput
	created []OutPoint
}

// connectBlock validates every transaction in the block against the UTXO set and,
// only if EVERYTHING is correct, applies the changes. On error, utxo is left intact.
func connectBlock(utxo UtxoSet, b *Block, height int64, p *Params) (*blockUndo, error) {
	cbHeight, err := b.Txs[0].CoinbaseHeight()
	if err != nil || cbHeight != height {
		return nil, fmt.Errorf("coinbase height (%d) differs from block height (%d)", cbHeight, height)
	}

	spentInBlock := map[OutPoint]bool{}
	created := map[OutPoint]UtxoEntry{}
	createdOrder := []OutPoint{}
	undo := &blockUndo{}
	lookup := func(op OutPoint) (UtxoEntry, bool) {
		if spentInBlock[op] {
			return UtxoEntry{}, false
		}
		if e, ok := created[op]; ok {
			return e, true
		}
		e, ok := utxo[op]
		return e, ok
	}

	var fees int64
	for i, tx := range b.Txs {
		id := tx.ID()
		if i > 0 {
			sigHash := tx.SigHash()
			var in, out int64
			for j, input := range tx.Inputs {
				e, ok := lookup(input.Prev)
				if !ok {
					return nil, fmt.Errorf("tx %s: input %s missing or already spent (double spend?)", id.Short(), input.Prev)
				}
				if e.Coinbase && height-e.Height < p.CoinbaseMaturity {
					return nil, fmt.Errorf("tx %s: spends immature coinbase", id.Short())
				}
				if err := tx.VerifyInput(j, e.Out, sigHash); err != nil {
					return nil, fmt.Errorf("tx %s: %w", id.Short(), err)
				}
				in += e.Out.Value
				spentInBlock[input.Prev] = true
				if _, fromThisBlock := created[input.Prev]; fromThisBlock {
					delete(created, input.Prev)
				} else {
					undo.spent = append(undo.spent, spentOutput{input.Prev, e})
				}
			}
			for _, o := range tx.Outputs {
				out += o.Value
			}
			if in < out {
				return nil, fmt.Errorf("tx %s: outputs (%d) exceed inputs (%d)", id.Short(), out, in)
			}
			fees += in - out
		}
		for k, o := range tx.Outputs {
			op := OutPoint{TxID: id, Index: uint32(k)}
			if _, exists := lookup(op); exists {
				return nil, fmt.Errorf("duplicate txid %s (BIP30)", id.Short())
			}
			created[op] = UtxoEntry{Out: o, Height: height, Coinbase: i == 0}
			createdOrder = append(createdOrder, op)
		}
	}

	var cbOut int64
	for _, o := range b.Txs[0].Outputs {
		cbOut += o.Value
	}
	if max := p.BlockSubsidy(height) + fees; cbOut > max {
		return nil, fmt.Errorf("coinbase pays %d, maximum allowed %d (subsidy+fees)", cbOut, max)
	}

	// Commit: we only get here if the whole block is valid.
	for _, s := range undo.spent {
		delete(utxo, s.op)
	}
	for _, op := range createdOrder {
		if e, ok := created[op]; ok {
			utxo[op] = e
			undo.created = append(undo.created, op)
		}
	}
	return undo, nil
}

func disconnectBlock(utxo UtxoSet, undo *blockUndo) error {
	if undo == nil {
		return errors.New("no undo data")
	}
	for _, op := range undo.created {
		delete(utxo, op)
	}
	for _, s := range undo.spent {
		utxo[s.op] = s.entry
	}
	return nil
}
