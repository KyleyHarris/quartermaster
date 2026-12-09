package logfile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// line is one log line of exactly n bytes, newline included, numbered so a test can tell which
// lines survived.
func line(i, n int) []byte {
	head := fmt.Sprintf(`{"i":%d,"pad":"`, i)
	tail := "\"}\n"
	return []byte(head + strings.Repeat("x", n-len(head)-len(tail)) + tail)
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// The ceiling holds: however much is written, the files on disk total at most the limit times
// one more than the number kept, and no file beyond the number kept appears. Catches a rotation
// that never happens (one file growing for ever) and one that keeps every old file.
func TestTheLogNeverGrowsPastItsCeiling(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway.log")
	l, err := Open(path, 1000, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for i := range 500 {
		if _, err := l.Write(line(i, 100)); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(dir)
	var total int64
	var names []string
	for _, e := range entries {
		info, _ := e.Info()
		total += info.Size()
		names = append(names, e.Name())
	}
	if total > 3*1000 {
		t.Errorf("the log takes %d bytes, past the ceiling of %d", total, 3*1000)
	}
	want := []string{"gateway.log", "gateway.log.1", "gateway.log.2"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("files %v, want %v", names, want)
	}
}

// The newest lines are the ones kept, in order across the files: the last written is at the end
// of the current file, and the files run oldest to newest from FILE.2 to FILE. Catches a rotation
// that gives up the newest lines instead of the oldest, or moves the files the wrong way.
func TestTheOldestLinesAreTheOnesGivenUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	l, err := Open(path, 1000, 2)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 95 {
		if _, err := l.Write(line(i, 100)); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	all := read(t, path+".2") + read(t, path+".1") + read(t, path)
	var got []int
	for _, s := range strings.Split(strings.TrimSpace(all), "\n") {
		var v struct{ I int }
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatalf("a line that is not whole JSON: %q", s)
		}
		got = append(got, v.I)
	}
	// Ten lines of 100 bytes fill a 1000-byte file, so the 95 lines end in a current file of five
	// (90 to 94) and two full files before it (80 to 89, 70 to 79): lines 70 to 94.
	if len(got) != 25 || got[0] != 70 || got[len(got)-1] != 94 {
		t.Fatalf("kept lines %v, want 70 to 94", got)
	}
	for k := 1; k < len(got); k++ {
		if got[k] != got[k-1]+1 {
			t.Fatalf("kept lines out of order or with a gap: %v", got)
		}
	}
}

// A line is never split across two files, however the limit falls: a write that would cross it
// goes whole into the next file. Catches a writer that fills the file to the byte and carries
// the rest of the line over, leaving half a JSON object at each end.
func TestALineIsNeverSplit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	l, err := Open(path, 250, 3)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		if _, err := l.Write(line(i, 100)); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	for _, p := range []string{path, path + ".1", path + ".2", path + ".3"} {
		s := read(t, p)
		if s == "" {
			continue
		}
		if !strings.HasSuffix(s, "\n") || len(s) > 250 {
			t.Errorf("%s holds %d bytes ending %q: a line was split or the limit passed", filepath.Base(p), len(s), s[len(s)-5:])
		}
		for _, ln := range strings.Split(strings.TrimSpace(s), "\n") {
			if !json.Valid([]byte(ln)) {
				t.Errorf("%s holds a broken line %q", filepath.Base(p), ln)
			}
		}
	}
}

// A line longer than the limit on its own is written whole, into a file of its own, and the
// next line starts a new file. Catches a writer that drops such a line, or loops moving files.
func TestALineLongerThanTheLimitIsKeptWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	l, err := Open(path, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	big := line(1, 300)
	for _, b := range [][]byte{line(0, 50), big, line(2, 50)} {
		if _, err := l.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	if got := read(t, path+".1"); got != string(big) {
		t.Errorf("FILE.1 holds %d bytes, want the long line alone (%d)", len(got), len(big))
	}
	if got := read(t, path); got != string(line(2, 50)) {
		t.Errorf("FILE holds %q, want the line after the long one", got)
	}
}

// Restarting adds to the file already there and counts what it holds, so the ceiling holds
// across restarts and the last lines before a restart are not lost. Catches an Open that
// truncates, or one that starts its count at zero and lets the file grow past the limit.
func TestOpeningAgainAddsAndCounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	l, _ := Open(path, 1000, 1)
	for i := range 8 {
		_, _ = l.Write(line(i, 100))
	}
	l.Close()
	l, err := Open(path, 1000, 1)
	if err != nil {
		t.Fatal(err)
	}
	for i := 8; i < 12; i++ {
		_, _ = l.Write(line(i, 100))
	}
	l.Close()
	if n := len(read(t, path)); n != 200 {
		t.Errorf("FILE holds %d bytes after the restart, want 200 (lines 10 and 11)", n)
	}
	if n := len(read(t, path+".1")); n != 1000 {
		t.Errorf("FILE.1 holds %d bytes, want 1000 (lines 0 to 9, the restart's included)", n)
	}
}

// With nothing kept, reaching the limit empties the file: there is one file and it never passes
// the limit. Catches keep 0 being read as "keep every file".
func TestKeepingNothingEmptiesTheFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway.log")
	l, _ := Open(path, 300, 0)
	for i := range 10 {
		_, _ = l.Write(line(i, 100))
	}
	l.Close()
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("%d files, want 1", len(entries))
	}
	if n := len(read(t, path)); n != 100 {
		t.Errorf("FILE holds %d bytes, want 100 (the last line)", n)
	}
}

