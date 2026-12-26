//go:build !unix

package localsend

import "syscall"

func reuseAddr(network, address string, c syscall.RawConn) error {
	return nil
}
