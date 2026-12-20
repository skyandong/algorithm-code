//go:build linux

// Package gracefulrestart transfers a Linux TCP listener to a replacement
// process, then drains requests already accepted by the original process.
package gracefulrestart

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// Server is the minimal serving contract. Shutdown must stop serving and wait
// for in-flight requests until its context ends or they complete.
type Server interface {
	Serve(net.Listener) error
	Shutdown(context.Context) error
	Close() error
}

// HTTP adapts a net/http handler, including forceful cleanup of active
// connections if graceful draining exhausts the shutdown budget.
type HTTP struct {
	server *http.Server
	mu     sync.Mutex
	conns  map[net.Conn]http.ConnState
}

func NewHTTP(handler http.Handler) *HTTP {
	h := &HTTP{conns: make(map[net.Conn]http.ConnState)}
	h.server = &http.Server{Handler: handler, ConnState: h.track}
	return h
}

func (h *HTTP) track(c net.Conn, state http.ConnState) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if state == http.StateClosed || state == http.StateHijacked {
		delete(h.conns, c)
		return
	}
	h.conns[c] = state
}

func (h *HTTP) Serve(l net.Listener) error         { return h.server.Serve(l) }
func (h *HTTP) Shutdown(ctx context.Context) error { return h.server.Shutdown(ctx) }
func (h *HTTP) Close() error {
	h.mu.Lock()
	conns := make([]net.Conn, 0, len(h.conns))
	for c, state := range h.conns {
		if state != http.StateClosed && state != http.StateHijacked {
			conns = append(conns, c)
		}
	}
	h.mu.Unlock()
	var wg sync.WaitGroup
	for _, c := range conns {
		wg.Add(1)
		go func() { defer wg.Done(); _ = c.Close() }()
	}
	wg.Wait()
	return h.server.Close()
}

// Config describes the replacement executable. Zero timeout defaults to ten
// seconds. A replacement inherits the existing listener, not this address.
type Config struct {
	Address        string
	Listener       *net.TCPListener
	Executable     string
	Args           []string
	Env            []string
	Dir            string
	LogFile        string
	Stdout         io.Writer
	Stderr         io.Writer
	StartupTimeout time.Duration
	ShutdownWait   time.Duration
	Started        func(pid int, inherited bool)
	Prepare        func(*Handoff) error
}

type handshake struct {
	Version int    `json:"version"`
	PID     int    `json:"pid"`
	Network string `json:"network"`
	Address string `json:"address"`
	Token   string `json:"token"`
}

type acknowledgement struct {
	PID   int    `json:"pid"`
	Token string `json:"token"`
}

// Handoff owns descriptors received from a parent. Pass it to Run or close it.
type Handoff struct {
	listener       *net.TCPListener
	log            *os.File
	ack            *os.File
	token, address string
	reply          *os.File
	owned          bool
}

// AcceptHandshake adopts the TCP listener and shared log from Linux fd 3.
// Call before any application goroutines start. Returns nil, false, nil when
// launched normally. A replacement must not bind its configured address again.
func AcceptHandshake() (*Handoff, bool, error) {
	text, present := os.LookupEnv("GRACEFUL_HANDOFF_FD")
	if !present {
		return nil, false, nil
	}
	fd, err := strconv.Atoi(text)
	if err != nil || fd < 3 {
		return nil, false, errors.New("gracefulrestart: invalid handoff descriptor")
	}
	files, data, reply, err := receiveHandoff(fd)
	if err != nil {
		return nil, false, err
	}
	closeFiles := func() {
		for _, file := range files {
			if file != nil {
				_ = file.Close()
			}
		}
		if reply != nil {
			_ = reply.Close()
		}
	}
	if len(files) != 2 {
		closeFiles()
		return nil, false, errors.New("gracefulrestart: expected listener and log")
	}
	socket, err := net.FileListener(files[0])
	_ = files[0].Close()
	files[0] = nil
	if err != nil {
		closeFiles()
		return nil, false, err
	}
	tcp, ok := socket.(*net.TCPListener)
	if !ok {
		_ = socket.Close()
		closeFiles()
		return nil, false, errors.New("gracefulrestart: expected TCP listener")
	}
	var header handshake
	if json.Unmarshal(data, &header) != nil || header.Version != 1 || header.PID <= 0 ||
		(header.Network != "tcp" && header.Network != "tcp4" && header.Network != "tcp6") ||
		header.Address == "" || !validToken(header.Token) {
		_ = tcp.Close()
		closeFiles()
		return nil, false, errors.New("gracefulrestart: invalid handshake")
	}
	if files[1] == nil {
		_ = tcp.Close()
		return nil, false, errors.New("gracefulrestart: missing log")
	}
	return &Handoff{listener: tcp, log: files[1], token: header.Token, address: header.Address, reply: reply, ack: reply}, true, nil
}

func isPrivateFIFO(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid()) && info.Mode().Perm() == 0o600
}

// Close releases an unused handoff. It is idempotent; do not call concurrently
// with Run.
func (h *Handoff) Close() {
	if h == nil || h.owned {
		return
	}
	h.owned = true
	if h.log != nil {
		_ = h.log.Close()
	}
	if h.listener != nil {
		_ = h.listener.Close()
	}
	if h.reply != nil {
		_ = h.reply.Close()
	}
	if h.ack != nil && h.ack != h.reply {
		_ = h.ack.Close()
	}
}

// Run starts Serve and blocks until this instance finishes draining. SIGINT
// or SIGTERM cancels the listener and starts graceful shutdown. On SIGTERM a
// second SIGTERM or expired ShutdownWait aborts remaining requests. SIGHUP
// starts a replacement with the same executable and arguments; only a verified
// acknowledgment triggers old-instance retirement. Launch, readiness or broker
// failures keep the current process serving. One listener and one Run per
// process. Connections remain in the process that accepted them; memory and
// runtime state are not transferred. Stop process-local background work when
// Run returns. At most one accepted (not-yet-running) connection can be picked
// by the retiring process during the listener handoff.
func Run(ctx context.Context, cfg Config, service Server, handoff *Handoff) error {
	if ctx == nil || service == nil {
		return errors.New("gracefulrestart: nil context or server")
	}
	if handoff != nil && handoff.owned {
		return errors.New("gracefulrestart: handoff already consumed")
	}
	if cfg.Listener != nil && cfg.Address != "" {
		return errors.New("gracefulrestart: choose Address or Listener")
	}
	if cfg.StartupTimeout < 0 || cfg.ShutdownWait < 0 {
		return errors.New("gracefulrestart: negative timeout")
	}
	if cfg.StartupTimeout == 0 {
		cfg.StartupTimeout = 10 * time.Second
	}
	if cfg.ShutdownWait == 0 {
		cfg.ShutdownWait = 10 * time.Second
	}
	if cfg.Stdout == nil {
		cfg.Stdout = os.Stdout
	}
	if cfg.Stderr == nil {
		cfg.Stderr = os.Stderr
	}
	var err error
	if cfg.Executable == "" {
		if cfg.Executable, err = os.Executable(); err != nil {
			return err
		}
	}
	if cfg.Args == nil {
		cfg.Args = os.Args[1:]
	}
	if cfg.Env == nil {
		cfg.Env = os.Environ()
	}
	return run(ctx, cfg, service, handoff)
}
