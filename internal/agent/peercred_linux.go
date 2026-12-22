//go:build linux

package agent

import (
	"context"
	"net"
	"syscall"
)

type peerKey struct{}

// PeerCred to dane procesu po drugiej stronie gniazda (SO_PEERCRED, ustawiane przez jądro).
type PeerCred struct {
	UID uint32
	GID uint32
	PID int32
}

func peerFromContext(ctx context.Context) (PeerCred, bool) {
	p, ok := ctx.Value(peerKey{}).(PeerCred)
	return p, ok
}

// connContext zapisuje dane peera w kontekście połączenia (http.Server.ConnContext).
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
