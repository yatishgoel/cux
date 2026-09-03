package codexruntime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/yatishgoel/cux/internal/appserver"
	"golang.org/x/net/websocket"
)

// ErrSocketOccupied means something already exists at the socket path.
//
// cux does not try to work out whether it is stale. The first version
// did, by dialling: a connect that failed was read as "nobody answers".
// Review showed that also covers "answers, but not right now" -- a
// saturated accept backlog gives ECONNREFUSED on macOS, and mode 0000
// gives EACCES -- and in both cases a LIVE server's socket was
// unlinked, leaving its process running and permanently unreachable,
// because a unix listener does not recreate its file.
//
// A connect cannot tell those apart. So cux stopped asking: the runtime
// id is cux's to choose, an occupied path means the id collided, and
// picking another id is free. Never removing a socket cux did not
// create is a rule that needs no heuristic to be right.
var ErrSocketOccupied = errors.New("codexruntime: something already exists at the socket path")

// ErrForeignServer means the peer on the socket is not the process cux
// started.
var ErrForeignServer = errors.New("codexruntime: the app-server on that socket is not the process cux started")

// requireFreeSocketPath refuses a path that is already taken.
//
// Deliberately does no cleanup at all. Anything there -- a live socket,
// a dead socket, a regular file, a directory, a symlink -- means this
// path is not cux's to use, and the caller picks another.
func requireFreeSocketPath(path string) error {
	_, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("codexruntime: cannot examine %s: %w", path, err)
	}
	return fmt.Errorf("%w: %s", ErrSocketOccupied, path)
}

// socketIdentity is the socket cux created, by device and inode.
type socketIdentity struct {
	dev, ino uint64
	ok       bool
}

// identify records which socket is at a path.
func identify(path string) socketIdentity {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		return socketIdentity{}
	}
	dev, ino, ok := fileIdentity(fi)
	if !ok {
		return socketIdentity{}
	}
	return socketIdentity{dev: dev, ino: ino, ok: true}
}

func (s socketIdentity) sameAs(o socketIdentity) bool {
	return s.ok && o.ok && s.dev == o.dev && s.ino == o.ino
}

// removeOwnSocket unlinks the socket cux created, and only that one.
//
// Identity by device and inode, recorded at start. The first version
// checked only that the path still held *a* socket, which review showed
// is strictly weaker than the check at start time -- and it runs at
// teardown, which is exactly when the path may no longer hold cux's
// socket. A foreign server that took the name would have been unlinked.
//
// The limit of dev+ino, stated because it is real: an inode can be
// REUSED once the original is unlinked. CI demonstrated it on Linux,
// where recreating a socket at the same path got the same inode back.
// That does not weaken the check in production -- cux's server holds
// the socket continuously for the runtime's lifetime, so there is no
// window in which the inode is free to be reused -- but it does mean
// this is identity for a live file, not a durable fingerprint.
func removeOwnSocket(path string, want socketIdentity) error {
	if !want.ok {
		// cux never recorded one, so there is nothing it can prove is
		// its own. Leaving it is the safe answer.
		return nil
	}
	if !identify(path).sameAs(want) {
		// Something else holds the name now. Whatever it is, cux did not
		// put it there.
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("codexruntime: cannot remove cux's own socket: %w", err)
	}
	return nil
}

// dialUnixWebsocket connects to a Codex app-server socket and proves
// the peer is the process cux started.
//
// WebSocket, not NDJSON: Phase 8A established the unix transport speaks
// WebSocket, while stdio speaks NDJSON, and the two are not
// interchangeable.
//
// The peer check is the fix for a TOCTOU review proved end to end.
// Between the path check and the dial, another app-server can bind the
// name -- a user already running `codex app-server` on the same home,
// or cux's own child losing a bind race and dying. cux then dialled the
// stranger, saw a matching codexHome, declared itself CuxOwned over a
// process whose pid it did not know, and on Stop unlinked that server's
// socket and killed the wrong pid.
func dialUnixWebsocket(ctx context.Context, path string, wantPID int) (appserver.Transport, error) {
	var lastErr error
	for {
		select {
		case <-ctx.Done():
			if lastErr == nil {
				lastErr = ctx.Err()
			}
			return nil, fmt.Errorf("codexruntime: the app-server socket never became reachable: %w", lastErr)
		default:
		}

		conn, err := net.DialTimeout("unix", path, time.Second)
		if err != nil {
			lastErr = err
			time.Sleep(25 * time.Millisecond)
			continue
		}
		if wantPID > 0 {
			pid, pErr := peerPID(conn)
			switch {
			case pErr != nil:
				// The platform cannot tell cux who the peer is. Refuse
				// rather than assume: an unverifiable peer is exactly
				// the case this check exists for.
				_ = conn.Close()
				return nil, fmt.Errorf("%w: the peer could not be identified: %v", ErrForeignServer, pErr)
			case !peerBelongsTo(pid, wantPID):
				_ = conn.Close()
				return nil, fmt.Errorf("%w: pid %d is neither the process cux started (%d) "+
					"nor in its process group", ErrForeignServer, pid, wantPID)
			}
		}
		cfg, cErr := websocket.NewConfig("ws://localhost/", "http://localhost/")
		if cErr != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("codexruntime: websocket config: %w", cErr)
		}
		ws, hErr := websocket.NewClient(cfg, conn)
		if hErr != nil {
			_ = conn.Close()
			lastErr = hErr
			time.Sleep(25 * time.Millisecond)
			continue
		}
		// Bound the payload here as well as in Recv: x/net's default is
		// 32MB, and checking after the read has already allocated it is
		// checking too late.
		ws.MaxPayloadBytes = appserver.MaxFrame()
		return &wsTransport{ws: ws}, nil
	}
}

// wsTransport adapts a websocket connection to the client's Transport.
type wsTransport struct {
	ws *websocket.Conn
}

func (w *wsTransport) Send(b []byte) error {
	if len(b) > appserver.MaxFrame() {
		return appserver.ErrFrameTooLargeErr()
	}
	return websocket.Message.Send(w.ws, string(b))
}

func (w *wsTransport) Recv() ([]byte, error) {
	var s string
	if err := websocket.Message.Receive(w.ws, &s); err != nil {
		return nil, err
	}
	if len(s) > appserver.MaxFrame() {
		return nil, appserver.ErrFrameTooLargeErr()
	}
	return []byte(s), nil
}

func (w *wsTransport) Close() error { return w.ws.Close() }

// peerBelongsTo reports whether the process on the socket is the one cux
// started, or a descendant of it.
//
// StartRuntime makes the spawned process a process-group leader, so its
// group id equals its pid and every descendant inherits that group. The
// question "is this peer ours" therefore has an OS answer that does not
// depend on timing, on process names, or on trusting the peer.
//
// Fails CLOSED. If the group cannot be read, or the spawned process is
// somehow not the leader -- which would mean setProcessGroup did not take
// effect, as on a platform without process groups -- the only accepted
// peer is the spawned pid itself. That is the pre-V1 rule: strict, and
// the safe direction to be wrong in.
func peerBelongsTo(peer, spawned int) bool {
	if peer <= 0 || spawned <= 0 {
		return false
	}
	if peer == spawned {
		return true
	}
	// The spawned process must actually lead the group, or the group id
	// proves nothing about who started what.
	if leader, err := processGroupOf(spawned); err != nil || leader != spawned {
		return false
	}
	group, err := processGroupOf(peer)
	if err != nil {
		return false
	}
	return group == spawned
}
