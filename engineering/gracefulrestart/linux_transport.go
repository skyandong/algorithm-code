//go:build linux

package gracefulrestart

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
)

func controlPair() (*os.File, *os.File, error) {
	fd, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	return os.NewFile(uintptr(fd[0]), "handoff-parent"), os.NewFile(uintptr(fd[1]), "handoff-child"), nil
}

func childPath(path string) (string, error) { return os.Executable() }
func notifyPipe() (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	_ = r.Close()
	return w, nil
}

func receiveHandoff(fd int) ([]*os.File, []byte, *os.File, error) {
	// One socket is independently owned for the bounded reply stream. Receive
	// rights via syscall on that same descriptor so the Go runtime cannot create
	// an additional closeable alias. This socket is full duplex on Linux.
	data := make([]byte, 2048)
	oob := make([]byte, syscall.CmsgSpace(24))
	_ = syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &syscall.Timeval{Sec: 3})
	n, on, flags, _, err := syscall.Recvmsg(fd, data, oob, 0)
	if err != nil {
		return nil, nil, nil, err
	}
	if flags&syscall.MSG_CTRUNC != 0 {
		return nil, nil, nil, errors.New("gracefulrestart: truncated handoff")
	}
	cmsgs, err := syscall.ParseSocketControlMessage(oob[:on])
	if err != nil {
		return nil, nil, nil, err
	}
	fds := make([]int, 0, 2)
	closeAll := func() {
		for _, f := range fds {
			_ = syscall.Close(f)
		}
	}
	for i := range cmsgs {
		rights, err := syscall.ParseUnixRights(&cmsgs[i])
		if err != nil {
			closeAll()
			return nil, nil, nil, err
		}
		fds = append(fds, rights...)
	}
	if len(fds) != 2 || n == 0 || n >= len(data) {
		closeAll()
		return nil, nil, nil, errors.New("gracefulrestart: expected listener, log and bounded handshake")
	}
	return []*os.File{os.NewFile(uintptr(fds[0]), "listener"), os.NewFile(uintptr(fds[1]), "log")}, data[:n], os.NewFile(uintptr(fd), "handoff-reply"), nil
}

func sendHandoff(control *os.File, listener *net.TCPListener, log, notice *os.File, message []byte) error {
	conn, err := net.FileConn(control)
	if err != nil {
		return err
	}
	u := conn.(*net.UnixConn)
	defer u.Close()
	listenerFD, err := listener.File()
	if err != nil {
		return err
	}
	defer listenerFD.Close()
	shared := log
	if shared == nil {
		shared, err = os.OpenFile(os.DevNull, os.O_RDONLY, 0)
		if err != nil {
			return err
		}
		defer shared.Close()
	}
	oob := syscall.UnixRights(int(listenerFD.Fd()), int(shared.Fd()))
	if err := u.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return err
	}
	n, on, err := u.WriteMsgUnix(message, oob, nil)
	if err != nil {
		return err
	}
	if n != len(message) || on != len(oob) {
		return errors.New("gracefulrestart: incomplete handoff")
	}
	return nil
}

func newToken() (string, error) {
	raw := make([]byte, 16)
	_, err := rand.Read(raw)
	return hex.EncodeToString(raw), err
}
func validToken(s string) bool {
	if len(s) != 32 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func sanitizedEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, item := range env {
		if !strings.HasPrefix(item, "GRACEFUL_HANDOFF_") {
			out = append(out, item)
		}
	}
	return out
}
func notify(file *os.File, value any) error {
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > 256 {
		return errors.New("gracefulrestart: acknowledgement size")
	}
	// An owned notification pipe has no netpoller references sharing its fd.
	_, err = file.Write(raw)
	return err
}
