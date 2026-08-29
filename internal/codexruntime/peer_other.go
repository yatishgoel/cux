//go:build !darwin && !linux

package codexruntime

import (
	"fmt"
	"net"
)

// peerPID has no portable answer here.
//
// It returns an error rather than a guess, and dialUnixWebsocket treats
// an unidentifiable peer as foreign — so on a platform where cux cannot
// prove who it is talking to, it refuses instead of assuming. Windows
// does not use this transport at all.
func peerPID(net.Conn) (int, error) {
	return 0, fmt.Errorf("peer identity is not available on this platform")
}
