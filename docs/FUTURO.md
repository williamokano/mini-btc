[English](FUTURE.md) | **Português (Brasil)**

# Roadmap: para onde levar o mini-btc

Três evoluções, da mais "local" (troca o motor de consenso) à mais "externa" (uma rede inteira em
cima da cadeia). Cada seção diz **o que muda conceitualmente**, **o que muda no nosso código** (com
esboços em Go) e **como isso muda o uso**.

> Ordem recomendada: **scripts (2a) → Lightning (3) → PoS (1) → VM completa (2b)**. O Lightning
> depende de scripts. PoS e VM são independentes, mas cada um sozinho já é um projeto grande.

---

## 1. De Proof of Work para Proof of Stake

### A ideia

No PoW, o direito de propor o próximo bloco é **comprado com energia** (achar o nonce). No PoS, é
**sorteado proporcionalmente às moedas travadas** (stake) por validadores. A segurança deixa de vir
de "reescrever custa eletricidade" e passa a vir de "trapacear faz você **perder o stake**" (slashing).

| | PoW (hoje) | PoS |
|---|---|---|
| quem propõe | quem acha `hash ≤ target` | o validador sorteado para o *slot* |
| relógio | blocos aleatórios (~10 s) | slots fixos (ex.: 4 s), épocas de N slots |
| fork choice | maior trabalho acumulado | LMD-GHOST (maior peso de votos) + checkpoints finalizados |
| finalidade | probabilística (espere z blocos) | **econômica**: após 2/3 do stake votar, reverter custa ≥ 1/3 do stake |
| ataque | 51% do hashrate | 1/3 do stake impede a finalidade; 2/3 reescrevem (e são punidos) |
| problemas novos | (não se aplica) | *nothing at stake*, *long-range attack*, *weak subjectivity* |

### Mudanças no código

- [ ] **Estado de validadores** (`internal/core/validators.go`): conjunto `{pubkey → stake, ativo desde, saindo em}`, derivado da cadeia como o UTXO set e desfeito em reorgs (precisa de undo, igual a `blockUndo`).
- [ ] **Novos tipos de transação**: `Deposit` (trava moedas e registra a chave de validador), `Exit` (inicia a saída com atraso de N épocas) e `Slash` (carrega a prova de uma infração).
- [ ] **Cabeçalho novo**: sai `Bits`/`Nonce`, entram `Slot`, `Proposer`, `RandaoReveal` e a assinatura do proponente.

```go
type BlockHeader struct {
	Version      uint32
	PrevBlock    Hash
	MerkleRoot   Hash
	StateRoot    Hash   // compromisso com o conjunto de validadores
	Slot         uint64 // substitui Timestamp+Nonce: tempo é "slot = (agora-gênese)/SlotDuration"
	Proposer     Bytes  // pubkey do validador sorteado
	RandaoReveal Bytes  // assinatura do proponente sobre a época: fonte de aleatoriedade
	Signature    Bytes  // assinatura do proponente sobre o cabeçalho
}
```

- [ ] **Sorteio do proponente** (substitui `CheckSanity`/PoW): a semente vem do RANDAO acumulado, e a escolha é ponderada por stake.

```go
func ProposerForSlot(vs []Validator, seed Hash, slot uint64) Validator {
	h := DoubleSHA256(append(seed[:], u64(slot)...))
	r := new(big.Int).Mod(HashToBig(h), totalStake(vs))
	for _, v := range vs { // amostragem proporcional ao stake
		if r.Cmp(big.NewInt(v.Stake)) < 0 {
			return v
		}
		r.Sub(r, big.NewInt(v.Stake))
	}
	panic("inalcançável")
}

// em acceptBlock, no lugar da verificação de PoW:
want := ProposerForSlot(c.validatorsAt(parent), c.seedAt(parent), b.Header.Slot)
if !bytes.Equal(want.PubKey, b.Header.Proposer) || !ed25519.Verify(want.PubKey, headerHash, b.Header.Signature) {
	return errors.New("proponente errado ou assinatura inválida")
}
```

