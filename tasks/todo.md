# mini-btc — plano

Objetivo: implementação funcional e educacional do protocolo do whitepaper de 2008/2009
(PoW + UTXO + cadeia de maior trabalho), com rede P2P própria, nós em Docker,
minerador separado, explicação animada em HTML e roadmap futuro.

## Decisões
- Go stdlib apenas (sem dependências externas).
- Criptografia: SHA-256 duplo (como o Bitcoin) + Ed25519 (stdlib) para assinaturas.
  Endereço = hex(SHA-256(pubkey)[:20]). Não implementamos primitivas criptográficas
  "na mão" — criptografia própria = esquema/formatos próprios, primitivas auditadas.
- Rede: TCP + mensagens JSON delimitadas por linha. Handshake version/verack,
  getaddr/addr, inv/getdata, getblocks (block locator), block, tx, ping/pong.
- Descoberta: DNS seeds (alias de rede do Docker = round-robin DNS, igual aos
  seeds reais do Bitcoin) + gossip de endereços (addr) + addnode manual.
- Consenso: cadeia válida com MAIS TRABALHO acumulado (o "longest chain" do paper).
  Árvore de blocos, órfãos, reorg com dados de undo do UTXO, ajuste de dificuldade.
- Minerador: processo separado; pega template do nó (getblocktemplate), monta
  coinbase + merkle, minera multi-thread, envia bloco (submitblock); o nó propaga.

## Checklist
- [x] core: hash, compact bits, merkle, tx (UTXO, assinatura), bloco, genesis
- [x] core: chain (árvore, trabalho acumulado, órfãos, reorg, dificuldade, UTXO), mempool
- [x] p2p: peers, handshake, addrbook, DNS seeds, sync, relay
- [x] node: HTTP API (status, chain, block, template, submit, tx, balance, addnode)
- [x] miner + wallet CLIs
- [x] testes unitários (pow, reorg, tx inválida) + teste de integração (split-brain em processo)
- [x] Dockerfile + docker-compose (2 redes isoladas) + script de demo split-brain
- [x] docs/explicacao.html animado
- [x] README (explicação + complexidade) + docs/FUTURO.md (PoS, smart contracts, Lightning)
- [x] verificar: go test, docker build, demo real de split-brain convergindo

## Revisão (2026-12-06)
- `go test -race ./...` verde (core: 11 testes de consenso; node: split-brain com 4 nós em TCP + nó retardatário de 1200 blocos), repetido 8× sem flakiness.
- Demo Docker real, 2×: ilhas divergem; `merge.sh` converge em 8–16 s; n2 reorganizou para o ramo B com MENOS blocos (62 vs 63) e mais trabalho.
- n5 retardatário: descobriu via DNS seed, baixou a cadeia e recebeu a tx pendente (inv da mempool no handshake).
- Carteiras: bob → zoe 12,5 propagou pelos 5 nós e foi confirmada; alice/carol zeradas após o merge (recompensas em blocos stale).
- Persistência: n1 reiniciado recarregou 30 blocos do disco.
- Bugs achados na validação e corrigidos: tx devolvida à mempool após reorg não era reanunciada; peer novo não recebia tx pendentes; conflito de CSS no explorador; volumes ausentes para /data/chain; portas 8081–8083 ocupadas → 18081–18085.
