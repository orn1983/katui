package katui

import (
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"
)

const payloadQuota = 128 << 20

var errPayloadQuota = errors.New("complete payload unavailable: temporary storage limit reached")

// All native browser sessions and Web readers share one directory and quota.
type payloadPool struct {
	mu       sync.Mutex
	dir      string
	limit    int64
	used     atomic.Int64
	files    map[string]*payloadFile
	shutdown bool
}

type payloadStore struct {
	*payloadPool
	borrowed bool
	closed   bool
	missed   atomic.Uint64
	// The event loop can queue unlinks even while a spill write holds mu.
	discardMu  sync.Mutex
	discards   []string
	discarding bool
}

type payloadFile struct {
	owner  *payloadStore
	size   int64
	leases int
	evict  bool
}

type payloadReader struct {
	*os.File
	store *payloadStore
	path  string
	once  sync.Once
	err   error
}

func newPayloadStore(dir string, limit int64) *payloadStore {
	return &payloadStore{payloadPool: &payloadPool{dir: dir, limit: limit, files: make(map[string]*payloadFile)}}
}

// Closing a native session releases its files, even for pending reader updates.
// Only the server (or standalone terminal) owns the pool itself.
func (s *payloadStore) session() *payloadStore {
	if s == nil {
		return newPayloadStore("", 0)
	}
	return &payloadStore{payloadPool: s.payloadPool, borrowed: true}
}

func (s *payloadStore) save(value []byte) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.shutdown {
		return "", os.ErrClosed
	}
	size := int64(len(value))
	if size > s.limit-s.used.Load() {
		s.missed.Add(1)
		return "", errPayloadQuota
	}
	f, err := os.CreateTemp(s.dir, "payload-*")
	if err != nil {
		return "", err
	}
	path := f.Name()
	// Keep a conservative reservation if both writing and cleanup fail.
	s.files[path] = &payloadFile{owner: s, size: size}
	s.used.Add(size)
	_, writeErr := f.Write(value)
	if err = errors.Join(writeErr, f.Close()); err != nil {
		s.removeLocked(path)
		return "", err
	}
	return path, nil
}

func (s *payloadStore) open(path string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.files[path]
	if s.closed || s.shutdown || entry == nil || entry.owner != s || entry.evict {
		return nil, os.ErrNotExist
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || info.Size() != entry.size {
		_ = file.Close()
		return nil, errors.New("retained payload is incomplete")
	}
	entry.leases++
	return &payloadReader{File: file, store: s, path: path}, nil
}

func (r *payloadReader) Close() error {
	r.once.Do(func() {
		r.err = r.File.Close()
		s := r.store
		s.mu.Lock()
		defer s.mu.Unlock()
		entry := s.files[r.path]
		entry.leases--
		if entry.evict && entry.leases == 0 {
			s.removeLocked(r.path)
			s.cleanupLocked()
		}
	})
	return r.err
}

func (s *payloadStore) remove(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeLocked(path)
	s.cleanupLocked()
}

func (s *payloadStore) discard(path string) {
	s.discardMu.Lock()
	s.discards = append(s.discards, path)
	if s.discarding {
		s.discardMu.Unlock()
		return
	}
	s.discarding = true
	s.discardMu.Unlock()
	go func() {
		for {
			s.discardMu.Lock()
			paths := s.discards
			s.discards = nil
			if len(paths) == 0 {
				s.discarding = false
				s.discardMu.Unlock()
				return
			}
			s.discardMu.Unlock()
			for _, path := range paths {
				s.remove(path)
			}
		}
	}()
}

func (s *payloadStore) removeLocked(path string) {
	entry := s.files[path]
	if entry == nil || entry.owner != s && !s.shutdown {
		return
	}
	entry.evict = true
	if entry.leases != 0 {
		return
	}
	if err := os.Remove(path); err == nil || errors.Is(err, os.ErrNotExist) {
		delete(s.files, path)
		s.used.Add(-entry.size)
	}
}

func (s *payloadStore) cleanupLocked() {
	if s.shutdown && len(s.files) == 0 && s.dir != "" {
		_ = os.RemoveAll(s.dir)
	}
}

func (s *payloadStore) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if !s.borrowed {
		s.shutdown = true
	}
	for path := range s.files {
		s.removeLocked(path)
	}
	s.cleanupLocked()
}
