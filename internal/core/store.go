package core

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Store: arquivo append-only com um bloco JSON por linha. Os blocos são
// gravados na ordem em que entram na árvore, então o pai sempre vem antes do
// filho e a cadeia pode ser reconstruída relendo o arquivo.
type Store struct {
	mu sync.Mutex
	f  *os.File
	w  *bufio.Writer
}

func OpenStore(dir string) (*Store, []*Block, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	path := filepath.Join(dir, "blocks.jsonl")
	var blocks []*Block
	if f, err := os.Open(path); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			var b Block
			if err := json.Unmarshal(sc.Bytes(), &b); err != nil {
				break // linha truncada (crash no meio da escrita): ignora o resto
			}
			blocks = append(blocks, &b)
		}
		f.Close()
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, nil, err
	}
	return &Store{f: f, w: bufio.NewWriter(f)}, blocks, nil
}

func (s *Store) Append(b *Block) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	s.w.Write(data)
	s.w.WriteByte('\n')
	return s.w.Flush()
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.w.Flush()
	return s.f.Close()
}
