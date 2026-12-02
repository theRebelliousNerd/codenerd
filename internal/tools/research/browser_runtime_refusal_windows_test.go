package research

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWaitResearchControlEndpoint_WindowsConnectExRefusal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		errno error
		want  error
	}{
		{name: "refused", errno: windows.WSAECONNREFUSED},
		{name: "unreachable", errno: windows.WSAENETUNREACH, want: windows.WSAENETUNREACH},
		{name: "canceled", errno: windows.WSAECONNREFUSED, want: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			err := waitResearchControlEndpoint(ctx, "ws://127.0.0.1:9222", func(context.Context, string, string) (net.Conn, error) {
				if tc.want == context.Canceled {
					cancel()
				}
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connectex", tc.errno)}
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("probe error = %v, want %v", err, tc.want)
			}
		})
	}
}