// Many writers at once, as the gateway's requests are: every line arrives whole and none is lost
// beyond what the ceiling gives up. Run under -race, it also catches unguarded state.
func TestConcurrentWritersKeepLinesWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	l, _ := Open(path, 5000, 50)
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 50 {
				_, _ = l.Write(line(w*1000+i, 100))
			}
		}()
	}
	wg.Wait()
	l.Close()
	seen := map[int]bool{}
	for n := 50; n >= 0; n-- {
		p := path
		if n > 0 {
			p = fmt.Sprintf("%s.%d", path, n)
		}
		for _, s := range strings.Split(strings.TrimSpace(read(t, p)), "\n") {
			if s == "" {
				continue
			}
			var v struct{ I int }
			if err := json.Unmarshal([]byte(s), &v); err != nil {
				t.Fatalf("a broken line %q", s)
			}
			seen[v.I] = true
		}
	}
	// 400 lines of 100 bytes in files of 5000 with 50 kept: nothing is given up.
	if len(seen) != 400 {
		t.Errorf("%d of 400 lines found", len(seen))
	}
}

// A limit or count that makes no sense, and a path that cannot be opened, are refused at Open,
// so the gateway refuses to start rather than run with no log. Catches an Open that defers the
// failure to the first write, where it would be lost.
func TestOpenRefuses(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		path string
		max  int64
		keep int
	}{
		{"a limit of nothing", filepath.Join(dir, "a.log"), 0, 1},
		{"a negative count kept", filepath.Join(dir, "b.log"), 100, -1},
		{"a folder that does not exist", filepath.Join(dir, "no", "such", "c.log"), 100, 1},
		{"a path that is a folder", dir, 100, 1},
	}
	for _, c := range cases {
		if l, err := Open(c.path, c.max, c.keep); err == nil {
			l.Close()
			t.Errorf("%s: opened, want refused", c.name)
		}
	}
}

// The log is readable by its owner alone. Catches a file left readable by every account on the
// machine, which would show who uses the models and when.
func TestTheFileIsTheOwnersAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	l, _ := Open(path, 100, 1)
	for i := range 3 {
		_, _ = l.Write(line(i, 60))
	}
	l.Close()
	for _, p := range []string{path, path + ".1"} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v, want 0600", filepath.Base(p), info.Mode().Perm())
		}
	}
}

// A write after Close fails rather than writing nowhere silently.
func TestWriteAfterCloseFails(t *testing.T) {
	l, _ := Open(filepath.Join(t.TempDir(), "gateway.log"), 100, 1)
	l.Close()
	if _, err := l.Write([]byte("x\n")); err == nil {
		t.Error("a write after Close succeeded")
	}
}

// A file that reaches the limit exactly is not moved; the next byte past it is what moves it.
// Catches an off-by-one either way: a file moved while it still had room, or one let past.
func TestTheLimitIsExact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	l, _ := Open(path, 300, 1)
	for i := range 3 {
		_, _ = l.Write(line(i, 100))
	}
	if _, err := os.Stat(path + ".1"); err == nil {
		t.Fatal("the file was moved at exactly its limit")
	}
	_, _ = l.Write(line(3, 100))
	l.Close()
	if n := len(read(t, path+".1")); n != 300 {
		t.Errorf("FILE.1 holds %d bytes, want 300", n)
	}
	if n := len(read(t, path)); n != 100 {
		t.Errorf("FILE holds %d bytes, want 100", n)
	}
}

