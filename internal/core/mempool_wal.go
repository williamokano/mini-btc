package core

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Mempool write-ahead log.
//
// Every change becomes a line in an append-only log AT THE MOMENT it happens
// ("add" when the tx enters, "del" when it leaves). Every so often a checkpoint
// writes the whole state (mempool.jsonl) and restarts the log.
//
// Durability vs. throughput ("group commit"): records go into a buffer and,
// every FsyncInterval, the buffer is written and synced (fsync) in one go.
// An abrupt crash loses at most that interval. FsyncInterval = 0 does an
// fsync on every record (maximum durability, lowest throughput).
//
// Checkpointing without locking the mempool: the WAL is rotated (mempool.wal ->
// mempool.wal.old, instantaneous), the snapshot is written atomically and only
// then is the .old deleted. Replay is idempotent (adding something that exists
// and deleting something that does not are harmless), so a crash at any point
// is safe: recovery = snapshot + wal.old + wal, in that order.

type walRecord struct {
	Op    string    `json:"op"` // "add" | "del"
	Tx    *Tx       `json:"tx,omitempty"`
	ID    Hash      `json:"id,omitempty"`
	Added time.Time `json:"added,omitempty"`
}

// MempoolJournal receives mempool changes as soon as they happen.
type MempoolJournal interface {
	RecordAdd(tx *Tx, added time.Time)
	RecordDel(id Hash)
}

type MempoolWAL struct {
	dir           string
	FsyncInterval time.Duration

	mu      sync.Mutex
	f       *os.File
	w       *bufio.Writer
	records int // records since the last checkpoint
	dirty   bool
	err     error
	stop    chan struct{}
	done    chan struct{}
}

func (j *MempoolWAL) walPath() string  { return filepath.Join(j.dir, "mempool.wal") }
func (j *MempoolWAL) oldPath() string  { return filepath.Join(j.dir, "mempool.wal.old") }
func (j *MempoolWAL) snapPath() string { return filepath.Join(j.dir, "mempool.jsonl") }

// OpenMempoolWAL opens (or creates) the WAL in the directory and starts the group commit.
func OpenMempoolWAL(dir string, fsyncInterval time.Duration) (*MempoolWAL, error) {
	j := &MempoolWAL{dir: dir, FsyncInterval: fsyncInterval, stop: make(chan struct{}), done: make(chan struct{})}
	f, err := os.OpenFile(j.walPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	j.f, j.w = f, bufio.NewWriterSize(f, 256<<10)
	if fsyncInterval > 0 {
		go j.syncLoop()
	} else {
		close(j.done)
	}
	return j, nil
}

func (j *MempoolWAL) append(r walRecord) {
	data, err := json.Marshal(r)
	if err != nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.err != nil {
		return
	}
	j.w.Write(append(data, '\n'))
	j.records++
	j.dirty = true
	if j.FsyncInterval == 0 {
		j.syncLocked()
	}
}

func (j *MempoolWAL) RecordAdd(tx *Tx, added time.Time) {
	j.append(walRecord{Op: "add", Tx: tx, Added: added})
}
func (j *MempoolWAL) RecordDel(id Hash) { j.append(walRecord{Op: "del", ID: id}) }

func (j *MempoolWAL) syncLocked() {
	if !j.dirty {
		return
	}
	if err := j.w.Flush(); err != nil {
		j.err = err
		return
	}
	if err := j.f.Sync(); err != nil {
		j.err = err
		return
	}
	j.dirty = false
}

func (j *MempoolWAL) syncLoop() {
	defer close(j.done)
	t := time.NewTicker(j.FsyncInterval)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			j.mu.Lock()
			j.syncLocked()
			j.mu.Unlock()
		case <-j.stop:
			return
		}
	}
}

// Records reports how many records the WAL has accumulated since the last checkpoint.
func (j *MempoolWAL) Records() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.records
}

// Checkpoint writes the full state and restarts the log.
func (j *MempoolWAL) Checkpoint(snapshot func() []SavedTx) error {
	// 1. rotate: anything arriving from now on goes to a new WAL
	j.mu.Lock()
	j.syncLocked()
	j.f.Close()
	if err := os.Rename(j.walPath(), j.oldPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		j.mu.Unlock()
		return err
	}
	f, err := os.OpenFile(j.walPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		j.mu.Unlock()
		return err
	}
	j.f, j.w, j.records = f, bufio.NewWriterSize(f, 256<<10), 0
	j.mu.Unlock()

	// 2. atomic snapshot (includes everything that was in the old WAL)
	if err := (&FileMempoolStore{Path: j.snapPath()}).Save(snapshot()); err != nil {
		return err
	}
	// 3. the old WAL is already contained in the snapshot
	return os.Remove(j.oldPath())
}

// Close does the final fsync and stops the group commit.
func (j *MempoolWAL) Close() error {
	if j.FsyncInterval > 0 {
		close(j.stop)
		<-j.done
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.syncLocked()
	return j.f.Close()
}

// LoadMempoolState rebuilds the saved mempool: snapshot + wal.old + wal.
func LoadMempoolState(dir string) ([]SavedTx, int, error) {
	snap, err := NewFileMempoolStore(dir).Load()
	if err != nil {
		return nil, 0, err
	}
	order := []Hash{}
	byID := map[Hash]SavedTx{}
	put := func(s SavedTx) {
		id := s.Tx.ID()
		if _, ok := byID[id]; !ok {
			order = append(order, id)
		}
		byID[id] = s
	}
	for _, s := range snap {
		put(s)
	}
	replayed := 0
	for _, name := range []string{"mempool.wal.old", "mempool.wal"} {
		f, err := os.Open(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 8<<20)
		for sc.Scan() {
			var r walRecord
			if json.Unmarshal(sc.Bytes(), &r) != nil {
				break // last line cut off by a crash: the rest is discarded
			}
			replayed++
			switch r.Op {
			case "add":
				if r.Tx != nil {
					put(SavedTx{Tx: r.Tx, Added: r.Added})
				}
			case "del":
				delete(byID, r.ID)
			}
		}
		f.Close()
	}
	out := make([]SavedTx, 0, len(byID))
	for _, id := range order {
		if s, ok := byID[id]; ok {
			out = append(out, s)
		}
	}
	return out, replayed, nil
}
