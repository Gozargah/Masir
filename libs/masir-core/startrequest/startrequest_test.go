package startrequest

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
)

// TestMain is also the command that dies: it holds a request until it is killed.
func TestMain(m *testing.M) {
	if dir := os.Getenv("HOLD_IN"); dir != "" {
		if _, err := Hold(dir, os.Getuid(), Request{ID: "child", Seconds: 20}); err != nil {
			os.Exit(1)
		}
		_, _ = os.Stdout.WriteString("held")
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestARequestLivesAsLongAsItsCommand(t *testing.T) {
	dir := t.TempDir()
	if _, ok := Live(dir); ok {
		t.Fatal("a request without a file")
	}
	h, err := Hold(dir, os.Getuid(), Request{ID: "a", Seconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := Live(dir); !ok || r != (Request{"a", 30}) {
		t.Fatalf("Live = %v %v", r, ok)
	}
	if _, err := Hold(dir, os.Getuid(), Request{ID: "b", Seconds: 30}); !errors.Is(err, ErrHeld) {
		t.Fatalf("a second command: %v, want ErrHeld", err)
	}
	h.Release()
	if _, ok := Live(dir); ok {
		t.Fatal("a released request counts")
	}
	if _, err := os.Stat(Path(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the file is still there: %v", err)
	}
}

// The daemon removes the request it took while the command still runs.
func TestReleaseLeavesTheNextRequestAlone(t *testing.T) {
	dir := t.TempDir()
	a, err := Hold(dir, os.Getuid(), Request{ID: "a", Seconds: 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(Path(dir)); err != nil {
		t.Fatal(err)
	}
	b, err := Hold(dir, os.Getuid(), Request{ID: "b", Seconds: 20})
	if err != nil {
		t.Fatal(err)
	}
	a.Release()
	if r, ok := Live(dir); !ok || r.ID != "b" {
		t.Errorf("Live = %v %v, want b's request", r, ok)
	}
	b.Release()
	if _, err := os.Stat(Path(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("b's file is still there: %v", err)
	}
}

func TestAKilledCommandLeavesNothingThatCounts(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "HOLD_IN="+dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(out, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	if r, ok := Live(dir); !ok || r.ID != "child" {
		t.Fatalf("the command runs, and Live = %v %v", r, ok)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if _, err := os.Stat(Path(dir)); err != nil {
		t.Fatalf("this needs the file it left: %v", err)
	}
	if _, ok := Live(dir); ok {
		t.Fatal("the request of a dead command counts")
	}
	h, err := Hold(dir, os.Getuid(), Request{ID: "next", Seconds: 20})
	if err != nil {
		t.Fatalf("the leftover is in the way: %v", err)
	}
	h.Release()
}

func TestJunkIsNoRequest(t *testing.T) {
	dir := t.TempDir()
	for _, content := range []string{"", "{", "{}", `{"seconds":20}`} {
		if err := os.WriteFile(Path(dir), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(Path(dir), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := tryLock(f, true); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if _, ok := Live(dir); ok {
			t.Errorf("%q counts as a request", content)
		}
		f.Close()
	}
	_ = os.Remove(Path(dir))
	if err := os.Mkdir(Path(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok := Live(dir); ok {
		t.Error("a directory counts as a request")
	}
}
