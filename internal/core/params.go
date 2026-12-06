package core

import (
	"math/big"
	"time"
)

// Coin é a unidade inteira; valores são guardados em "satoshis" (1e-8).
const Coin int64 = 100_000_000

// Params agrupa as regras de consenso. Todos os nós de uma rede PRECISAM usar
// exatamente os mesmos parâmetros, senão discordam sobre o que é válido (fork).
type Params struct {
	NetworkID        string        // separa redes (ex.: "dev", "test")
	PowLimit         *big.Int      // alvo mais fácil permitido (dificuldade mínima)
	TargetSpacing    time.Duration // tempo-alvo entre blocos (Bitcoin: 10 min)
	RetargetInterval int64         // de quantos em quantos blocos ajusta a dificuldade (Bitcoin: 2016)
	InitialReward    int64         // subsídio do bloco (Bitcoin: 50 BTC)
	HalvingInterval  int64         // blocos até cortar o subsídio pela metade (Bitcoin: 210000)
	CoinbaseMaturity int64         // blocos até a recompensa poder ser gasta (Bitcoin: 100)
	MaxFutureDrift   time.Duration // quanto no futuro um timestamp pode estar (Bitcoin: 2h)
	MaxBlockTxs      int           // limite de transações por bloco (simplificação do limite em bytes)
	GenesisTime      int64
	GenesisMessage   string
	SkipPoWCheck     bool // apenas para testes unitários
}

func powLimit(bits uint) *big.Int {
	l := new(big.Int).Lsh(big.NewInt(1), 256-bits)
	return l.Sub(l, big.NewInt(1))
}

// DevParams: rede de laboratório. Dificuldade inicial baixa (~2^18 hashes por
// bloco) e ajuste rápido, para que uma CPU encontre blocos em segundos.
var DevParams = &Params{
	NetworkID:        "minibtc-dev",
	PowLimit:         powLimit(18),
	TargetSpacing:    10 * time.Second,
	RetargetInterval: 10,
	InitialReward:    50 * Coin,
	HalvingInterval:  1000,
	CoinbaseMaturity: 10,
	MaxFutureDrift:   2 * time.Minute,
	MaxBlockTxs:      1000,
	GenesisTime:      1231006505, // 03/Jan/2009, o mesmo instante do gênesis do Bitcoin
	GenesisMessage:   "The Times 03/Jan/2009 Chancellor on brink of second bailout for banks / mini-btc",
}

// TestParams: dificuldade quase nula, para testes rodarem instantaneamente.
var TestParams = &Params{
	NetworkID:        "minibtc-test",
	PowLimit:         powLimit(4),
	TargetSpacing:    time.Second,
	RetargetInterval: 1_000_000, // praticamente sem ajuste
	InitialReward:    50 * Coin,
	HalvingInterval:  1000,
	CoinbaseMaturity: 2,
	MaxFutureDrift:   2 * time.Hour,
	MaxBlockTxs:      1000,
	GenesisTime:      1231006505,
	GenesisMessage:   "test genesis",
}

// BlockSubsidy devolve a recompensa (sem taxas) de um bloco nessa altura.
func (p *Params) BlockSubsidy(height int64) int64 {
	halvings := height / p.HalvingInterval
	if halvings >= 63 {
		return 0
	}
	return p.InitialReward >> uint(halvings)
}
