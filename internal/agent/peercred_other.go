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

// Poza Linuksem agent nie jest wspierany: brak danych peera = odmowa dostępu.
func peerFromContext(context.Context) (PeerCred, bool) { return PeerCred{}, false }

func connContext(ctx context.Context, _ net.Conn) context.Context { return ctx }