// When the files cannot be moved (here the folder stops allowing changes), every line is still
// written, to the file already open, and the move happens at a later write once it can. Catches
// a failed move that loses lines, or leaves the writer with no file at all.
func TestAMoveThatFailsLosesNoLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway.log")
	l, _ := Open(path, 200, 1)
	defer l.Close()
	_, _ = l.Write(line(0, 100))
	_, _ = l.Write(line(1, 100))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	for i := 2; i < 5; i++ {
		if _, err := l.Write(line(i, 100)); err != nil {
			t.Fatalf("line %d was not written while the move failed: %v", i, err)
		}
	}
	if n := len(read(t, path)); n != 500 {
		t.Fatalf("FILE holds %d bytes while the move fails, want all 500", n)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, _ = l.Write(line(5, 100))
	if n := len(read(t, path)); n != 100 {
		t.Errorf("FILE holds %d bytes once the move can happen, want the one new line", n)
	}
	if n := len(read(t, path+".1")); n != 500 {
		t.Errorf("FILE.1 holds %d bytes, want the 500 written while the move failed", n)
	}
}

// sizes is the size of FILE and each kept file, -1 for one that is missing, in that order.
func sizes(path string, keep int) []int64 {
	out := []int64{}
	for n := 0; n <= keep; n++ {
		p := path
		if n > 0 {
			p = fmt.Sprintf("%s.%d", path, n)
		}
		info, err := os.Stat(p)
		if err != nil {
			out = append(out, -1)
			continue
		}
		out = append(out, info.Size())
	}
	return out
}

// The current file deleted while the gateway runs: the next line starts a new file at the path,
// the kept files stay where they were, and the ceiling holds from then on. Catches a writer that
// goes on writing into a file nobody can see, or one whose next rotation finds nothing to move and
// gives up a kept file each time it tries.
func TestADeletedFileIsStartedAgainAndTheKeptFilesStay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	l, _ := Open(path, 300, 3)
	defer l.Close()
	for i := range 11 {
		_, _ = l.Write(line(i, 100))
	}
	if got := fmt.Sprint(sizes(path, 3)); got != "[200 300 300 300]" {
		t.Fatalf("before: sizes %s", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	_, _ = l.Write(line(11, 100))
	if got := fmt.Sprint(sizes(path, 3)); got != "[100 300 300 300]" {
		t.Errorf("after the delete and one line: sizes %s, want a new FILE of 100 and the kept files as they were", got)
	}
	for i := 12; i < 40; i++ {
		_, _ = l.Write(line(i, 100))
	}
	got := sizes(path, 3)
	for _, s := range got {
		if s < 0 || s > 300 {
			t.Fatalf("after 28 more lines: sizes %v, want every file present and within 300", got)
		}
	}
}

// The current file moved away by someone else: the same, and the moved file is left alone.
func TestAFileMovedAwayIsStartedAgain(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway.log")
	l, _ := Open(path, 300, 1)
	defer l.Close()
	_, _ = l.Write(line(0, 100))
	if err := os.Rename(path, filepath.Join(dir, "elsewhere.log")); err != nil {
		t.Fatal(err)
	}
	_, _ = l.Write(line(1, 100))
	if got := read(t, path); got != string(line(1, 100)) {
		t.Errorf("FILE holds %q, want the line written after the move", got)
	}
	if got := read(t, filepath.Join(dir, "elsewhere.log")); got != string(line(0, 100)) {
		t.Errorf("the moved file holds %q, want only the line before the move", got)
	}
}

// No file descriptors left at the moment of a move, as a busy gateway can reach: the line is
// written, nothing moves, and once descriptors are back the next move is a normal one with every
// kept file intact. Catches a rotation that moves the kept files before it knows it can open the
// new one, which leaves the open file renamed up to the last place and the ceiling gone.
func TestNoDescriptorsAtAMoveMovesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	l, _ := Open(path, 300, 3)
	defer l.Close()
	for i := range 12 {
		_, _ = l.Write(line(i, 100))
	}
	if got := fmt.Sprint(sizes(path, 3)); got != "[300 300 300 300]" {
		t.Fatalf("before: sizes %s", got)
	}

	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		t.Fatal(err)
	}
	low := lim
	low.Cur = 64
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low); err != nil {
		t.Skipf("cannot lower the descriptor limit here: %v", err)
	}
	var held []*os.File
	release := func() {
		for _, f := range held {
			_ = f.Close()
		}
		held = nil
		_ = syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim)
	}
	defer release()
	for {
		f, err := os.Open(os.DevNull)
		if err != nil {
			break
		}
		held = append(held, f)
	}
	if _, err := l.Write(line(12, 100)); err != nil {
		t.Fatalf("the line was not written with no descriptors: %v", err)
	}
	release()
	if got := fmt.Sprint(sizes(path, 3)); got != "[400 300 300 300]" {
		t.Fatalf("with no descriptors: sizes %s, want the line in FILE and nothing moved", got)
	}
	_, _ = l.Write(line(13, 100))
	if got := fmt.Sprint(sizes(path, 3)); got != "[100 400 300 300]" {
		t.Errorf("descriptors back: sizes %s, want a normal move", got)
	}
	// The kept files hold the lines in order: FILE.1 the four before the move, FILE.3 the oldest
	// kept.
	if first := strings.SplitN(read(t, path+".1"), "\n", 2)[0]; !strings.HasPrefix(first, `{"i":9,`) {
		t.Errorf("FILE.1 starts %q, want line 9", first)
	}
	if first := strings.SplitN(read(t, path+".3"), "\n", 2)[0]; !strings.HasPrefix(first, `{"i":3,`) {
		t.Errorf("FILE.3 starts %q, want line 3", first)
	}
}

