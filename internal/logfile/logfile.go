// Package logfile is a log file with a ceiling (D-019). When the file reaches its size limit it
// is moved aside as FILE.1, the older ones move up to FILE.2 and so on, the oldest past the number
// kept is given up, and writing starts again in an empty FILE. The most the log takes on disk is
// the limit times one more than the number kept, however long the gateway runs.
//
// Nothing in the gateway's log is the only record of something that matters: every refusal and
// failure is also answered to the client that met it, and shares are decided from the
// scheduler's own state, never from the log. So the oldest lines are the ones given up.
//
// The file belongs to one process. Two writers on one path each keep their own count, and the
// one that did not move the file goes on writing into FILE.1 until it next looks at the path.
package logfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// mode is the files' mode: the log names clients and roles and when they used the models, which
// is nobody else's business on a shared machine.
const mode = 0o600

// File is an io.Writer that keeps its file under a size limit. It is safe for concurrent use.
// Each Write lands whole in one file: a line is never split across a move, so every file holds
// only whole lines when each Write is one line, as the gateway's JSON log is.
type File struct {
	mu   sync.Mutex
	path string
	max  int64
	keep int
	f    *os.File
	size int64
}

// Open opens path for appending, creating it if it is missing, with a limit of maxBytes and keep
// old files kept beside it. A file already there is added to, and counts toward the limit, so a
// restart neither loses the last lines nor lets the file grow past the limit; its mode is set to
// the owner's alone, whoever made it, so a file this account does not own is refused, and so is
// anything but a regular file.
func Open(path string, maxBytes int64, keep int) (*File, error) {
	if maxBytes < 1 {
		return nil, fmt.Errorf("log limit %d is below 1 byte", maxBytes)
	}
	if keep < 0 {
		return nil, fmt.Errorf("log files kept %d is below 0", keep)
	}
	f, size, err := openAt(path)
	if err != nil {
		return nil, err
	}
	// A new file a move had made but not yet put in place when its process was stopped is left
	// under its temporary name. It is empty and this process owns the log (see the package
	// comment), so it is removed here rather than left to gather one name per such stop.
	// The names are matched by their start, not as a pattern, so a path holding *, ? or [ reaches
	// only its own files.
	if entries, err := os.ReadDir(filepath.Dir(path)); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), tempPrefix(path)) {
				_ = os.Remove(filepath.Join(filepath.Dir(path), e.Name()))
			}
		}
	}
	return &File{path: path, max: maxBytes, keep: keep, f: f, size: size}, nil
}

// tempPrefix is how the name of a new file a move is making begins, beside the log.
func tempPrefix(path string) string {
	return "." + filepath.Base(path) + ".new-"
}

// openAt opens the file at path for appending, makes it the owner's alone, and says its size.
// Anything but a regular file (a device such as /dev/null, a pipe) is refused before its mode is
// touched: it cannot be kept under a ceiling, and changing a device's mode, which an
// administrator's account could, would break it for every other account on the machine.
func openAt(path string) (*os.File, int64, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, mode)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, fmt.Errorf("%s is not a regular file", path)
	}
	// The mode given to OpenFile applies only to a file it creates; one made earlier by something
	// else (a shell redirect) keeps its own, so it is set here.
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, info.Size(), nil
}

// Write writes p to the current file. Before it, two things are put right: a current file that is
// no longer at its path (deleted or moved by someone else) is replaced by a new one there, so the
// lines stay where they can be read; and a file p would take past the limit is moved aside. A
// write larger than the limit on its own goes into a file of its own rather than being split or
// dropped. When either step fails, the write still goes to the file already open, so a problem
// with the files costs the ceiling for a while, never a line; the step is tried again at the next
// write.
func (l *File) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return 0, errors.New("log file is closed")
	}
	if !l.atPath() {
		_ = l.reopen()
	} else if l.size > 0 && l.size+int64(len(p)) > l.max {
		_ = l.rotate()
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

// atPath says whether the open file is still the one at the path. Looking on every line costs two
// system calls (the path's details and the open file's), against requests that each take a
// model's time.
func (l *File) atPath() bool {
	at, err := os.Stat(l.path)
	if err != nil {
		return false
	}
	open, err := l.f.Stat()
	return err == nil && os.SameFile(at, open)
}

// reopen starts writing to the file at the path, for an open file that is no longer there. The
// kept files are left as they are: nothing at the path means nothing to move, and moving them
// anyway would give one up for no line.
func (l *File) reopen() error {
	f, size, err := openAt(l.path)
	if err != nil {
		return err
	}
	_ = l.f.Close()
	l.f, l.size = f, size
	return nil
}

// rotate moves the files up one place and starts an empty current file.
//
// The step that can fail for want of resources, making the new file, comes first, under a
// temporary name beside the log: when it fails, nothing has moved, and the next write tries
// again with every kept file where it was. Only then are the files moved: each kept file up one
// place (a rename replaces the file already at its new name, so the oldest kept is given up by
// the move onto it), the current one to FILE.1 while still open, which keeps it writable under
// its new name, and the new one to the path. A rename that fails part way leaves the open file
// to write to, and the path then holds no file or not the open one, which the next write puts
// right by opening a file there, without moving the kept files again.
func (l *File) rotate() error {
	if l.keep == 0 {
		// Nothing is kept: the file starts again empty.
		if err := l.f.Truncate(0); err != nil {
			return err
		}
		l.size = 0
		return nil
	}
	next, err := os.CreateTemp(filepath.Dir(l.path), tempPrefix(l.path)+"*")
	if err != nil {
		return err
	}
	discard := func() {
		_ = next.Close()
		_ = os.Remove(next.Name())
	}
	if err := next.Chmod(mode); err != nil {
		discard()
		return err
	}
	for i := l.keep - 1; i >= 1; i-- {
		if err := os.Rename(l.name(i), l.name(i+1)); err != nil && !errors.Is(err, os.ErrNotExist) {
			discard()
			return err
		}
	}
	if err := os.Rename(l.path, l.name(1)); err != nil {
		discard()
		return err
	}
	if err := os.Rename(next.Name(), l.path); err != nil {
		// The current file is FILE.1 now and stays open: lines go on there, and the next write
		// finds nothing at the path and opens a file there without moving anything.
		discard()
		return err
	}
	_ = l.f.Close()
	l.f, l.size = next, 0
	return nil
}

// name is the path of the n-th older file.
func (l *File) name(n int) string {
	return fmt.Sprintf("%s.%d", l.path, n)
}

// Close closes the current file. Writes after it fail.
func (l *File) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
