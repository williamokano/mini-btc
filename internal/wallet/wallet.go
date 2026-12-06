// Package wallet gerencia chaves e monta/assina transações. A carteira NÃO faz
// parte do consenso: ela só precisa produzir transações que os nós aceitem.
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

// Wallet é um par de chaves Ed25519 com um nome amigável.
type Wallet struct {
	Name    string `json:"name"`
	Seed    string `json:"seed"` // 32 bytes hex: a chave privada (guarde em segredo!)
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
		return nil, errors.New("seed inválida")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// ---- armazenamento: um arquivo JSON por carteira num diretório ----

var nameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)

// DefaultDir: $MINIBTC_WALLETS ou ~/.minibtc/wallets.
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
		return nil, errors.New("nome inválido (use letras, números, _ ou -)")
	}
	if _, err := os.Stat(s.path(name)); err == nil {
		return nil, fmt.Errorf("carteira %q já existe", name)
	}
	w, err := New(name)
	if err != nil {
		return nil, err
	}
	return w, s.save(w)
}

// LoadOrCreate é usado pelo minerador: cria a carteira na primeira execução.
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
		return nil, fmt.Errorf("carteira %q não encontrada em %s", name, s.Dir)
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

// ResolveAddress aceita um endereço hex ou o nome de uma carteira local.
func (s Store) ResolveAddress(nameOrAddr string) (string, error) {
	if core.ValidAddress(nameOrAddr) {
		return nameOrAddr, nil
	}
	w, err := s.Load(nameOrAddr)
	if err != nil {
		return "", fmt.Errorf("%q não é endereço válido nem carteira conhecida", nameOrAddr)
	}
	return w.Address, nil
}

// ---- montagem de transações ----

// BuildTx escolhe UTXOs (maiores primeiro), cria a saída para o destino e o
// troco de volta para a própria carteira, e assina todas as entradas.
func BuildTx(w *Wallet, utxos []core.AddressUtxo, to string, amount, fee int64) (*core.Tx, error) {
	if amount <= 0 || fee < 0 {
		return nil, errors.New("valor/taxa inválidos")
	}
	priv, err := w.PrivateKey()
	if err != nil {
		return nil, err
	}
	pub, _ := hex.DecodeString(w.PubKey)
	// Maiores primeiro; empate decidido pelo outpoint (determinístico: duas
	// carteiras com a mesma visão escolhem as mesmas moedas).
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
		return nil, fmt.Errorf("saldo gastável insuficiente: tem %s, precisa %s", FormatCoins(got), FormatCoins(need))
	}
	tx.Outputs = append(tx.Outputs, core.TxOut{Value: amount, Address: to})
	if change := got - need; change > 0 {
		tx.Outputs = append(tx.Outputs, core.TxOut{Value: change, Address: w.Address})
	}
	// Todas as chaves públicas precisam estar preenchidas ANTES de assinar,
	// pois o SigHash compromete a transação inteira.
	sh := tx.SigHash()
	for i := range tx.Inputs {
		tx.Inputs[i].Sig = ed25519.Sign(priv, sh[:])
	}
	return tx, nil
}

func FormatCoins(sats int64) string {
	return fmt.Sprintf("%d.%08d", sats/core.Coin, sats%core.Coin)
}

// ParseCoins converte "1.5" em satoshis sem usar float.
func ParseCoins(s string) (int64, error) {
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > 8 {
		return 0, errors.New("no máximo 8 casas decimais")
	}
	frac += strings.Repeat("0", 8-len(frac))
	var w, f int64
	if _, err := fmt.Sscanf(whole+" "+frac, "%d %d", &w, &f); err != nil {
		return 0, fmt.Errorf("valor inválido %q", s)
	}
	return w*core.Coin + f, nil
}

// BuildCustomTx gasta exatamente as UTXOs dadas e cria exatamente as saídas
// dadas (o que sobrar vira taxa). Útil para geradores de carga e testes.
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

// Import cria uma carteira a partir de uma seed existente (hex, 32 bytes).
func (s Store) Import(name, seedHex string) (*Wallet, error) {
	if !nameRe.MatchString(name) {
		return nil, errors.New("nome inválido (use letras, números, _ ou -)")
	}
	if _, err := os.Stat(s.path(name)); err == nil {
		return nil, fmt.Errorf("carteira %q já existe", name)
	}
	seed, err := hex.DecodeString(strings.TrimSpace(seedHex))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("seed inválida: esperado 64 caracteres hex")
	}
	w := fromSeed(name, seed)
	return w, s.save(w)
}

// Remove arquiva a carteira em <dir>/.removidas (nunca apaga a chave de vez).
func (s Store) Remove(name string) error {
	if !nameRe.MatchString(name) {
		return errors.New("nome inválido")
	}
	trash := filepath.Join(s.Dir, ".removidas")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return err
	}
	dst := filepath.Join(trash, fmt.Sprintf("%s-%d.json", name, time.Now().Unix()))
	return os.Rename(s.path(name), dst)
}
