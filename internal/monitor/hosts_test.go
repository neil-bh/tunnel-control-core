package monitor

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseHostInfo(t *testing.T) {
	got := parseHostInfo("user me\nhostname Server.example\nport 2222\nconnecttimeout none\nproxyjump none\n" +
		"localforward [127.0.0.1]:34873 [127.0.0.1]:34873\nlocalforward 8080 [localhost]:80\n")
	if got.endpoint != "server.example:2222" || got.connectTimeout {
		t.Fatalf("got %+v", got)
	}
	if len(got.localForwards) != 2 || got.localForwards[0] != 34873 || got.localForwards[1] != 8080 {
		t.Fatalf("local forwards %v", got.localForwards)
	}
	jump := parseHostInfo("hostname server.example\nport 2222\nproxyjump gate\nconnecttimeout 5\n")
	if jump.endpoint == got.endpoint || !jump.connectTimeout {
		t.Fatalf("a jump host is another way in, and its timeout is set: %+v", jump)
	}
}

func TestUnreachable(t *testing.T) {
	for msg, want := range map[string]bool{
		"ssh: connect to host server.example port 22: Connection timed out":         true,
		"ssh: connect to host server.example port 22: No route to host":             true,
		"ssh: Could not resolve hostname server.example: Name or service not known": true,
		"Connection timed out during banner exchange":                               true,
		"me@server.example: Permission denied (publickey).":                         false,
		"bind [127.0.0.1]:5000: Address already in use":                             false,
		"": false,
	} {
		if got := unreachable(msg); got != want {
			t.Errorf("unreachable(%q) = %v, want %v", msg, got, want)
		}
	}
}

// modalSSH is an ssh stand-in run by the files beside it: "down" makes the server unreachable, "slow" keeps ssh from
// logging in. Every call is one line in calls.log. Every
// alias is the same server, except "other", which always answers.
const modalSSH = `#!/bin/sh
d=$(dirname "$0")
if [ "$1" = "-G" ]; then echo "G" >>"$d/calls.log"; echo "hostname $([ "$2" = other ] && echo other || echo server).example"; echo "port 22"; exit 0; fi
for host in "$@"; do :; done
echo "RUN" >>"$d/calls.log"
echo "to $host" >>"$d/calls.log"
if [ -e "$d/down" ] && [ "$host" != other ]; then sleep 0.5; echo "ssh: connect to host server.example port 22: Connection timed out" >&2; exit 255; fi
if [ -e "$d/slow" ]; then exec sleep 60; fi
for a in "$@"; do
  case "$a" in 127.0.0.1:*:127.0.0.1:*) port=$(echo "$a" | cut -d: -f2) ;; esac
done
exec python3 -c "
import socket
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(('127.0.0.1', $port))
s.listen(5)
while True:
    s.accept()
"
`

type modal struct {
	t   *testing.T
	dir string
	m   *Monitor
	ids []string
}

