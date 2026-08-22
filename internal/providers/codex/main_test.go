package codex

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"testing"
)

// No test in this package may reach the network. Enforced, not assumed.
//
// This exists because I already made the mistake once: the first version
// of the endpoint-override test set an empty override and polled, which
// resolved to production chatgpt.com and sent a fixture bearer there.
// That was caught by reading it. The next one might not be, and the
// exposure is one line away — any test that calls Poll without pointing
// CUX_CODEX_USAGE_ENDPOINT at an httptest server dials the real host
// carrying a real-shaped credential.
//
// So the transport itself refuses. A test that forgets its fake server
// now fails with the address it tried, instead of quietly succeeding
// against a production endpoint.
func TestMain(m *testing.M) {
	var (
		mu      sync.Mutex
		escaped []string
	)

	base := &net.Dialer{}
	http.DefaultTransport.(*http.Transport).DialContext = func(
		ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			host = addr
		}
		if !isLoopback(host) {
			mu.Lock()
			escaped = append(escaped, addr)
			mu.Unlock()
			return nil, fmt.Errorf("test dialled %s; no test in this package may reach the network", addr)
		}
		return base.DialContext(ctx, network, addr)
	}

	code := m.Run()

	mu.Lock()
	defer mu.Unlock()
	if len(escaped) > 0 {
		fmt.Fprintf(os.Stderr,
			"\nFAIL: %d off-loopback dial(s) attempted from this package's tests: %v\n"+
				"A test that reaches the network sends a credential-shaped value to a real host.\n",
			len(escaped), escaped)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}
