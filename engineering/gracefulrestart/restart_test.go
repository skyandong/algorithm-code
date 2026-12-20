//go:build linux

package gracefulrestart_test

import (
	"context"
	"net"
	"net/http"
	"testing"

	"github.com/skyandong/go-code/engineering/gracefulrestart"
)

type oneErrorServer struct{ calls int }

func (*oneErrorServer) Serve(net.Listener) error       { return http.ErrHandlerTimeout }
func (*oneErrorServer) Shutdown(context.Context) error { return nil }
func (*oneErrorServer) Close() error                   { return nil }

func TestValidationAndCleanShutdown(t *testing.T) {
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var server gracefulrestart.Server = gracefulrestart.NewHTTP(http.NotFoundHandler())
	for _, c := range []struct {
		name   string
		ctx    context.Context
		cfg    gracefulrestart.Config
		server gracefulrestart.Server
	}{
		{"nil context", nil, gracefulrestart.Config{Listener: ln}, server},
		{"nil server", context.Background(), gracefulrestart.Config{Listener: ln}, nil},
		{"both addresses", context.Background(), gracefulrestart.Config{Listener: ln, Address: "127.0.0.1:0"}, server},
		{"negative timeout", context.Background(), gracefulrestart.Config{Listener: ln, ShutdownWait: -1}, server},
		{"empty handoff is normal launch", context.Background(), gracefulrestart.Config{Listener: ln}, &oneErrorServer{}},
		{"nil listener", context.Background(), gracefulrestart.Config{}, server},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Force the empty-handoff process path to fail before accepting on
			// the shared test listener, exercising validation and cleanup only.
			cfg := c.cfg
			if c.name == "empty handoff is normal launch" {
				cfg.StartupTimeout = 1
			}
			err := gracefulrestart.Run(c.ctx, cfg, c.server, nil)
			if c.name == "empty handoff is normal launch" {
				if err == nil {
					t.Fatal("expected controlled Serve error")
				}
			} else if err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}
