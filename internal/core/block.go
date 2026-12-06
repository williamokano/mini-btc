package core

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// BlockHeader: 84 bytes (Bitcoin's is 80; we use a 64-bit timestamp).
// Only the header is "mined": the merkle root commits to every transaction.
type BlockHeader struct {
	Version    uint32 `json:"version"`
	PrevBlock  Hash   `json:"prevBlock"`  // chains the blocks together (section 3: timestamp server)
	MerkleRoot Hash   `json:"merkleRoot"` // digest of all txs (section 7)
	Timestamp  int64  `json:"timestamp"`
	Bits       uint32 `json:"bits"`  // compact target
	Nonce      uint32 `json:"nonce"` // what the miner varies (section 4)
}

const (
	HeaderSize  = 84
	NonceOffset = 80
)

func (h *BlockHeader) Serialize() []byte {
	b := make([]byte, HeaderSize)
	binary.BigEndian.PutUint32(b[0:], h.Version)
	copy(b[4:], h.PrevBlock[:])
	copy(b[36:], h.MerkleRoot[:])
	binary.BigEndian.PutUint64(b[68:], uint64(h.Timestamp))
	binary.BigEndian.PutUint32(b[76:], h.Bits)
	binary.BigEndian.PutUint32(b[NonceOffset:], h.Nonce)
	return b
}

func (h *BlockHeader) Hash() Hash { return DoubleSHA256(h.Serialize()) }

type Block struct {
	Header BlockHeader `json:"header"`
	Txs    []*Tx       `json:"txs"`
}

func (b *Block) Hash() Hash { return b.Header.Hash() }

// MerkleRoot, Bitcoin style: duplicates the last element on odd-sized levels.
func MerkleRoot(txs []*Tx) Hash {
	if len(txs) == 0 {
		return Hash{}
	}
	level := make([]Hash, len(txs))
	for i, tx := range txs {
		level[i] = tx.ID()
	}
	for len(level) > 1 {
		if len(level)%2 == 1 {
			level = append(level, level[len(level)-1])
		}
		next := make([]Hash, len(level)/2)
		buf := make([]byte, 64)
		for i := range next {
			copy(buf, level[2*i][:])
			copy(buf[32:], level[2*i+1][:])
			next[i] = DoubleSHA256(buf)
		}
		level = next
	}
	return level[0]
}

// CheckSanity: rules that do not depend on the chain (PoW, merkle, structure).
func (b *Block) CheckSanity(p *Params) error {
	if !p.SkipPoWCheck {
		target := CompactToBig(b.Header.Bits)
		if target.Sign() <= 0 || target.Cmp(p.PowLimit) > 0 {
			return errors.New("target outside the allowed range")
		}
		if HashToBig(b.Hash()).Cmp(target) > 0 {
			return errors.New("insufficient proof-of-work: hash > target")
		}
	}
	if len(b.Txs) == 0 || len(b.Txs) > p.MaxBlockTxs {
		return fmt.Errorf("invalid number of transactions: %d", len(b.Txs))
	}
	if !b.Txs[0].IsCoinbase() {
		return errors.New("first transaction is not a coinbase")
	}
	seen := make(map[Hash]bool, len(b.Txs))
	for i, tx := range b.Txs {
		if i > 0 && tx.IsCoinbase() {
			return errors.New("more than one coinbase")
		}
		if err := tx.CheckSanity(); err != nil {
			return fmt.Errorf("tx %d: %w", i, err)
		}
		id := tx.ID()
		if seen[id] { // also prevents the CVE-2012-2459 merkle mutation
			return errors.New("duplicate transaction in block")
		}
		seen[id] = true
	}
	if MerkleRoot(b.Txs) != b.Header.MerkleRoot {
		return errors.New("merkle root mismatch")
	}
	return nil
}

// Genesis is fixed and identical on every node: it is the network's "anchor".
// It is not validated by PoW; every node simply knows it in advance (hardcoded).
func Genesis(p *Params) *Block {
	cb := NewCoinbase(0, []byte(p.GenesisMessage), []TxOut{{
		Value:   p.InitialReward,
		Address: "0000000000000000000000000000000000000000", // unspendable
	}})
	b := &Block{
		Header: BlockHeader{
			Version:   1,
			Timestamp: p.GenesisTime,
			Bits:      BigToCompact(p.PowLimit),
		},
		Txs: []*Tx{cb},
	}
	b.Header.MerkleRoot = MerkleRoot(b.Txs)
	return b
}
