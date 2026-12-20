package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/skyandong/go-code/engineering/gracefulrestart"
)

type identity struct {
	PID       int  `json:"pid"`
	Inherited bool `json:"inherited"`
}

func mark(name string) {
	// This fixture has its own private test dir, never a public API.
	_ = os.WriteFile(filepath.Join(filepath.Dir(os.Getenv("GRACEFUL_TEST_STATUS")), name), []byte(strconv.Itoa(os.Getpid())), 0o600)
}

func main() {
	port := flag.Int("port", 0, "loopback port for test fixture")
	flag.Parse()
	_ = os.WriteFile(filepath.Join(filepath.Dir(os.Getenv("GRACEFUL_TEST_STATUS")), "boot-"+strconv.Itoa(os.Getpid())), []byte(fmt.Sprint(os.Args)), 0o600)
	handoff, adopted, err := gracefulrestart.AcceptHandshake()
	if err != nil {
		fmt.Fprintln(os.Stderr, "adopt:", err)
		os.Exit(2)
	}
	if os.Getenv("GRACEFUL_TEST_FAIL_START") == "1" && adopted {
		os.Exit(7)
	}
	identityHandler := func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(identity{PID: os.Getpid(), Inherited: adopted})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/pid", identityHandler)
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 1)
		if _, err := io.ReadFull(r.Body, buf); err != nil {
			return
		}
		body := make([]byte, 2)
		if _, err := io.ReadFull(r.Body, body); err != nil {
			return
		}
		mark("uploaded")
		_ = json.NewEncoder(w).Encode(identity{PID: os.Getpid(), Inherited: adopted})
		mark("old-done")
	})
	mux.HandleFunc("/stall", func(w http.ResponseWriter, r *http.Request) {
		mark("stalled")
		select {
		case <-r.Context().Done():
		case <-time.After(15 * time.Second):
		}
	})
	cfg := gracefulrestart.Config{LogFile: os.Getenv("GRACEFUL_TEST_LOG"), StartupTimeout: 3 * time.Second, ShutdownWait: 5 * time.Second}
	cfg.Prepare = func(*gracefulrestart.Handoff) error {
		_ = os.WriteFile(filepath.Join(filepath.Dir(os.Getenv("GRACEFUL_TEST_STATUS")), "prepared"), []byte("prepared"), 0o600)
		mark("prepared")
		if os.Getenv("GRACEFUL_TEST_FAIL_READY") == "1" && adopted {
			return fmt.Errorf("test readiness failure")
		}
		return nil
	}
	cfg.Started = func(pid int, inherited bool) {
		fmt.Fprintln(os.Stderr, "STARTED", pid, inherited)
		row := fmt.Sprintln(pid, inherited)
		f, err := os.OpenFile(os.Getenv("GRACEFUL_TEST_STATUS"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = f.WriteString(row)
			_ = f.Close()
		}
	}
	if *port > 0 {
		cfg.Address = "127.0.0.1:" + strconv.Itoa(*port)
	} else {
		cfg.Address = "127.0.0.1:0"
	}
	if err := gracefulrestart.Run(context.Background(), cfg, gracefulrestart.NewHTTP(mux), handoff); err != nil {
		fmt.Fprintln(os.Stderr, "service:", err)
		os.Exit(2)
	}
	os.Exit(0)
}
