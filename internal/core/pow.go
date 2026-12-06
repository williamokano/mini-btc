package core

import (
	"bytes"
	"math/big"
)

// The target is a 256-bit number. A block is valid if
// hash(header) <= target. The smaller the target, the harder it is.
// In the header it is compressed into 32 bits ("bits", Bitcoin's compact
// format): 1 exponent byte + 3 mantissa bytes.

// CompactToBig converts the compact format to an integer.
func CompactToBig(compact uint32) *big.Int {
	mantissa := compact & 0x007fffff
	negative := compact&0x00800000 != 0
	exponent := uint(compact >> 24)

	var bn *big.Int
	if exponent <= 3 {
		mantissa >>= 8 * (3 - exponent)
		bn = big.NewInt(int64(mantissa))
	} else {
		bn = big.NewInt(int64(mantissa))
		bn.Lsh(bn, 8*(exponent-3))
	}
	if negative {
		bn.Neg(bn)
	}
	return bn
}

// BigToCompact does the reverse (lossy, as in Bitcoin).
func BigToCompact(n *big.Int) uint32 {
	if n.Sign() == 0 {
		return 0
	}
	var mantissa uint32
	exponent := uint(len(n.Bytes()))
	if exponent <= 3 {
		mantissa = uint32(n.Bits()[0])
		mantissa <<= 8 * (3 - exponent)
	} else {
		tn := new(big.Int).Rsh(n, 8*(exponent-3))
		mantissa = uint32(tn.Bits()[0])
	}
	// If the sign bit is set, shift so the value does not become negative.
	if mantissa&0x00800000 != 0 {
		mantissa >>= 8
		exponent++
	}
	compact := uint32(exponent<<24) | mantissa
	if n.Sign() < 0 {
		compact |= 0x00800000
	}
	return compact
}

// HashToBig interprets the hash as a big-endian integer.
func HashToBig(h Hash) *big.Int { return new(big.Int).SetBytes(h[:]) }

// TargetBytes returns the target as 32 big-endian bytes (fast comparison in the miner).
func TargetBytes(bits uint32) [32]byte {
	var out [32]byte
	CompactToBig(bits).FillBytes(out[:])
	return out
}

// MeetsTarget compares bytes directly: much faster than big.Int.
func MeetsTarget(h Hash, target *[32]byte) bool {
	return bytes.Compare(h[:], target[:]) <= 0
}

var oneLsh256 = new(big.Int).Lsh(big.NewInt(1), 256)

// CalcWork = expected number of hashes to find a block with this target:
// 2^256 / (target+1). The paper's "longest" chain is, in practice, the chain
// with the greatest SUM of work — not the one with the most blocks.
func CalcWork(bits uint32) *big.Int {
	target := CompactToBig(bits)
	if target.Sign() <= 0 {
		return big.NewInt(0)
	}
	denom := new(big.Int).Add(target, big.NewInt(1))
	return new(big.Int).Div(oneLsh256, denom)
}

// Difficulty = powLimit / target (1.0 = the network's minimum difficulty).
func Difficulty(bits uint32, p *Params) float64 {
	t := new(big.Float).SetInt(CompactToBig(bits))
	l := new(big.Float).SetInt(p.PowLimit)
	d, _ := new(big.Float).Quo(l, t).Float64()
	return d
}
