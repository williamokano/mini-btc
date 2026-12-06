package core

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// FileMempoolStore writes the mempool CHECKPOINT to a JSONL file (one tx per
// line), like Bitcoin Core's mempool.dat. Changes between checkpoints live in
// the WAL (mempool_wal.go). The write is atomic: temporary file + rename, so a
// crash midway never corrupts the previous one.
type FileMempoolStore struct{ Path string }

func NewFileMempoolStore(dir string) *FileMempoolStore {
	return &FileMempoolStore{Path: filepath.Join(dir, "mempool.jsonl")}
}

func (f *FileMempoolStore) Save(txs []SavedTx) error {
	tmp := f.Path + ".tmp"
	file, err := os.Create(tmp)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(file)
	enc := json.NewEncoder(w)
	for _, t := range txs {
		if err := enc.Encode(t); err != nil {
			file.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	file.Close()
	return os.Rename(tmp, f.Path)
}

func (f *FileMempoolStore) Load() ([]SavedTx, error) {
	file, err := os.Open(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var out []SavedTx
	sc := bufio.NewScanner(file)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		var t SavedTx
		if json.Unmarshal(sc.Bytes(), &t) == nil && t.Tx != nil {
			out = append(out, t)
		}
	}
	return out, sc.Err()
}
