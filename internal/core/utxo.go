package core

import (
	"errors"
	"fmt"
)

// UtxoEntry é uma saída ainda não gasta, com metadados para regras de consenso.
type UtxoEntry struct {
	Out      TxOut `json:"out"`
	Height   int64 `json:"height"`
	Coinbase bool  `json:"coinbase"`
}

// UtxoSet é o "estado" do Bitcoin: tudo que pode ser gasto agora.
type UtxoSet map[OutPoint]UtxoEntry

type spentOutput struct {
	op    OutPoint
	entry UtxoEntry
}

// blockUndo guarda o necessário para DESFAZER um bloco durante uma reorg
// (o Bitcoin Core guarda isso nos arquivos rev*.dat).
type blockUndo struct {
	spent   []spentOutput
	created []OutPoint
}

// connectBlock valida todas as transações do bloco contra o UTXO set e, só se
// TUDO estiver correto, aplica as mudanças. Em caso de erro, utxo fica intacto.
func connectBlock(utxo UtxoSet, b *Block, height int64, p *Params) (*blockUndo, error) {
	cbHeight, err := b.Txs[0].CoinbaseHeight()
	if err != nil || cbHeight != height {
		return nil, fmt.Errorf("altura na coinbase (%d) difere da altura do bloco (%d)", cbHeight, height)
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
					return nil, fmt.Errorf("tx %s: entrada %s inexistente ou já gasta (gasto duplo?)", id.Short(), input.Prev)
				}
				if e.Coinbase && height-e.Height < p.CoinbaseMaturity {
					return nil, fmt.Errorf("tx %s: gasta coinbase imatura", id.Short())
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
				return nil, fmt.Errorf("tx %s: saídas (%d) maiores que entradas (%d)", id.Short(), out, in)
			}
			fees += in - out
		}
		for k, o := range tx.Outputs {
			op := OutPoint{TxID: id, Index: uint32(k)}
			if _, exists := lookup(op); exists {
				return nil, fmt.Errorf("txid duplicado %s (BIP30)", id.Short())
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
		return nil, fmt.Errorf("coinbase paga %d, máximo permitido %d (subsídio+taxas)", cbOut, max)
	}

	// Commit: só chegamos aqui se o bloco inteiro é válido.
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
		return errors.New("sem dados de undo")
	}
	for _, op := range undo.created {
		delete(utxo, op)
	}
	for _, s := range undo.spent {
		utxo[s.op] = s.entry
	}
	return nil
}
