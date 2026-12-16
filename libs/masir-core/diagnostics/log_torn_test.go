package diagnostics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAppendRepairsTornTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "masir-daemon.log")
	torn := `{"time":"2026-01-01T00:00:00Z","level":"error","component":"daemon","action":"torn"`
	if err := os.WriteFile(path, []byte(torn), 0o600); err != nil {
		t.Fatal(err)
	}
	first := Entry{Time: time.Now(), Level: "error", Component: "daemon", Action: "fresh1", Detail: "first valid failure"}
	if err := Append(path, first); err != nil {
		t.Fatal(err)
	}
	rows, err := Recent(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Action != "fresh1" {
		t.Fatalf("after first Append over torn tail: rows=%+v", rows)
	}
	second := Entry{Time: time.Now(), Level: "error", Component: "daemon", Action: "fresh2", Detail: "second valid failure"}
	if err := Append(path, second); err != nil {
		t.Fatal(err)
	}
	rows, err = Recent(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Action != "fresh1" || rows[1].Action != "fresh2" {
		t.Fatalf("after second Append: rows=%+v", rows)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "torn") || !strings.HasSuffix(string(data), "\n") {
		t.Fatalf("torn tail was not repaired: %q", data)
	}
}

func TestAppendRepairsTornTailAfterCompleteRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "masir-daemon.log")
	if err := Append(path, Entry{Time: time.Now(), Level: "error", Component: "daemon", Action: "old", Detail: "old failure"}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"time":"2026-01-01T00:00:00Z","level":"error","component":"daemon"`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := Append(path, Entry{Time: time.Now(), Level: "error", Component: "daemon", Action: "fresh", Detail: "fresh failure"}); err != nil {
		t.Fatal(err)
	}
	rows, err := Recent(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Action != "old" || rows[1].Action != "fresh" {
		t.Fatalf("rows = %+v, want old then fresh", rows)
	}
}

func TestAppendAndRecentConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "masir-daemon.log")
	if err := os.WriteFile(path, []byte(`{"time":"2026-01-01T00:00:00Z","level":"error"`), 0o600); err != nil {
		t.Fatal(err)
	}
	const count = 40
	errs := make(chan error, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := Recent(path, 100); err != nil {
				select {
				case errs <- err:
				default:
				}
				return
			}
		}
	}()
	for i := 0; i < count; i++ {
		if err := Append(path, Entry{Time: time.Now(), Level: "error", Component: "daemon",
			Action: "concurrent", Detail: strings.Repeat("x", 32)}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	close(stop)
	<-done
	select {
	case err := <-errs:
		t.Fatalf("concurrent Recent failed: %v", err)
	default:
	}
	rows, err := Recent(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != count {
		t.Fatalf("rows = %d, want %d", len(rows), count)
	}
}
