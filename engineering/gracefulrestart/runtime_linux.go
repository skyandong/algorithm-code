//go:build linux

package gracefulrestart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

type runtimeState struct {
	cfg                     Config
	service                 Server
	handoff                 *Handoff
	listener                *net.TCPListener
	logFile                 *os.File
	ownedListener, ownedLog bool
	signals                 chan os.Signal
	served                  chan error
	child                   *exec.Cmd
}

func run(ctx context.Context, cfg Config, service Server, handoff *Handoff) error {
	r := &runtimeState{cfg: cfg, service: service, handoff: handoff, signals: make(chan os.Signal, 8), served: make(chan error, 1)}
	if err := r.open(); err != nil {
		return err
	}
	defer func() {
		if r.ownedListener {
			_ = r.listener.Close()
		}
		if r.ownedLog {
			_ = r.logFile.Close()
		}
	}()
	signal.Notify(r.signals, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(r.signals)
	if handoff != nil {
		if err := syscall.SetsockoptTimeval(int(handoff.reply.Fd()), syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &syscall.Timeval{Sec: 3}); err != nil {
			return err
		}
		if cfg.Prepare != nil {
			if err := cfg.Prepare(handoff); err != nil {
				return fmt.Errorf("gracefulrestart: prepare: %w", err)
			}
		}
		if err := r.acknowledge(); err != nil {
			return fmt.Errorf("gracefulrestart: acknowledge: %w", err)
		}
		release := make([]byte, 257)
		n, err := io.ReadAtLeast(r.handoff.reply, release, 1)
		if err != nil {
			return fmt.Errorf("gracefulrestart: release: %w", err)
		}
		var ok acknowledgement
		if n >= 257 || json.Unmarshal(release[:n], &ok) != nil || ok.PID != os.Getpid() || ok.Token != r.handoff.token {
			return errors.New("gracefulrestart: invalid release")
		}
		_ = r.handoff.reply.Close()
	}
	// Retain an independent descriptor for this generation. Closing an old
	// generation's listener must not release the kernel socket used by its peer.
	if handoff != nil {
		if err := r.listener.SetDeadline(time.Time{}); err != nil {
			return fmt.Errorf("gracefulrestart: restore listener deadline: %w", err)
		}
	}
	go func() { r.served <- r.service.Serve(r.listener) }()
	if cfg.Started != nil {
		go cfg.Started(os.Getpid(), handoff != nil)
	}
	for {
		select {
		case <-ctx.Done():
			r.drain()
			return nil
		case err := <-r.served:
			if err == nil {
				return nil
			}
			if !errors.Is(err, net.ErrClosed) {
				_ = r.service.Close()
				return fmt.Errorf("gracefulrestart: serve: %w", err)
			}
			// A service may close its listener before Shutdown returns, flushing
			// its remaining connections. Wait for that drain on this goroutine.
			r.drain()
			return nil
		case sig := <-r.signals:
			if sig == syscall.SIGHUP {
				incCtx, cancel := context.WithTimeout(ctx, r.cfg.StartupTimeout)
				err := r.replace(incCtx)
				cancel()
				if err != nil {
					fmt.Fprintf(os.Stderr, "gracefulrestart: restart rejected: %v\n", err)
				}
				continue
			}
			r.drain()
			return nil
		}
	}
}

func (r *runtimeState) open() error {
	if r.handoff != nil {
		r.listener, r.logFile = r.handoff.listener, r.handoff.log
		r.handoff.owned = true
		r.ownedLog = true
		return nil
	}
	if r.cfg.Listener != nil {
		r.listener = r.cfg.Listener
	} else {
		if r.cfg.Address == "" {
			return errors.New("gracefulrestart: listen address is empty")
		}
		l, err := net.Listen("tcp", r.cfg.Address)
		if err != nil {
			return err
		}
		tcp, ok := l.(*net.TCPListener)
		if !ok {
			_ = l.Close()
			return errors.New("gracefulrestart: expected TCP listener")
		}
		r.listener, r.ownedListener = tcp, true
	}
	if r.cfg.LogFile != "" {
		f, err := os.OpenFile(r.cfg.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			if r.ownedListener {
				_ = r.listener.Close()
			}
			return err
		}
		r.logFile, r.ownedLog = f, true
	}
	return nil
}

func (r *runtimeState) drain() {
	ctx, stop := context.WithTimeout(context.Background(), r.cfg.ShutdownWait)
	defer stop()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	done := make(chan error, 1)
	go func() { done <- r.service.Shutdown(ctx) }()
	for {
		select {
		case err := <-done:
			if err != nil {
				_ = r.service.Close()
			}
			return
		case <-ctx.Done():
			_ = r.service.Close()
			<-done
			return
		case sig := <-r.signals:
			if sig == syscall.SIGHUP {
				if r.child != nil {
					_ = r.child.Process.Signal(syscall.SIGHUP)
				}
				continue
			}
			cancel(errors.New("gracefulrestart: forced by second signal"))
		}
	}
}
