package monitor

import (
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// listenEcho starts a loopback server that echoes bytes back, and returns its port.
func listenEcho(t *testing.T) (int, error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// testPorts are the ports handed out so far: the system may offer a port again as soon as it is closed.
var testPorts sync.Map

func freeTestPort(t *testing.T) int {
	t.Helper()
	for range 100 {
		p, err := freePort()
		if err != nil {
			t.Fatal(err)
		}
		if _, used := testPorts.LoadOrStore(p, true); !used {
			return p
		}
	}
	t.Fatal("no unused port")
	return 0
}

func dialWithRetry(addr string) (net.Conn, error) {
	var last error
	for i := 0; i < 20; i++ {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			return c, nil
		}
		last = err
		time.Sleep(20 * time.Millisecond)
	}
	return nil, last
}

func ioReadFull(c net.Conn, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		m, err := c.Read(buf[n:])
		n += m
		if err != nil {
			if n == len(buf) {
				return n, nil
			}
			return n, fmt.Errorf("read %d of %d: %w", n, len(buf), err)
		}
	}
	return n, nil
}
