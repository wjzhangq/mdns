package service

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"time"
)

// tailWindow bounds how much of the end of a log file is read to find the
// last lines.
const tailWindow = 1 << 20

// TailFile writes the last n lines of path to w and, when follow is set, keeps
// streaming appended data until stop is closed. A truncated or rotated file
// is reopened from the start.
func TailFile(w io.Writer, path string, n int, follow bool, stop <-chan struct{}) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	start := fi.Size() - tailWindow
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return err
	}
	buf, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	if _, err := w.Write(lastLines(buf, n)); err != nil {
		return err
	}
	if !follow {
		return nil
	}
	offset := start + int64(len(buf))
	chunk := make([]byte, 32*1024)
	for {
		select {
		case <-stop:
			return nil
		case <-time.After(500 * time.Millisecond):
		}
		if cur, err := os.Stat(path); err == nil && (cur.Size() < offset || !os.SameFile(cur, fi)) {
			nf, err := os.Open(path)
			if err != nil {
				continue
			}
			f.Close()
			f, fi, offset = nf, cur, 0
		}
		for {
			nr, err := f.ReadAt(chunk, offset)
			if nr > 0 {
				if _, werr := w.Write(chunk[:nr]); werr != nil {
					return werr
				}
				offset += int64(nr)
			}
			if err != nil {
				break
			}
		}
	}
}

func lastLines(buf []byte, n int) []byte {
	if n <= 0 {
		return buf
	}
	end := len(buf)
	if end > 0 && buf[end-1] == '\n' {
		end--
	}
	idx := end
	for i := 0; i < n; i++ {
		j := bytes.LastIndexByte(buf[:idx], '\n')
		if j < 0 {
			return buf
		}
		idx = j
	}
	return buf[idx+1:]
}

// firstExisting returns the first path that exists.
func firstExisting(paths ...string) (string, error) {
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("no log file found (looked in %v)", paths)
}
