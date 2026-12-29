package testport

import (
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// next returns the given numbers one after the other in place of random ones.
func next(t *testing.T, numbers ...int) func(int) int {
	return func(n int) int {
		t.Helper()
		if len(numbers) == 0 {
			t.Fatal("more tries than the test has numbers for")
		}
		v := numbers[0]
		numbers = numbers[1:]
		if v < 0 {
			v += n
		}
		return v
	}
}

// Every picked port is below the system's own range, which the test reads
// for itself, and is not a privileged one.
func TestPickStaysOutsideTheSystemsRange(t *testing.T) {
	start := 49152
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
		if err != nil {
			t.Fatal(err)
		}
		var end int
		if _, err := fmt.Sscan(string(b), &start, &end); err != nil {
			t.Fatal(err)
		}
	}
	for range 200 {
		if p := Pick(t); p < 1024 || p >= start {
			t.Fatalf("picked %d, want a port from 1024 to %d", p, start-1)
		}
	}
}

// The two ends of the range: the smallest random number is the first port
// without privilege, the largest the last one below the system's range.
func TestPickEnds(t *testing.T) {
	free := func(int) error { return nil }
	for _, tc := range []struct{ number, want int }{{0, 1024}, {-1, 32767}} {
		if p, err := pick(32768, next(t, tc.number), free); err != nil || p != tc.want {
			t.Errorf("picked %d (%v), want %d", p, err, tc.want)
		}
	}
	for _, start := range []int{1024, 1} {
		if p, err := pick(start, next(t), free); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("from %d on", start)) {
			t.Errorf("a system range from %d on: picked %d (%v), want a refusal that names it", start, p, err)
		}
	}
}

// A port that another listener has is skipped, also where the system lets a
// second program listen there: Windows does when the first one listens at all
// addresses, which the replaced listen stands for.
func TestPickSkipsAPortInUse(t *testing.T) {
	var l net.Listener
	var used int
	for l == nil { // another process may take the port first
		used = Pick(t)
		l, _ = net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(used))
	}
	defer l.Close()
	free := Pick(t)
	for name, listen := range map[string]func(string, string) (net.Listener, error){
		"refused": net.Listen,
		"allowed": func(network, _ string) (net.Listener, error) { return net.Listen(network, "127.0.0.1:0") },
	} {
		p, err := pick(49152, next(t, used-1024, free-1024), func(port int) error { return check(port, listen) })
		if err != nil || p != free {
			t.Errorf("a second listen %s: picked %d (%v) with %d in use, want %d", name, p, err, used, free)
		}
	}
}

// A port refused for any other reason, as one that Windows has reserved, is
// skipped too.
func TestPickSkipsARefusedPort(t *testing.T) {
	refuse := func(port int) error {
		if port == 2024 {
			return errors.New("access forbidden")
		}
		return nil
	}
	if p, err := pick(32768, next(t, 1000, 1001), refuse); err != nil || p != 2025 {
		t.Fatalf("picked %d (%v), want 2025", p, err)
	}
}

// A pick that never finds a port ends, and names the range, the ports tried
// and the reason.
func TestPickGivesUp(t *testing.T) {
	calls := 0
	_, err := pick(32768, func(int) int { return calls }, func(int) error {
		calls++
		return errors.New("all taken")
	})
	if err == nil || calls != 100 {
		t.Fatalf("%d tries, error %v; want 100 and an error", calls, err)
	}
	for _, want := range []string{"from 1024 to 32767", "[1024 1025 ", " 1123]", "all taken"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error does not name %q: %v", want, err)
		}
	}
}

func TestRangeStart(t *testing.T) {
	if start, err := rangeStart("32768\t60999\n"); err != nil || start != 32768 {
		t.Errorf("read %d (%v), want 32768", start, err)
	}
	for _, text := range []string{"", "32768", "a\tb\n", "1 2 3"} {
		if start, err := rangeStart(text); err == nil {
			t.Errorf("%q was read as %d", text, start)
		}
	}
}
