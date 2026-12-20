//go:build linux

package gracefulrestart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
)

func (r *runtimeState) replace(ctx context.Context) error {
	parent, child, err := controlPair()
	if err != nil {
		return err
	}
	addr := r.listener.Addr().(*net.TCPAddr)
	token, err := newToken()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(handshake{Version: 1, PID: os.Getpid(), Network: "tcp", Address: addr.String(), Token: token})
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, r.cfg.Executable, r.cfg.Args...)
	cmd.Path, cmd.Err = childPath(cmd.Path)
	if cmd.Err != nil {
		return cmd.Err
	}
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = r.cfg.Dir, sanitizedEnv(r.cfg.Env), r.cfg.Stdout, r.cfg.Stderr
	cmd.Env = append(cmd.Env, "GRACEFUL_HANDOFF_FD=3")
	cmd.ExtraFiles = []*os.File{child}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("gracefulrestart: start: %w", err)
	}
	_ = child.Close()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	abort := func() { _ = parent.Close(); _ = cmd.Process.Kill(); <-exited }
	notice, err := notifyPipe()
	if err != nil {
		abort()
		return err
	}
	defer notice.Close()
	channel, err := net.FileConn(parent)
	if err != nil {
		abort()
		return err
	}
	if err := sendHandoff(parent, r.listener, r.logFile, notice, payload); err != nil {
		abort()
		return fmt.Errorf("gracefulrestart: handoff: %w", err)
	}
	waitCtx, waitCancel := context.WithTimeout(ctx, r.cfg.StartupTimeout)
	defer waitCancel()
	ctx = waitCtx
	ack := make(chan error, 1)
	go func() { ack <- receiveHandoffReply(ctx, channel, token, cmd.Process.Pid) }()
	select {
	case err := <-ack:
		if err != nil {
			abort()
			return fmt.Errorf("gracefulrestart: acknowledgement: %w", err)
		}
		waitCancel()
		rawAck, _ := json.Marshal(acknowledgement{PID: cmd.Process.Pid, Token: token})
		if _, err := channel.Write(rawAck); err != nil {
			abort()
			return fmt.Errorf("gracefulrestart: release: %w", err)
		}
		// Keep the validated channel until the replacement exits.
		r.child = cmd
		go func() {
			<-exited
			_ = channel.Close()
			_ = parent.Close()
		}()
		return nil
	case err := <-exited:
		_ = parent.Close()
		_ = channel.Close()
		return fmt.Errorf("gracefulrestart: replacement exited: %w", err)
	case <-ctx.Done():
		abort()
		return fmt.Errorf("gracefulrestart: acknowledgement: %w", ctx.Err())
	}
}

func receiveHandoffReply(ctx context.Context, channel net.Conn, token string, pid int) error {
	ch := make(chan error, 1)
	go func() {
		buf := make([]byte, 257)
		n, err := channel.Read(buf)
		if err != nil {
			ch <- err
			return
		}
		var a acknowledgement
		if n >= len(buf) || json.Unmarshal(buf[:n], &a) != nil {
			ch <- errors.New("invalid acknowledgement")
			return
		}
		if a.PID != pid || a.Token != token {
			ch <- errors.New("acknowledgement identity mismatch")
			return
		}
		ch <- nil
	}()
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		_ = channel.Close()
		return ctx.Err()
	}
}

func (r *runtimeState) acknowledge() error {
	if r.handoff.ack == nil {
		return errors.New("gracefulrestart: missing reply channel")
	}
	raw, err := json.Marshal(acknowledgement{PID: os.Getpid(), Token: r.handoff.token})
	if err != nil {
		return err
	}
	// Use one explicitly-owned local reply socket, not a copied netpoller wrapper.
	_, err = r.handoff.reply.Write(raw)
	return err
}
