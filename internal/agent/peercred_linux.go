//go:build linux

package agent

import (
	"context"
	"net"
	"syscall"
)

type peerKey struct{}

// PeerCred contains process credentials for the other end of the socket
// (SO_PEERCRED, supplied by the kernel).
type PeerCred struct {
	UID uint32
	GID uint32
	PID int32
}

func peerFromContext(ctx context.Context) (PeerCred, bool) {
	p, ok := ctx.Value(peerKey{}).(PeerCred)
	return p, ok
}

// connContext stores peer credentials in the connection context (http.Server.ConnContext).
func connContext(ctx context.Context, c net.Conn) context.Context {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return ctx
	}
	rc, err := uc.SyscallConn()
	if err != nil {
		return ctx
	}
	var cred *syscall.Ucred
	_ = rc.Control(func(fd uintptr) {
		cred, _ = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if cred == nil {
		return ctx
	}
	return context.WithValue(ctx, peerKey{}, PeerCred{UID: cred.Uid, GID: cred.Gid, PID: cred.Pid})
}
