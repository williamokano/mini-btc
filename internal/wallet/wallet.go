// Package wallet manages keys and builds/signs transactions. The wallet is NOT
// part of consensus: it only needs to produce transactions that nodes accept.
package wallet

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"minibtc/internal/core"
)

// Wallet is an Ed25519 key pair with a friendly name.
type Wallet struct {
	Name    string `json:"name"`
	Seed    string `json:"seed"` // 32 bytes hex: the private key (keep it secret!)
	PubKey  string `json:"pubkey"`
	Address string `json:"address"`
	Created string `json:"created"`
}

func New(name string) (*Wallet, error) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return nil, err
	}
	return fromSeed(name, seed), nil
}

func fromSeed(name string, seed []byte) *Wallet {
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	return &Wallet{
		Name:    name,
		Seed:    hex.EncodeToString(seed),
		PubKey:  hex.EncodeToString(pub),
		Address: core.AddressFromPubKey(pub),
		Created: time.Now().UTC().Format(time.RFC3339),
	}
}

func (w *Wallet) PrivateKey() (ed25519.PrivateKey, error) {
	seed, err := hex.DecodeString(w.Seed)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid seed")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// ---- storage: one JSON file per wallet in a directory ----

var nameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)

// DefaultDir: $MINIBTC_WALLETS or ~/.minibtc/wallets.
func DefaultDir() string {
	if d := os.Getenv("MINIBTC_WALLETS"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".minibtc", "wallets")
}

type Store struct{ Dir string }

func (s Store) path(name string) string { return filepath.Join(s.Dir, name+".json") }

func (s Store) Create(name string) (*Wallet, error) {
	if !nameRe.MatchString(name) {
		return nil, errors.New("invalid name (use letters, digits, _ or -)")
	}
	if _, err := os.Stat(s.path(name)); err == nil {
		return nil, fmt.Errorf("wallet %q already exists", name)
	}
	w, err := New(name)
	if err != nil {
		return nil, err
	}
	return w, s.save(w)
}

// LoadOrCreate is used by the miner: it creates the wallet on the first run.
func (s Store) LoadOrCreate(name string) (*Wallet, bool, error) {
	if w, err := s.Load(name); err == nil {
		return w, false, nil
	}
	w, err := s.Create(name)
	return w, true, err
}

func (s Store) save(w *Wallet) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(w, "", "  ")
	return os.WriteFile(s.path(w.Name), data, 0o600)
}

func (s Store) Load(name string) (*Wallet, error) {
	data, err := os.ReadFile(s.path(name))
	if err != nil {
		return nil, fmt.Errorf("wallet %q not found in %s", name, s.Dir)
	}
	var w Wallet
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, err
	}
	return &w, nil
}

func (s Store) List() ([]*Wallet, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []*Wallet
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			if w, err := s.Load(name); err == nil {
				out = append(out, w)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ResolveAddress accepts a hex address or the name of a local wallet.
func (s Store) ResolveAddress(nameOrAddr string) (string, error) {
	if core.ValidAddress(nameOrAddr) {
		return nameOrAddr, nil
	}
	w, err := s.Load(nameOrAddr)
	if err != nil {
		return "", fmt.Errorf("%q is neither a valid address nor a known wallet", nameOrAddr)
	}
	return w.Address, nil
}

// ---- transaction building ----

// BuildTx picks UTXOs (largest first), creates the output to the recipient and
// the change back to the wallet itself, and signs every input.
func BuildTx(w *Wallet, utxos []core.AddressUtxo, to string, amount, fee int64) (*core.Tx, error) {
	if amount <= 0 || fee < 0 {
		return nil, errors.New("invalid amount/fee")
	}
	priv, err := w.PrivateKey()
	if err != nil {
		return nil, err
	}
	pub, _ := hex.DecodeString(w.PubKey)
	// Largest first; ties broken by outpoint (deterministic: two wallets
	// with the same view pick the same coins).
	sort.Slice(utxos, func(i, j int) bool {
		if utxos[i].Value != utxos[j].Value {
			return utxos[i].Value > utxos[j].Value
		}
		return utxos[i].OutPoint.String() < utxos[j].OutPoint.String()
	})

	tx := &core.Tx{Version: 1}
	need := amount + fee
	var got int64
	for _, u := range utxos {
		if got >= need {
			break
		}
		if !u.Mature {
			continue
		}
		tx.Inputs = append(tx.Inputs, core.TxIn{Prev: u.OutPoint, PubKey: pub})
		got += u.Value
	}
	if got < need {
		return nil, fmt.Errorf("insufficient spendable balance: have %s, need %s", FormatCoins(got), FormatCoins(need))
	}
	tx.Outputs = append(tx.Outputs, core.TxOut{Value: amount, Address: to})
	if change := got - need; change > 0 {
		tx.Outputs = append(tx.Outputs, core.TxOut{Value: change, Address: w.Address})
	}
	// All public keys must be filled in BEFORE signing, because the
	// SigHash commits to the entire transaction.
	sh := tx.SigHash()
	for i := range tx.Inputs {
		tx.Inputs[i].Sig = ed25519.Sign(priv, sh[:])
	}
	return tx, nil
}

func FormatCoins(sats int64) string {
	return fmt.Sprintf("%d.%08d", sats/core.Coin, sats%core.Coin)
}

// ParseCoins converts "1.5" into satoshis without using floats.
func ParseCoins(s string) (int64, error) {
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > 8 {
		return 0, errors.New("at most 8 decimal places")
	}
	frac += strings.Repeat("0", 8-len(frac))
	var w, f int64
	if _, err := fmt.Sscanf(whole+" "+frac, "%d %d", &w, &f); err != nil {
		return 0, fmt.Errorf("invalid amount %q", s)
	}
	return w*core.Coin + f, nil
}

// BuildCustomTx spends exactly the given UTXOs and creates exactly the given
// outputs (whatever is left over becomes the fee). Useful for load generators and tests.
func BuildCustomTx(w *Wallet, inputs []core.AddressUtxo, outputs []core.TxOut) (*core.Tx, error) {
	priv, err := w.PrivateKey()
	if err != nil {
		return nil, err
	}
	pub, _ := hex.DecodeString(w.PubKey)
	tx := &core.Tx{Version: 1, Outputs: outputs}
	for _, u := range inputs {
		tx.Inputs = append(tx.Inputs, core.TxIn{Prev: u.OutPoint, PubKey: pub})
	}
	sh := tx.SigHash()
	for i := range tx.Inputs {
		tx.Inputs[i].Sig = ed25519.Sign(priv, sh[:])
	}
	return tx, nil
}

// Import creates a wallet from an existing seed (hex, 32 bytes).
func (s Store) Import(name, seedHex string) (*Wallet, error) {
	if !nameRe.MatchString(name) {
		return nil, errors.New("invalid name (use letters, digits, _ or -)")
	}
	if _, err := os.Stat(s.path(name)); err == nil {
		return nil, fmt.Errorf("wallet %q already exists", name)
	}
	seed, err := hex.DecodeString(strings.TrimSpace(seedHex))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid seed: expected 64 hex characters")
	}
	w := fromSeed(name, seed)
	return w, s.save(w)
}

// Remove archives the wallet in <dir>/.removed (it never deletes the key for good).
func (s Store) Remove(name string) error {
	if !nameRe.MatchString(name) {
		return errors.New("invalid name")
	}
	trash := filepath.Join(s.Dir, ".removed")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return err
	}
	dst := filepath.Join(trash, fmt.Sprintf("%s-%d.json", name, time.Now().Unix()))
	return os.Rename(s.path(name), dst)
}
