package task

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// §44: two cux processes on one project must not both win.
//
// Real processes rather than goroutines. A flock is held by an open
// descriptor, and two goroutines in one process can be given the same
// one by the kernel in ways two processes never are -- so an in-process
// race can pass against a lock that does not actually exclude anything.
func TestTwoProcessesRacingForOneTaskProduceExactlyOneOwner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the claimer helper assumes a POSIX home layout")
	}
	isolate(t)

	bin := filepath.Join(t.TempDir(), "claimer")
	build := exec.Command("go", "build", "-o", bin, "./testclaimer")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the claimer: %v\n%s", err, out)
	}

	home := homeDir(t)
	s := openStore(t, projA)
	created, err := s.Create(Task{Title: "the contested task", Intent: IntentReadOnly})
	if err != nil {
		t.Fatal(err)
	}

	const racers = 8
	start := time.Now().Add(750 * time.Millisecond).UnixNano()
	var wg sync.WaitGroup
	results := make([]string, racers)
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cmd := exec.Command(bin, home, ws(projA).Remote, created.ID, "sess-"+itoa(i), projA, itoa64(start))
			out, _ := cmd.CombinedOutput()
			results[i] = strings.TrimSpace(string(out))
		}(i)
	}
	wg.Wait()

	var won []string
	for _, r := range results {
		if strings.HasPrefix(r, "WON") {
			won = append(won, r)
		} else if !strings.HasPrefix(r, "LOST") {
			t.Errorf("a claimer neither won nor lost: %q", r)
		}
	}
	if len(won) != 1 {
		t.Fatalf("%d of %d processes believe they own one task:\n%s",
			len(won), racers, strings.Join(results, "\n"))
	}

	final, err := s.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(won[0], final.Owner.Session.ID) {
		t.Errorf("the winner reported %q but the store holds %q", won[0], final.Owner.Session.ID)
	}
	if final.Owner.Session.Provider != provider.Claude {
		t.Errorf("provider = %q", final.Owner.Session.Provider)
	}
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

// homeDir is the isolated HOME this test's stores resolve against.
func homeDir(t *testing.T) string {
	t.Helper()
	h, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	return h
}
