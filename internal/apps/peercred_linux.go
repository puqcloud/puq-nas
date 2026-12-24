// SPDX-License-Identifier: GPL-3.0-or-later

package apps

import (
	"context"
	"net"
	"net/http"
	"syscall"
)

type udsPeerCredKey struct{}

// UDSPeerCredentials holds kernel-verified Linux SO_PEERCRED metadata for an apps.sock connection.
type UDSPeerCredentials struct {
	UID int
	GID int
	PID int
}

func udsPeerCredFromContext(ctx context.Context) (UDSPeerCredentials, bool) {
	if ctx == nil {
		return UDSPeerCredentials{}, false
	}
	v, ok := ctx.Value(udsPeerCredKey{}).(UDSPeerCredentials)
	return v, ok
}

// AttachUnixPeerCredConnContext configures srv.ConnContext to record SO_PEERCRED for Unix domain socket clients.
func AttachUnixPeerCredConnContext(srv *http.Server) {
	if srv == nil {
		return
	}
	srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		uc, ok := c.(*net.UnixConn)
		if !ok {
			return ctx
		}
		rawConn, err := uc.SyscallConn()
		if err != nil {
			return ctx
		}
		var cred UDSPeerCredentials
		var sockErr error
		ctrlErr := rawConn.Control(func(fd uintptr) {
			ucred, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
			if err != nil {
				sockErr = err
				return
			}
			cred = UDSPeerCredentials{
				UID: int(ucred.Uid),
				GID: int(ucred.Gid),
				PID: int(ucred.Pid),
			}
		})
		if ctrlErr != nil || sockErr != nil {
			return ctx
		}
		return context.WithValue(ctx, udsPeerCredKey{}, cred)
	}
}
