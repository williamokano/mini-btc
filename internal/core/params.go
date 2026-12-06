package core

import (
	"math/big"
	"time"
)

// Coin is one whole unit; amounts are stored in "satoshis" (1e-8).
const Coin int64 = 100_000_000

// Params groups the consensus rules. Every node on a network MUST use exactly
// the same parameters, otherwise they disagree about what is valid (fork).
type Params struct {
	NetworkID        string        // separates networks (e.g. "dev", "test")
	PowLimit         *big.Int      // easiest allowed target (minimum difficulty)
	TargetSpacing    time.Duration // target time between blocks (Bitcoin: 10 min)
	RetargetInterval int64         // how many blocks between difficulty adjustments (Bitcoin: 2016)
	InitialReward    int64         // block subsidy (Bitcoin: 50 BTC)
	HalvingInterval  int64         // blocks until the subsidy is halved (Bitcoin: 210000)
	CoinbaseMaturity int64         // blocks until the reward can be spent (Bitcoin: 100)
	MaxFutureDrift   time.Duration // how far in the future a timestamp may be (Bitcoin: 2h)
	MaxBlockTxs      int           // max transactions per block (a simplification of the byte limit)
	GenesisTime      int64
	GenesisMessage   string
	SkipPoWCheck     bool // unit tests only
}

func powLimit(bits uint) *big.Int {
	l := new(big.Int).Lsh(big.NewInt(1), 256-bits)
	return l.Sub(l, big.NewInt(1))
}

// DevParams: lab network. Low initial difficulty (~2^18 hashes per block) and
// fast retargeting, so a single CPU finds blocks in seconds.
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
	GenesisTime:      1231006505, // 03/Jan/2009, the same instant as Bitcoin's genesis
	GenesisMessage:   "The Times 03/Jan/2009 Chancellor on brink of second bailout for banks / mini-btc",
}

// TestParams: near-zero difficulty, so tests run instantly.
var TestParams = &Params{
	NetworkID:        "minibtc-test",
	PowLimit:         powLimit(4),
	TargetSpacing:    time.Second,
	RetargetInterval: 1_000_000, // effectively no retargeting
	InitialReward:    50 * Coin,
	HalvingInterval:  1000,
	CoinbaseMaturity: 2,
	MaxFutureDrift:   2 * time.Hour,
	MaxBlockTxs:      1000,
	GenesisTime:      1231006505,
	GenesisMessage:   "test genesis",
}

// BlockSubsidy returns the reward (excluding fees) for a block at this height.
func (p *Params) BlockSubsidy(height int64) int64 {
	halvings := height / p.HalvingInterval
	if halvings >= 63 {
		return 0
	}
	return p.InitialReward >> uint(halvings)
}
