package main

import (
	"errors"
	"os"
	"sync"
)

// rotatingFile appends to path and, once a write would push it past max,
// moves it to <path>.1 (replacing the previous one) and starts a new file.
type rotatingFile struct {
	mu   sync.Mutex
	path string
	max  int64
	f    *os.File
	size int64
}

func openRotating(path string, max int64) (*rotatingFile, error) {
	r := &rotatingFile{path: path, max: max}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *rotatingFile) open() error {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	r.f, r.size = f, fi.Size()
	return nil
}

func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f != nil && r.size > 0 && r.size+int64(len(p)) > r.max {
		// Close before renaming: Windows cannot rename an open file.
		r.f.Close()
		r.f = nil
		_ = os.Rename(r.path, r.path+".1")
		_ = r.open()
	}
	if r.f == nil {
		if err := r.open(); err != nil {
			return 0, errors.Join(errors.New("log file unavailable"), err)
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}
