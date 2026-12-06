// Package p2p implements the network: peer discovery, handshake, address
// gossip, block synchronization (getblocks/inv/getdata) and relay.
//
// Wire format: one JSON object per line {"type": "...", "payload": {...}}.
// (Bitcoin uses binary with magic bytes + checksum; JSON keeps everything
// readable with tcpdump/wireshark, which is great for studying.)
package p2p

import (
	"encoding/json"

	"minibtc/internal/core"
)

const (
	ProtocolVersion = 1
	MaxInvPerMsg    = 500 // like Bitcoin: getblocks returns up to 500 hashes
	MaxAddrPerMsg   = 1000
	MaxMessageSize  = 32 << 20
)

const (
	MsgVersion   = "version" // introduction: network, genesis, height, work
	MsgVerack    = "verack"  // "ok, got your version"
	MsgGetAddr   = "getaddr" // "give me addresses of nodes you know"
	MsgAddr      = "addr"    // list of addresses
	MsgInv       = "inv"     // "I have these blocks/txs" (hashes only)
	MsgGetData   = "getdata" // "send me the contents of these hashes"
	MsgNotFound  = "notfound"
	MsgBlock     = "block"
	MsgTx        = "tx"
	MsgGetBlocks = "getblocks" // "here is my locator; what comes after it?"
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
	NodeID     uint64    `json:"nodeId"` // random nonce: detects connections to ourselves
	ListenPort int       `json:"listenPort"`
	Height     int64     `json:"height"`
	Work       string    `json:"work"` // accumulated work (decimal)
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