- [ ] **Atestações** (nova mensagem P2P `attestation`): a cada slot, um comitê vota em `{cabeça que vejo, checkpoint fonte, checkpoint alvo}`.
- [ ] **Fork choice** (`activateBestChain`): trocar `chainWork` por **LMD-GHOST**. A partir do último checkpoint finalizado, desce escolhendo o filho com mais stake votando (último voto de cada validador) na subárvore.
- [ ] **Finalidade Casper FFG**: um checkpoint com ≥ 2/3 do stake vira *justified*; dois seguidos, *finalized*. **Nunca reorganizar abaixo do finalizado.** Isso muda o split-brain: se cada partição tem < 2/3, nenhuma finaliza. Ao se juntarem, o GHOST escolhe, e o lado que finalizou, se algum, vence.
- [ ] **Slashing**: provas verificáveis de (a) duas propostas assinadas para o mesmo slot; (b) votos duplos ou "surround votes". A tx `Slash` queima parte do stake do infrator e recompensa quem denunciou.
- [ ] **`cmd/miner` → `cmd/validator`**: em vez de um laço de nonces, um relógio de slots: "é o meu slot? monta e assina o bloco"; "sou do comitê? atesto".
- [ ] **Weak subjectivity**: um nó novo precisa de um checkpoint recente de fonte confiável (flag `-checkpoint`), porque chaves antigas de validadores que já saíram podem forjar uma história alternativa inteira de graça (*long-range attack*).

**Caminho incremental:** (1) *Proof of Authority*: lista fixa de validadores em rodízio, só para trocar o motor; (2) seleção ponderada por stake com depósitos; (3) atestações + LMD-GHOST; (4) finalidade; (5) slashing.

### Como muda o uso

- Acabam a corrida de hardware e o gasto de energia; "minerar" passa a ser "travar moedas e ficar online".
- Confirmação vira **finalidade** em minutos, em vez de "espere 6 blocos e torça".
- Ficar offline gera pequenas penalidades; assinar duas coisas contraditórias (ex.: rodar o mesmo validador em duas máquinas) gera slashing pesado.
- A distribuição inicial de moedas importa muito mais: quem tem stake governa a produção de blocos.

---

## 2. Smart contracts: de livro-razão para computador

Há dois caminhos. Eles não se excluem: o primeiro é pré-requisito do Lightning.

### 2a. Scripts no estilo Bitcoin (UTXO + linguagem de pilha)

Hoje uma saída diz "pague a este endereço" e `VerifyInput` tem uma regra só. Com script, a saída
carrega um **predicado** (`locking script`) e a entrada traz os dados que o satisfazem
(`unlocking script`/witness). Não é Turing-completo de propósito: sem laços, custo previsível.

- [ ] `TxOut.Address string` → `TxOut.Script []byte`; `TxIn.PubKey/Sig` → `TxIn.Witness [][]byte`.
- [ ] Interpretador de pilha (`internal/script`) com opcodes mínimos: `DUP`, `HASH256`, `EQUALVERIFY`, `CHECKSIG`, `CHECKMULTISIG`, `CHECKLOCKTIMEVERIFY`, `CHECKSEQUENCEVERIFY`, `IF/ELSE`, `SHA256`.
- [ ] `Tx.LockTime` e `TxIn.Sequence` (timelocks absolutos e relativos).
- [ ] **Corrigir a maleabilidade**: hoje `TxID = hash(tx com assinaturas)`. Para o Lightning, o txid precisa excluir o witness (como na SegWit), senão um terceiro pode alterar a assinatura, mudar o txid e invalidar transações filhas pré-assinadas.

```go
func Execute(locking []byte, witness [][]byte, tx *Tx, inIdx int) error {
	stack := append([][]byte{}, witness...)
	for pc := 0; pc < len(locking); pc++ {
		switch op := locking[pc]; op {
		case OP_HASH256:
			top := pop(&stack)
			h := DoubleSHA256(top)
			push(&stack, h[:])
		case OP_EQUALVERIFY:
			if !bytes.Equal(pop(&stack), pop(&stack)) {
				return errors.New("EQUALVERIFY falhou")
			}
		case OP_CHECKSIG:
			pub, sig := pop(&stack), pop(&stack)
			sh := tx.SigHash() // com scripts: sighash por entrada, com flags
			push(&stack, boolBytes(ed25519.Verify(pub, sh[:], sig)))
		case OP_CHECKLOCKTIMEVERIFY:
			if int64(tx.LockTime) < scriptNum(peek(stack)) {
				return errors.New("timelock ainda não venceu")
			}
		// ...
		}
	}
	return requireTrue(stack)
}
```

Com isso já dá para fazer: multisig 2-de-3 (custódia compartilhada), escrow com prazo, pagamento
condicionado à revelação de um segredo (HTLC) e cofres com atraso de saque.

### 2b. Máquina virtual completa (estilo Ethereum)

