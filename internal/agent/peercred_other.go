//go:build !linux

package agent

import (
	"context"
	"net"
)

type peerKey struct{}

type PeerCred struct {
	UID uint32
	GID uint32
	PID int32
}

// The agent is unsupported outside Linux: without peer credentials, access is denied.
func peerFromContext(context.Context) (PeerCred, bool) { return PeerCred{}, false }

func connContext(ctx context.Context, _ net.Conn) context.Context { return ctx }
