// Package testport picks the port of a service that a test starts, or one
// that a test wants nobody to listen on. For tests only.
//
// A port taken by listening on port 0 and closing the listener lies in the
// range from which the system serves every other listener on port 0 and every
// outgoing connection. Until the service itself listens, and again whenever
// the test restarts it, another process can be given that port. A port below
// that range is given to nobody who does not ask for its number.
package testport

import (
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	// lowest is the first port that needs no privilege.
	lowest = 1024
	// tries bounds a pick.
	tries = 100
	// linuxRange holds the first and the last port of Linux's own range.
	linuxRange = "/proc/sys/net/ipv4/ip_local_port_range"
	// defaultStart is where that range starts on macOS and Windows by
	// default.
	defaultStart = 49152
)

// Pick returns a port that a service can listen on at 127.0.0.1 and where
// nobody answers now, from below the range the system gives ports from.
func Pick(t testing.TB) int {
	t.Helper()
	start, err := systemStart()
	if err != nil {
		t.Fatal(err)
	}
	port, err := pick(start, rand.IntN, func(port int) error { return check(port, net.Listen) })
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// systemStart is the first port of the range the system gives ports from.
func systemStart() (int, error) {
	if runtime.GOOS != "linux" {
		return defaultStart, nil
	}
	b, err := os.ReadFile(linuxRange)
	if err != nil {
		return 0, fmt.Errorf("the system's port range: %w", err)
	}
	return rangeStart(string(b))
}

// rangeStart reads the first of the two numbers of linuxRange.
func rangeStart(text string) (int, error) {
	fields := strings.Fields(text)
	if len(fields) != 2 {
		return 0, fmt.Errorf("%s holds %q, not two ports", linuxRange, text)
	}
	start, err := strconv.Atoi(fields[0])
	if err != nil {
		return 0, fmt.Errorf("%s holds %q, not two ports", linuxRange, text)
	}
	return start, nil
}

// pick tries random ports from lowest to the one below start until check
// accepts one. Any refusal skips the port: Windows also refuses the ports it
// has reserved, with another error than for a port in use.
func pick(start int, intn func(int) int, check func(int) error) (int, error) {
	if start <= lowest {
		return 0, fmt.Errorf("no port to pick: the system gives ports from %d on, and those below %d are privileged", start, lowest)
	}
	var tried []int
	var last error
	for range tries {
		port := lowest + intn(start-lowest)
		if last = check(port); last == nil {
			return port, nil
		}
		tried = append(tried, port)
	}
	return 0, fmt.Errorf("no free port from %d to %d in %d tries: %v; the last refusal: %w", lowest, start-1, tries, tried, last)
}

// check shows that a service can listen on the port at 127.0.0.1 now, and that
// nobody answers there. Windows allows that listen while another program
// listens on the port at all addresses, so a connection is tried too. A
// listener on the IPv6 loopback only is not in the way.
func check(port int, listen func(network, address string) (net.Listener, error)) error {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	l, err := listen("tcp", addr)
	if err != nil {
		return err
	}
	if err := l.Close(); err != nil {
		return err
	}
	if c, err := net.DialTimeout("tcp", addr, 5*time.Second); err == nil {
		c.Close()
		return fmt.Errorf("another program answers at %s", addr)
	}
	return nil
}