- [ ] **Modelo de contas** em paralelo ao UTXO (ou no lugar dele): `{endereço → saldo, nonce, código, storage}`.
- [ ] **Raiz de estado** no cabeçalho (`StateRoot`): árvore de Merkle (Patricia ou *sparse*) sobre todas as contas, para que um cliente leve prove um saldo.
- [ ] **VM determinística**: WebAssembly via um runtime puro Go (ex.: wazero) com *host functions* `storage_get/set`, `transfer`, `caller`, `emit_log`. Proibido: float não determinístico, tempo real, iteração de map, rede.
- [ ] **Gas**: cada instrução e acesso ao storage custa gas; a tx declara `gasLimit` e `gasPrice`; ficar sem gas reverte a execução, mas a taxa é cobrada. Isso resolve o problema da parada (laço infinito) economicamente.
- [ ] **Tipos de tx** `Deploy{code}` e `Call{to, data, value}`; **recibos** (`receiptsRoot`) com logs/eventos.
- [ ] **Reorg com estado**: `blockUndo` passa a ser um *journal* de escritas no storage, ou snapshots por bloco.
- [ ] Limite de bloco por **gas total**, não por número de tx.

```go
func (c *Chain) applyCall(st *State, tx *CallTx) (*Receipt, error) {
	acc := st.Get(tx.To)
	vm := wasm.New(acc.Code, hostFuncs(st, tx), tx.GasLimit)
	ret, gasUsed, err := vm.Invoke("main", tx.Data)
	st.Debit(tx.From, gasUsed*tx.GasPrice) // paga mesmo se falhar
	if err != nil {
		st.RevertTo(snapshot) // efeitos desfeitos, taxa mantida
		return &Receipt{Status: 0, GasUsed: gasUsed}, nil
	}
	return &Receipt{Status: 1, GasUsed: gasUsed, Return: ret, Logs: vm.Logs()}, nil
}
```

### Como muda o uso

- O nó deixa de só **verificar** e passa a **executar programas** de terceiros: validar fica mais caro e o estado cresce sem limite natural (daí *state rent*, *stateless clients* etc.).
- Surgem tokens, exchanges descentralizadas, empréstimos, NFTs e DAOs, e também **MEV**: quem ordena as tx (minerador/validador) pode extrair valor reordenando-as.
- Bugs de contrato viram perdas irreversíveis: auditoria e verificação formal passam a fazer parte do desenvolvimento.

---

## 3. Lightning Network (camada 2)

> **Nomenclatura:** o Lightning **não é uma sidechain**. É uma rede de **canais de pagamento**
> (camada 2): as transações acontecem fora da cadeia, mas são garantidas por transações válidas
> **na própria cadeia principal**. Uma *sidechain* (Liquid, RSK) é **outra blockchain**, com
> consenso próprio, ligada por um *two-way peg* (as moedas são travadas na principal e emitidas na
> lateral). A segurança de uma sidechain depende da federação/consenso dela; a do Lightning
> depende só da cadeia principal. Veja a nota no final.

### A ideia

Alice e Bob travam moedas numa saída **2-de-2** (*funding tx*, na cadeia). A partir daí trocam,
**fora da cadeia**, transações assinadas que redistribuem esse saldo (*commitment txs*). Cada
nova versão revoga a anterior. Só a abertura e o fechamento vão para a cadeia: milhares de
pagamentos instantâneos viram 2 transações on-chain.

```
on-chain:   [funding 2-de-2: 10 moedas] ─────────────────────────► [fechamento: A=3, B=7]
off-chain:        A=10,B=0 → A=9,B=1 → A=6,B=4 → ... → A=3,B=7   (cada estado assinado pelos dois)
```

Pagamentos entre quem **não** tem canal direto passam por intermediários com **HTLCs**
("pague-me se revelar o segredo `s` tal que `sha256(s) = H`, senão devolva após o bloco T"). O
segredo volta pelo caminho e todos são pagos atomicamente, ou ninguém é.

### Pré-requisitos na cadeia (do item 2a)

- [ ] `CHECKMULTISIG` (2-de-2), `CHECKLOCKTIMEVERIFY`, `CHECKSEQUENCEVERIFY` e hashlock `SHA256`/`EQUAL`.
- [ ] TxID sem witness (sem maleabilidade), porque os commitments gastam um funding que ainda nem foi publicado.

### Componentes (um novo binário, `cmd/lnd`)