func newModal(t *testing.T, tunnels int, modes ...string) *modal {
	t.Helper()
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the ssh stand-in")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	x := &modal{t: t, dir: t.TempDir()}
	for _, mode := range modes {
		x.set(mode, true)
	}
	opt := DefaultOptions()
	opt.StateDir = x.dir
	opt.SSHExe = filepath.Join(x.dir, "fake-ssh")
	if err := os.WriteFile(opt.SSHExe, []byte(modalSSH), 0o755); err != nil {
		t.Fatal(err)
	}
	// No tunnels to start with: a branded build may seed some.
	if err := os.WriteFile(filepath.Join(x.dir, "tunnels.json"), []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	x.m = NewMonitor(opt, cancel)
	x.m.home = x.dir // the ssh config it watches
	for i := range tunnels {
		cfg, err := x.m.SaveTunnel(TunnelConfig{Name: "t" + strconv.Itoa(i), Host: "alias-" + strconv.Itoa(i),
			Forwards: []Forward{{Name: "f", Port: freeTestPort(t), RemotePort: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		x.ids = append(x.ids, cfg.ID)
		if err := x.m.StartTunnel(cfg.ID); err != nil {
			t.Fatal(err)
		}
	}
	x.m.Start(ctx)
	t.Cleanup(func() { x.m.Shutdown(); cancel() })
	return x
}

func (x *modal) set(mode string, on bool) {
	x.t.Helper()
	path := filepath.Join(x.dir, mode)
	var err error
	if on {
		err = os.WriteFile(path, nil, 0o644)
	} else {
		err = os.Remove(path)
	}
	if err != nil {
		x.t.Fatal(err)
	}
}

func (x *modal) calls(kind string) int {
	b, _ := os.ReadFile(filepath.Join(x.dir, "calls.log"))
	return strings.Count(string(b), kind+"\n")
}

// all reports whether every tunnel is in state with no ssh left running unless it is up.
func (x *modal) all(state string) bool {
	for _, tv := range x.m.Snapshot().Tunnels {
		if tv.State != state {
			return false
		}
	}
	return true
}

// retryNow ends the wait before the next try of every tunnel.
func (x *modal) retryNow() {
	x.m.mu.Lock()
	defer x.m.mu.Unlock()
	for _, t := range x.m.tunnels {
		t.nextRetry = time.Now()
	}
}

func (x *modal) logged(text string) bool {
	return strings.Contains(strings.Join(x.m.LogTail(500), "\n"), text)
}

func TestUnreachableServerIsTriedByOneTunnelAtATime(t *testing.T) {
	x := newModal(t, 4, "down")
	waitFor(t, "every tunnel to fail once", func() bool { return x.calls("RUN") == 4 && x.all("down") })
	if x.logged("tunnel up") {
		t.Fatal("an unreachable server was reported as up")
	}
	for round := 1; round <= 3; round++ {
		x.retryNow()
		waitFor(t, "a retry", func() bool { return x.calls("RUN") >= 4+round && x.all("down") })
	}
	if got := x.calls("RUN"); got != 7 {
		t.Errorf("ssh ran %d times; want 4 first tries and 1 for each of 3 retries", got)
	}
	if got := x.calls("G"); got != 4 {
		t.Errorf("ssh -G ran %d times; want once per host alias, not once per try", got)
	}
	for _, tv := range x.m.Snapshot().Tunnels {
		if tv.NextRetryIn > int64(maxDownDelay/time.Second) {
			t.Errorf("%s waits %d s for the next try", tv.Name, tv.NextRetryIn)
		}
	}

	// The server comes back: the one try that reaches it brings the others up with it.
	x.set("down", false)
	x.retryNow()
	waitFor(t, "every tunnel up", func() bool { return x.all("up") })
	if got := x.calls("RUN"); got != 11 {
		t.Errorf("ssh ran %d times; want 7 and then 1 for each of 4 tunnels", got)
	}
}

func TestTunnelIsNotUpBeforeSSHOpensItsForwards(t *testing.T) {
	x := newModal(t, 1, "slow")
	waitFor(t, "ssh to start", func() bool { return x.calls("RUN") == 1 })
	time.Sleep(4 * time.Second) // the old rule called it up after 3 s
	if got := tunnelState(x.m, x.ids[0]); got != "starting" {
		t.Fatalf("state %q while ssh has not logged in", got)
	}
}

func TestSSHConfigIsReadAgainWhenItMayHaveChanged(t *testing.T) {
	x := newModal(t, 1, "down")
	waitFor(t, "a failed try", func() bool { return x.calls("RUN") == 1 && x.all("down") })
	try := func(why string, wantG int) {
		t.Helper()
		runs := x.calls("RUN")
		x.retryNow()
		waitFor(t, why, func() bool { return x.calls("RUN") > runs && x.all("down") })
		if got := x.calls("G"); got != wantG {
			t.Fatalf("%s: ssh -G ran %d times in all, want %d", why, got, wantG)
		}
	}
	try("a plain retry", 1)
	if err := os.MkdirAll(filepath.Join(x.dir, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(x.dir, ".ssh", "config"), []byte("# changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	try("a changed ssh config", 2)
	if err := x.m.StopTunnel(x.ids[0]); err != nil {
		t.Fatal(err)
	}
	if err := x.m.StartTunnel(x.ids[0]); err != nil {
		t.Fatal(err)
	}
	try("a start by hand", 3)
}

// A refused login concerns one tunnel, so the others must not wait for it.
func TestAnsweringServerReleasesTheOthers(t *testing.T) {
	m := newTestMonitor(t)
	a, b := m.newTunnelLocked(sampleTunnel("a", 1)), m.newTunnelLocked(sampleTunnel("b", 2))
	m.tunnels = []*tunnelRT{a, b}
	for _, x := range m.tunnels {
		x.wanted, x.endpoint = true, "server:22"
	}
	fail := func(x *tunnelRT, stderr string) {
		t.Helper()
		if err := os.WriteFile(x.stderrPath, []byte(stderr), 0o600); err != nil {
			t.Fatal(err)
		}
		x.startedAt = time.Now()
		m.onExitLocked(x, exitInfo{code: 255})
	}
	fail(a, "ssh: connect to host server port 22: Connection timed out")
	fail(b, "ssh: connect to host server port 22: Connection timed out")
	if !a.hostDown || !b.hostDown || !a.nextRetry.Equal(b.nextRetry) || time.Until(b.nextRetry) < 5*time.Second {
		t.Fatal("both tunnels should wait for one shared next try")
	}
	fail(a, "me@server: Permission denied (publickey).")
	if b.hostDown || time.Until(b.nextRetry) > 0 {
		t.Fatal("the server answered, so b should try at once")
	}
	if time.Until(a.nextRetry) < 5*time.Second {
		t.Fatal("a was refused and should back off")
	}
}

func TestWatchReadyWaitsForThePort(t *testing.T) {
	port := freeTestPort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := watchReady(ctx, port)
	select {
	case <-ready:
		t.Fatal("ready before anything listens")
	case <-time.After(400 * time.Millisecond):
	}
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("not ready although the port is open")
	}
}

func TestWaitingTunnelsTakeTurns(t *testing.T) {
	x := newModal(t, 3, "down")
	waitFor(t, "every tunnel to fail once", func() bool { return x.calls("RUN") == 3 && x.all("down") })
	for round := 1; round <= 3; round++ {
		x.retryNow()
		waitFor(t, "a retry", func() bool { return x.calls("RUN") >= 3+round && x.all("down") })
	}
	for i := range 3 {
		if got := x.calls("to alias-" + strconv.Itoa(i)); got != 2 {
			t.Errorf("tunnel %d tried %d times, want its first try and one turn", i, got)
		}
	}
}

func TestEditedTunnelDoesNotWaitForItsOldServer(t *testing.T) {
	x := newModal(t, 2, "down")
	waitFor(t, "both tunnels to fail once", func() bool { return x.calls("RUN") == 2 && x.all("down") })
	x.m.mu.Lock()
	cfg := x.m.findLocked(x.ids[1]).cfg
	x.m.mu.Unlock()
	cfg.Host = "other"
	if _, err := x.m.SaveTunnel(cfg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the edited tunnel up", func() bool { return tunnelState(x.m, x.ids[1]) == "up" })
	if x.calls("RUN") != 3 {
		t.Errorf("ssh ran %d times, want 3", x.calls("RUN"))
	}
}

func TestStartByHandGetsItsOwnTry(t *testing.T) {
	x := newModal(t, 2, "down")
	waitFor(t, "both tunnels to fail once", func() bool { return x.calls("RUN") == 2 && x.all("down") })
	x.m.mu.Lock()
	a, b := x.m.findLocked(x.ids[0]), x.m.findLocked(x.ids[1])
	a.cmd, a.state = exec.Command("true"), "starting" // a is in the middle of a try
	a.done = make(chan exitInfo, 1)
	x.m.mu.Unlock()
	if err := x.m.StopTunnel(b.cfg.ID); err != nil {
		t.Fatal(err)
	}
	if err := x.m.StartTunnel(b.cfg.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "b's own try", func() bool { return x.calls("RUN") == 3 && tunnelState(x.m, b.cfg.ID) == "down" })
	x.m.mu.Lock()
	a.cmd, a.done, a.state = nil, nil, "down"
	x.m.mu.Unlock()
}

// An ssh config edit can move an alias to another server while its tunnel waits for the old one.
func TestConfigChangeEndsTheWait(t *testing.T) {
	m := newTestMonitor(t)
	m.home = t.TempDir()
	a, b := m.newTunnelLocked(sampleTunnel("a", 1)), m.newTunnelLocked(sampleTunnel("b", 2))
	b.cfg.Host = "moved"
	m.tunnels = []*tunnelRT{a, b}
	for _, x := range m.tunnels {
		x.wanted, x.hostDown, x.endpoint = true, true, "old:22"
	}
	b.startedAt = time.Now()
	m.down["old:22"] = &downHost{failures: 1}
	stamp := sshConfigStamp(m.home)
	m.hosts["moved"] = cachedHost{info: hostInfo{endpoint: "old:22"}, stamp: stamp}
	if !m.waitsForHostLocked(b) {
		t.Fatal("b should leave the try to a, whose turn it is")
	}
	m.hosts["moved"] = cachedHost{info: hostInfo{endpoint: "new:22"}, stamp: stamp}
	if m.waitsForHostLocked(b) {
		t.Fatal("b now goes to another server and must not wait")
	}
}
