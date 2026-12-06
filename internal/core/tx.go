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

// UTXO model (sections 2 and 9 of the paper): a transaction consumes unspent
// outputs of earlier transactions and creates new outputs. There are no
// "accounts" or "balances" in the protocol; a balance is just the sum of the
// UTXOs a key can spend.

// MaxMoney: total coin supply limit (sanity check against overflow).
const MaxMoney = 21_000_000 * Coin

// OutPoint points to a specific output: (txid, index).
type OutPoint struct {
	TxID  Hash   `json:"txid"`
	Index uint32 `json:"index"`
}

func (o OutPoint) String() string { return fmt.Sprintf("%s:%d", o.TxID.Short(), o.Index) }

// coinbaseIndex marks the coinbase's "dummy" input (it creates new coins).
const coinbaseIndex = math.MaxUint32

type TxIn struct {
	Prev   OutPoint `json:"prev"`
	PubKey Bytes    `json:"pubkey,omitempty"` // Ed25519 public key that proves ownership
	Sig    Bytes    `json:"sig,omitempty"`    // signature (in the coinbase: free-form data + height)
}

type TxOut struct {
	Value   int64  `json:"value"`   // in satoshis
	Address string `json:"address"` // hex(SHA256(pubkey)[:20])
}

type Tx struct {
	Version uint32  `json:"version"`
	Inputs  []TxIn  `json:"inputs"`
	Outputs []TxOut `json:"outputs"`
}

// AddressFromPubKey: the address is the hash of the public key, like Bitcoin's
// P2PKH (which uses RIPEMD160(SHA256(pk))). The key is only revealed when spending.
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

// serialize produces deterministic bytes. withSigs=false yields the message that
// gets signed (SIGHASH_ALL: commits to every input and output).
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

// ID is the hash of the full transaction.
func (tx *Tx) ID() Hash { return DoubleSHA256(tx.serialize(true)) }

// SigHash is what each input signs.
func (tx *Tx) SigHash() Hash { return DoubleSHA256(tx.serialize(false)) }

// Size is the approximate size in bytes (used to prioritize by fee/byte).
func (tx *Tx) Size() int { return len(tx.serialize(true)) }

// NewCoinbase creates the transaction that pays the subsidy + fees to the miner.
// The height is embedded in the data (like BIP34), guaranteeing unique txids.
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

// CoinbaseHeight extracts the height recorded in the coinbase.
func (tx *Tx) CoinbaseHeight() (int64, error) {
	if !tx.IsCoinbase() || len(tx.Inputs[0].Sig) < 8 {
		return 0, errors.New("coinbase without height")
	}
	return int64(binary.BigEndian.Uint64(tx.Inputs[0].Sig[:8])), nil
}

// CheckSanity: checks that do not depend on chain state.
func (tx *Tx) CheckSanity() error {
	if len(tx.Inputs) == 0 || len(tx.Outputs) == 0 {
		return errors.New("tx without inputs or outputs")
	}
	var total int64
	for _, out := range tx.Outputs {
		if out.Value <= 0 || out.Value > MaxMoney {
			return fmt.Errorf("invalid output value: %d", out.Value)
		}
		total += out.Value
		if total > MaxMoney {
			return errors.New("sum of outputs exceeds the maximum")
		}
		if !ValidAddress(out.Address) {
			return fmt.Errorf("invalid address: %q", out.Address)
		}
	}
	if tx.IsCoinbase() {
		if l := len(tx.Inputs[0].Sig); l < 8 || l > 100 {
			return errors.New("coinbase data has invalid size")
		}
		return nil
	}
	seen := make(map[OutPoint]bool, len(tx.Inputs))
	for _, in := range tx.Inputs {
		if in.Prev.TxID.IsZero() {
			return errors.New("null input outside the coinbase")
		}
		if seen[in.Prev] {
			return errors.New("duplicate input (double spend within the tx)")
		}
		seen[in.Prev] = true
		if len(in.PubKey) != ed25519.PublicKeySize || len(in.Sig) != ed25519.SignatureSize {
			return errors.New("key or signature has invalid size")
		}
	}
	return nil
}

// VerifyInput checks that input i proves ownership of the spent output.
func (tx *Tx) VerifyInput(i int, spent TxOut, sigHash Hash) error {
	in := tx.Inputs[i]
	if AddressFromPubKey(in.PubKey) != spent.Address {
		return fmt.Errorf("input %d: public key does not match the address", i)
	}
	if !ed25519.Verify(ed25519.PublicKey(in.PubKey), sigHash[:], in.Sig) {
		return fmt.Errorf("input %d: invalid signature", i)
	}
	return nil
}