// A file already there that others can read is made the owner's alone at Open, and so is every
// file moved aside after it. Catches a mode set only when the file is created.
func TestAFileOthersCouldReadIsMadeTheOwners(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.log")
	if err := os.WriteFile(path, line(0, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := Open(path, 150, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = l.Write(line(1, 100))
	l.Close()
	for _, p := range []string{path, path + ".1"} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v, want 0600", filepath.Base(p), info.Mode().Perm())
		}
	}
}

// A new file left under its temporary name by a process stopped part way through a move is
// removed when the log is opened again. Catches strays gathering, one name per such stop.
func TestOpeningRemovesANewFileLeftByAStoppedMove(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway.log")
	stray := filepath.Join(dir, ".gateway.log.new-123456")
	other := filepath.Join(dir, ".other.log.new-123456")
	for _, p := range []string{stray, other} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := Open(path, 100, 1)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if _, err := os.Stat(stray); !os.IsNotExist(err) {
		t.Error("the stray new file is still there")
	}
	if _, err := os.Stat(other); err != nil {
		t.Error("another log's file was removed")
	}
}

// Anything but a regular file is refused at Open, before its mode is touched. Catches a device
// such as /dev/null accepted, which can be kept under no ceiling, and, run by an administrator's
// account, made unusable for every other account by the change of mode.
func TestAnythingButARegularFileIsRefused(t *testing.T) {
	before, err := os.Stat(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := Open(os.DevNull, 100, 1); err == nil {
		l.Close()
		t.Error("opened /dev/null")
	} else if !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("refused for %v, want for not being a regular file", err)
	}
	after, err := os.Stat(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	if after.Mode() != before.Mode() {
		t.Errorf("/dev/null's mode changed from %v to %v", before.Mode(), after.Mode())
	}
}

// A path whose folder name holds a pattern character reaches only its own leftover files. Catches
// the leftover names matched as a pattern, where * in a folder's name reaches its neighbours.
func TestLeftoversAreMatchedByNameNotPattern(t *testing.T) {
	root := t.TempDir()
	own := filepath.Join(root, "a*")
	near := filepath.Join(root, "ab")
	for _, d := range []string{own, near} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	nearStray := filepath.Join(near, ".gateway.log.new-1")
	if err := os.WriteFile(nearStray, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := Open(filepath.Join(own, "gateway.log"), 100, 1)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if _, err := os.Stat(nearStray); err != nil {
		t.Error("a leftover in a neighbouring folder was removed")
	}
}