- [ ] **Canal**: funding, commitments **assimétricos** (cada lado tem a sua versão, com o próprio saldo travado por um atraso CSV) e **chaves de revogação**. Se alguém publicar um estado antigo, o outro tem T blocos para usar a chave revelada e levar **tudo** (*justice tx*).
- [ ] **Protocolo P2P próprio** entre nós Lightning: `open_channel`, `accept_channel`, `funding_signed`, `update_add_htlc`, `commitment_signed`, `revoke_and_ack`, `shutdown`.
- [ ] **Gossip de canais** (`channel_announcement`, `channel_update` com taxas) para montar o grafo da rede.
- [ ] **Roteamento**: Dijkstra no grafo, ponderado por taxas e timelocks; **onion routing** (Sphinx) para que cada salto só conheça o anterior e o próximo.
- [ ] **Invoices**: o recebedor gera `s`, publica `H = sha256(s)` + valor.
- [ ] **Monitoramento da cadeia**: observar a funding tx; reagir a fechamentos fraudulentos (ou delegar a uma *watchtower*).

```go
// HTLC como script (pseudo-opcodes do item 2a):
// IF   SHA256 <H> EQUALVERIFY <pub_bob> CHECKSIG          // Bob resgata revelando s
// ELSE <T> CHECKLOCKTIMEVERIFY DROP <pub_alice> CHECKSIG  // Alice recupera após o bloco T
func HTLCScript(h Hash, receiver, sender []byte, expiry uint32) []byte { /* ... */ }

type Channel struct {
	FundingOutpoint core.OutPoint
	Capacity        int64
	LocalBalance    int64
	RemoteBalance   int64
	CommitHeight    uint64
	PendingHTLCs    []HTLC
	RevocationStore [][32]byte // segredos de revogação que o peer nos entregou
}
```

### Como muda o uso

- Pagamentos **instantâneos** (milissegundos), com taxas de centavos de satoshi; viabiliza micropagamentos e *streaming* de dinheiro.
- Mas **liquidez importa**: só dá para receber se o outro lado do canal tiver saldo; capital fica travado nos canais.
- É preciso estar **online** (ou ter uma watchtower) para se defender de fechamentos fraudulentos.
- A blockchain vira um **tribunal de última instância**: quase nunca acionado, mas é a ameaça crível de acioná-lo que mantém todos honestos.
- Privacidade melhora (pagamentos fora da cadeia, onion routing), mas canais abertos são públicos.

### Nota: e se quisermos uma sidechain de verdade?

- [ ] Uma segunda instância do mini-btc com outro `NetworkID` e gênesis.
- [ ] *Peg-in*: travar moedas na principal numa saída controlada por uma federação multisig (ou, idealmente, por um *drivechain*/prova SPV); a lateral emite o equivalente ao ver a prova.
- [ ] *Peg-out*: queimar na lateral e liberar na principal após um período de contestação.
- [ ] Ganho: experimentar regras novas (blocos rápidos, contratos) sem mudar a principal. Custo: a segurança das moedas na lateral é a da federação, não a do PoW da principal.

---

## 4. Robustez da implementação atual (dívida técnica)

- [ ] **Headers-first**: baixar e validar só cabeçalhos primeiro e depois os blocos em paralelo de vários peers.
- [ ] **Compact blocks** (BIP152): anunciar blocos com IDs curtos das tx que o peer já tem na mempool.
- [ ] **Pontuação de mau comportamento + banimento** (blocos inválidos, mensagens malformadas, spam de órfãos).
- [ ] **AddrBook anti-eclipse**: buckets *new/tried* por grupo de rede, conexões *feeler*, persistir `peers.json`.
- [ ] **UTXO em disco** (Pebble/LevelDB) e **undo em disco**, para não reprocessar a cadeia ao iniciar.
- [ ] `bestCandidate` O(log n) com um conjunto ordenado de pontas.
- [ ] Formato binário no fio, com magic bytes e checksum; criptografia de transporte (BIP324).
- [x] Mempool com cadeias não confirmadas, pool de órfãs e ordem pai→filha no template (feito).
- [ ] RBF (substituição por taxa) e estimativa de taxa.
- [x] Persistir a mempool em disco (`-mempool disk`): write-ahead log com group commit + checkpoints.
- [ ] Fazer a carteira **retransmitir** tx não confirmadas (no laboratório, 906 tx de taxa baixa se
      perderam quando todos os nós foram reiniciados em modo memória).
- [ ] Implementação de `MempoolJournal` em banco (SQLite/bbolt), se a mempool crescer muito.
- [ ] Beacon com cabeçalhos completos desde o ponto de divergência (hoje só a ponta tem o PoW verificado)
      e vários canais independentes (HTTP espelhado, DNS TXT, Nostr...).
- [ ] Carteira desktop nativa com [Gio](https://gioui.org) (modo imediato, GPU), reaproveitando a lógica do `walletd`.
- [ ] Limite de bloco por bytes/peso.
