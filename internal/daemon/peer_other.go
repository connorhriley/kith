//go:build !darwin && !linux

package daemon

import "net"

func verifyPeerUID(conn net.Conn) error {
	return nil
}
