package core

import (
	"bytes"
	"math/big"
)

// O alvo (target) é um número de 256 bits. Um bloco é válido se
// hash(cabeçalho) <= target. Quanto menor o target, mais difícil.
// No cabeçalho ele vai comprimido em 32 bits ("bits", formato compacto do
// Bitcoin): 1 byte de expoente + 3 bytes de mantissa.

// CompactToBig converte o formato compacto para inteiro.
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

// BigToCompact faz o caminho inverso (com perda de precisão, como no Bitcoin).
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
	// Se o bit de sinal estiver ligado, desloca para não virar negativo.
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

// HashToBig interpreta o hash como inteiro big-endian.
func HashToBig(h Hash) *big.Int { return new(big.Int).SetBytes(h[:]) }

// TargetBytes devolve o target como 32 bytes big-endian (comparação rápida no minerador).
func TargetBytes(bits uint32) [32]byte {
	var out [32]byte
	CompactToBig(bits).FillBytes(out[:])
	return out
}

// MeetsTarget compara bytes diretamente: muito mais rápido que big.Int.
func MeetsTarget(h Hash, target *[32]byte) bool {
	return bytes.Compare(h[:], target[:]) <= 0
}

var oneLsh256 = new(big.Int).Lsh(big.NewInt(1), 256)

// CalcWork = número esperado de hashes para achar um bloco com esse target:
// 2^256 / (target+1). A cadeia "mais longa" do paper é, na prática, a cadeia
// com maior SOMA de trabalho — não a com mais blocos.
func CalcWork(bits uint32) *big.Int {
	target := CompactToBig(bits)
	if target.Sign() <= 0 {
		return big.NewInt(0)
	}
	denom := new(big.Int).Add(target, big.NewInt(1))
	return new(big.Int).Div(oneLsh256, denom)
}

// Difficulty = powLimit / target (1.0 = dificuldade mínima da rede).
func Difficulty(bits uint32, p *Params) float64 {
	t := new(big.Float).SetInt(CompactToBig(bits))
	l := new(big.Float).SetInt(p.PowLimit)
	d, _ := new(big.Float).Quo(l, t).Float64()
	return d
}
