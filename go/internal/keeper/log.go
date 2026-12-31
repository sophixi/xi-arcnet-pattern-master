package keeper

import (
	"os"
	"sync"
)

const maxLog = 5 << 20

// Log is a file that starts over when it gets big; the one before stays beside it as .old.
type Log struct {
	path string
	mu   sync.Mutex
	f    *os.File
	size int64
}

// OpenLog adds to the file at path.
func OpenLog(path string) (*Log, error) {
	l := &Log{path: path}
	return l, l.open()
}

func (l *Log) open() error {
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	l.f, l.size = f, 0
	if s, err := f.Stat(); err == nil {
		l.size = s.Size()
	}
	return nil
}

func (l *Log) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil && l.size+int64(len(b)) > maxLog {
		l.f.Close()
		l.f = nil
		os.Rename(l.path, l.path+".old") // refused while someone reads it on Windows: it goes on in the same file
	}
	if l.f == nil { // also when it couldn't be opened the last time
		if err := l.open(); err != nil {
			return 0, err
		}
	}
	n, err := l.f.Write(b)
	l.size += int64(n)
	return n, err
}

// Close ends it.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	return l.f.Close()
}
