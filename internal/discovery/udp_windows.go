//go:build windows

package discovery

import (
	"context"
	"fmt"
	"net"
	"syscall"

	"golang.org/x/sys/windows"
)

// ListenUDPReuse binds a UDP4 PacketConn with SO_REUSEADDR and SO_BROADCAST enabled
// via net.ListenConfig.Control so multiple local LANShare instances can bind and
// listen on the same discovery port reliably on Windows.
func ListenUDPReuse(ctx context.Context, addr string) (net.PacketConn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	lc := net.ListenConfig{
		Control: func(network, address string, c syscall.RawConn) error {
			var sockErr error
			ctrlErr := c.Control(func(fd uintptr) {
				handle := windows.Handle(fd)
				if err := windows.SetsockoptInt(handle, windows.SOL_SOCKET, windows.SO_REUSEADDR, 1); err != nil {
					sockErr = fmt.Errorf("setsockopt SO_REUSEADDR: %w", err)
					return
				}
				if err := windows.SetsockoptInt(handle, windows.SOL_SOCKET, windows.SO_BROADCAST, 1); err != nil {
					sockErr = fmt.Errorf("setsockopt SO_BROADCAST: %w", err)
					return
				}
			})
			if ctrlErr != nil {
				return ctrlErr
			}
			return sockErr
		},
	}
	conn, err := lc.ListenPacket(ctx, "udp4", addr)
	if err != nil {
		return nil, fmt.Errorf("listen udp4 %q with SO_REUSEADDR: %w", addr, err)
	}
	return conn, nil
}
