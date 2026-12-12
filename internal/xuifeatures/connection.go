package xuifeatures

import (
	"context"
	"net"
	"net/netip"
)

// WebSocket exposes authenticated liveness and the underlying peer address.
// Other transports retain their normal connection lifetime and idle policy.
type WebSocket interface {
	XUISource() netip.Addr
	XUIWatch(context.Context, func())
	XUIRevoke()
}

func AdmitConnection(ctx context.Context, cancel context.CancelFunc, conn net.Conn, inbound, id, email string) (context.Context, func(), error) {
	if Current == nil {
		return ctx, func() {}, nil
	}
	ws, websocket := conn.(WebSocket)
	source := ParseAddr(conn.RemoteAddr())
	timeout := SilentTimeout
	if websocket {
		source = ws.XUISource()
	} else {
		timeout = 0
	}
	client, lease, err := Current.Authorized(inbound, id, email, source, timeout, func() {
		cancel()
		if websocket {
			ws.XUIRevoke()
		} else {
			_ = conn.Close()
		}
	})
	if err != nil {
		return ctx, func() {}, err
	}
	ctx = WithClient(ctx, client)
	if lease == nil {
		return ctx, func() {}, nil
	}
	if websocket && lease.timeout > 0 {
		ws.XUIWatch(ctx, lease.Touch)
	}
	return ctx, lease.Release, nil
}
