// Package p2p implementa a rede: descoberta de peers, handshake, gossip de
// endereços, sincronização de blocos (getblocks/inv/getdata) e retransmissão.
//
// Formato no fio: um objeto JSON por linha {"type": "...", "payload": {...}}.
// (O Bitcoin usa binário com magic bytes + checksum; JSON deixa tudo legível
// com tcpdump/wireshark, o que é ótimo para estudar.)
package p2p

import (
	"encoding/json"

	"minibtc/internal/core"
)

const (
	ProtocolVersion = 1
	MaxInvPerMsg    = 500 // como o Bitcoin: getblocks devolve até 500 hashes
	MaxAddrPerMsg   = 1000
	MaxMessageSize  = 32 << 20
)

const (
	MsgVersion   = "version" // apresentação: rede, gênesis, altura, trabalho
	MsgVerack    = "verack"  // "ok, entendi sua versão"
	MsgGetAddr   = "getaddr" // "me passa endereços de nós que você conhece"
	MsgAddr      = "addr"    // lista de endereços
	MsgInv       = "inv"     // "eu tenho estes blocos/tx" (só hashes)
	MsgGetData   = "getdata" // "me manda o conteúdo destes hashes"
	MsgNotFound  = "notfound"
	MsgBlock     = "block"
	MsgTx        = "tx"
	MsgGetBlocks = "getblocks" // "eis meu locator; o que vem depois?"
	MsgPing      = "ping"
	MsgPong      = "pong"
)

type Message struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type VersionMsg struct {
	Network    string    `json:"network"`
	Protocol   int       `json:"protocol"`
	Genesis    core.Hash `json:"genesis"`
	NodeID     uint64    `json:"nodeId"` // nonce aleatório: detecta conexão consigo mesmo
	ListenPort int       `json:"listenPort"`
	Height     int64     `json:"height"`
	Work       string    `json:"work"` // trabalho acumulado (decimal)
	UserAgent  string    `json:"userAgent"`
	Time       int64     `json:"time"`
}

type AddrMsg struct {
	Addrs []string `json:"addrs"`
}

const (
	InvBlock = "block"
	InvTx    = "tx"
)

type InvItem struct {
	Type string    `json:"type"`
	Hash core.Hash `json:"hash"`
}

type InvMsg struct {
	Items []InvItem `json:"items"`
}

type GetBlocksMsg struct {
	Locator []core.Hash `json:"locator"`
	Stop    core.Hash   `json:"stop"`
}

type BlockMsg struct {
	Block *core.Block `json:"block"`
}

type TxMsg struct {
	Tx *core.Tx `json:"tx"`
}

type PingMsg struct {
	Nonce  uint64 `json:"nonce"`
	Height int64  `json:"height"`
	Work   string `json:"work"`
}

func newMessage(t string, payload any) *Message {
	m := &Message{Type: t}
	if payload != nil {
		m.Payload, _ = json.Marshal(payload)
	}
	return m
}
