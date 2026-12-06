package core

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
)

// Modelo UTXO (seção 2 e 9 do paper): uma transação consome saídas não gastas
// de transações anteriores e cria novas saídas. Não existem "contas" nem
// "saldos" no protocolo; saldo é só a soma das UTXOs que uma chave pode gastar.

// MaxMoney: limite total de moedas (sanidade contra overflow).
const MaxMoney = 21_000_000 * Coin

// OutPoint aponta para uma saída específica: (txid, índice).
type OutPoint struct {
	TxID  Hash   `json:"txid"`
	Index uint32 `json:"index"`
}

func (o OutPoint) String() string { return fmt.Sprintf("%s:%d", o.TxID.Short(), o.Index) }

// coinbaseIndex marca a entrada "fictícia" da coinbase (cria moeda nova).
const coinbaseIndex = math.MaxUint32

type TxIn struct {
	Prev   OutPoint `json:"prev"`
	PubKey Bytes    `json:"pubkey,omitempty"` // chave pública Ed25519 que prova a posse
	Sig    Bytes    `json:"sig,omitempty"`    // assinatura (na coinbase: dados livres + altura)
}

type TxOut struct {
	Value   int64  `json:"value"`   // em satoshis
	Address string `json:"address"` // hex(SHA256(pubkey)[:20])
}

type Tx struct {
	Version uint32  `json:"version"`
	Inputs  []TxIn  `json:"inputs"`
	Outputs []TxOut `json:"outputs"`
}

// AddressFromPubKey: o endereço é o hash da chave pública, como o P2PKH do
// Bitcoin (que usa RIPEMD160(SHA256(pk))). Só revelamos a chave ao gastar.
func AddressFromPubKey(pub []byte) string {
	h := sha256.Sum256(pub)
	return hex.EncodeToString(h[:20])
}

func ValidAddress(a string) bool {
	b, err := hex.DecodeString(a)
	return err == nil && len(b) == 20
}

func (tx *Tx) IsCoinbase() bool {
	return len(tx.Inputs) == 1 && tx.Inputs[0].Prev.TxID.IsZero() && tx.Inputs[0].Prev.Index == coinbaseIndex
}

func writeVarBytes(buf *bytes.Buffer, b []byte) {
	binary.Write(buf, binary.BigEndian, uint32(len(b)))
	buf.Write(b)
}

// serialize gera bytes determinísticos. withSigs=false produz a mensagem que
// é assinada (SIGHASH_ALL: compromete todas as entradas e saídas).
func (tx *Tx) serialize(withSigs bool) []byte {
	var buf bytes.Buffer
	binary.Write(&buf, binary.BigEndian, tx.Version)
	binary.Write(&buf, binary.BigEndian, uint32(len(tx.Inputs)))
	for _, in := range tx.Inputs {
		buf.Write(in.Prev.TxID[:])
		binary.Write(&buf, binary.BigEndian, in.Prev.Index)
		writeVarBytes(&buf, in.PubKey)
		if withSigs {
			writeVarBytes(&buf, in.Sig)
		}
	}
	binary.Write(&buf, binary.BigEndian, uint32(len(tx.Outputs)))
	for _, out := range tx.Outputs {
		binary.Write(&buf, binary.BigEndian, out.Value)
		writeVarBytes(&buf, []byte(out.Address))
	}
	return buf.Bytes()
}

// ID é o hash da transação completa.
func (tx *Tx) ID() Hash { return DoubleSHA256(tx.serialize(true)) }

// SigHash é o que cada entrada assina.
func (tx *Tx) SigHash() Hash { return DoubleSHA256(tx.serialize(false)) }

// Size aproximado em bytes (usado para priorizar por taxa/byte).
func (tx *Tx) Size() int { return len(tx.serialize(true)) }

// NewCoinbase cria a transação que paga o subsídio + taxas ao minerador.
// A altura vai embutida nos dados (como o BIP34), garantindo txids únicos.
func NewCoinbase(height int64, extra []byte, outputs []TxOut) *Tx {
	data := make([]byte, 8, 8+len(extra))
	binary.BigEndian.PutUint64(data, uint64(height))
	data = append(data, extra...)
	return &Tx{
		Version: 1,
		Inputs:  []TxIn{{Prev: OutPoint{Index: coinbaseIndex}, Sig: data}},
		Outputs: outputs,
	}
}

// CoinbaseHeight extrai a altura gravada na coinbase.
func (tx *Tx) CoinbaseHeight() (int64, error) {
	if !tx.IsCoinbase() || len(tx.Inputs[0].Sig) < 8 {
		return 0, errors.New("coinbase sem altura")
	}
	return int64(binary.BigEndian.Uint64(tx.Inputs[0].Sig[:8])), nil
}

// CheckSanity: validações que não dependem do estado da cadeia.
func (tx *Tx) CheckSanity() error {
	if len(tx.Inputs) == 0 || len(tx.Outputs) == 0 {
		return errors.New("tx sem entradas ou saídas")
	}
	var total int64
	for _, out := range tx.Outputs {
		if out.Value <= 0 || out.Value > MaxMoney {
			return fmt.Errorf("valor de saída inválido: %d", out.Value)
		}
		total += out.Value
		if total > MaxMoney {
			return errors.New("soma das saídas excede o máximo")
		}
		if !ValidAddress(out.Address) {
			return fmt.Errorf("endereço inválido: %q", out.Address)
		}
	}
	if tx.IsCoinbase() {
		if l := len(tx.Inputs[0].Sig); l < 8 || l > 100 {
			return errors.New("dados da coinbase com tamanho inválido")
		}
		return nil
	}
	seen := make(map[OutPoint]bool, len(tx.Inputs))
	for _, in := range tx.Inputs {
		if in.Prev.TxID.IsZero() {
			return errors.New("entrada nula fora da coinbase")
		}
		if seen[in.Prev] {
			return errors.New("entrada duplicada (gasto duplo dentro da tx)")
		}
		seen[in.Prev] = true
		if len(in.PubKey) != ed25519.PublicKeySize || len(in.Sig) != ed25519.SignatureSize {
			return errors.New("chave ou assinatura com tamanho inválido")
		}
	}
	return nil
}

// VerifyInput confere que a entrada i prova a posse da saída gasta.
func (tx *Tx) VerifyInput(i int, spent TxOut, sigHash Hash) error {
	in := tx.Inputs[i]
	if AddressFromPubKey(in.PubKey) != spent.Address {
		return fmt.Errorf("entrada %d: chave pública não corresponde ao endereço", i)
	}
	if !ed25519.Verify(ed25519.PublicKey(in.PubKey), sigHash[:], in.Sig) {
		return fmt.Errorf("entrada %d: assinatura inválida", i)
	}
	return nil
}
