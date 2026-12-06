package core

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// FileMempoolStore grava o CHECKPOINT da mempool num arquivo JSONL (uma tx
// por linha), como o mempool.dat do Bitcoin Core. As mudanças entre
// checkpoints ficam no WAL (mempool_wal.go). A escrita é atômica: arquivo
// temporário + rename, então uma queda no meio nunca corrompe o anterior.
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
