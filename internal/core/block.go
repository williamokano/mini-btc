package core

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// BlockHeader: 84 bytes (o do Bitcoin tem 80; usamos timestamp de 64 bits).
// Só o cabeçalho é "minerado": o merkle root compromete todas as transações.
type BlockHeader struct {
	Version    uint32 `json:"version"`
	PrevBlock  Hash   `json:"prevBlock"`  // encadeia os blocos (seção 3: timestamp server)
	MerkleRoot Hash   `json:"merkleRoot"` // resumo de todas as tx (seção 7)
	Timestamp  int64  `json:"timestamp"`
	Bits       uint32 `json:"bits"`  // target compacto
	Nonce      uint32 `json:"nonce"` // o que o minerador varia (seção 4)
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

// MerkleRoot no estilo do Bitcoin: duplica o último elemento em níveis ímpares.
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

// CheckSanity: regras que não dependem da cadeia (PoW, merkle, estrutura).
func (b *Block) CheckSanity(p *Params) error {
	if !p.SkipPoWCheck {
		target := CompactToBig(b.Header.Bits)
		if target.Sign() <= 0 || target.Cmp(p.PowLimit) > 0 {
			return errors.New("target fora do intervalo permitido")
		}
		if HashToBig(b.Hash()).Cmp(target) > 0 {
			return errors.New("proof-of-work insuficiente: hash > target")
		}
	}
	if len(b.Txs) == 0 || len(b.Txs) > p.MaxBlockTxs {
		return fmt.Errorf("número de transações inválido: %d", len(b.Txs))
	}
	if !b.Txs[0].IsCoinbase() {
		return errors.New("primeira transação não é coinbase")
	}
	seen := make(map[Hash]bool, len(b.Txs))
	for i, tx := range b.Txs {
		if i > 0 && tx.IsCoinbase() {
			return errors.New("mais de uma coinbase")
		}
		if err := tx.CheckSanity(); err != nil {
			return fmt.Errorf("tx %d: %w", i, err)
		}
		id := tx.ID()
		if seen[id] { // também evita a mutação de merkle do CVE-2012-2459
			return errors.New("transação duplicada no bloco")
		}
		seen[id] = true
	}
	if MerkleRoot(b.Txs) != b.Header.MerkleRoot {
		return errors.New("merkle root não confere")
	}
	return nil
}

// Genesis é fixo e idêntico em todos os nós: é a "âncora" da rede. Ele não é
// validado por PoW; todo nó simplesmente o conhece de antemão (hardcoded).
func Genesis(p *Params) *Block {
	cb := NewCoinbase(0, []byte(p.GenesisMessage), []TxOut{{
		Value:   p.InitialReward,
		Address: "0000000000000000000000000000000000000000", // inalcançável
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
