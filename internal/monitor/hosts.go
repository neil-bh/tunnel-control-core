package monitor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// hostInfo is what `ssh -G host` says about a host alias, as far as this app needs it.
type hostInfo struct {
	localForwards  []int  // local ports the ssh config itself forwards for this host
	endpoint       string // where the connection goes: aliases with the same endpoint reach the same server
	connectTimeout bool   // the ssh config sets a ConnectTimeout
}

type cachedHost struct {
	info  hostInfo
	stamp string // sshConfigStamp when info was read
}

// downHost is a server that could not be reached. While it is down one tunnel at a time tries it.
type downHost struct {
	failures int
	lastFail time.Time
}

// maxDownDelay caps the wait between tries of a server that cannot be reached. A try can itself take about 20 s to
// time out, so a server that comes back is picked up within about a minute.
const maxDownDelay = 40 * time.Second

// readHostInfo runs `ssh -G host`. ok is false when ssh could not tell.
func readHostInfo(sshExe, host string) (info hostInfo, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sshExe, "-G", host)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return hostInfo{}, false
	}
	return parseHostInfo(string(out)), true
}

// parseHostInfo reads `ssh -G` output: one "keyword value" per line, for example
// "localforward [127.0.0.1]:34873 [127.0.0.1]:34873". The endpoint is "" when the output names no hostname.
func parseHostInfo(out string) hostInfo {
	var info hostInfo
	var hostname, port, via string
	for _, line := range splitLines(out) {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch strings.ToLower(f[0]) {
		case "hostname":
			hostname = strings.ToLower(f[1])
		case "port":
			port = f[1]
		case "proxyjump", "proxycommand":
			if f[1] != "none" {
				via += " via " + strings.Join(f[1:], " ")
			}
		case "connecttimeout":
			info.connectTimeout = f[1] != "none" && f[1] != "0"
		case "localforward":
			listen := strings.Trim(f[1], "[]")
			if i := strings.LastIndex(listen, ":"); i >= 0 {
				listen = listen[i+1:]
			}
			if p, err := strconv.Atoi(listen); err == nil {
				info.localForwards = append(info.localForwards, p)
			}
		}
	}
	if hostname != "" {
		info.endpoint = hostname + ":" + port + via
	}
	return info
}

// sshConfigStamp changes when an ssh config file is added, removed or edited: the user's config, the files in
// config.d beside it, and the system-wide one. A file included from elsewhere is not seen; starting or editing the
// tunnel by hand reads the config again.
func sshConfigStamp(home string) string {
	var files []string
	if home != "" {
		files = append(files, filepath.Join(home, ".ssh", "config"))
		more, _ := filepath.Glob(filepath.Join(home, ".ssh", "config.d", "*"))
		sort.Strings(more)
		files = append(files, more...)
	}
	if pd := os.Getenv("ProgramData"); pd != "" {
		files = append(files, filepath.Join(pd, "ssh", "ssh_config"))
	} else {
		files = append(files, "/etc/ssh/ssh_config")
	}
	var b strings.Builder
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			fmt.Fprintf(&b, "%s|%d|%d;", f, st.Size(), st.ModTime().UnixNano())
		}
	}
	return b.String()
}

// hostInfoLocked returns what the ssh config says about host. It asks ssh once, then again only when the config
// changed or forgetHostLocked was called, so a retry never starts an extra ssh.
func (m *Monitor) hostInfoLocked(host string) hostInfo {
	stamp := sshConfigStamp(m.home)
	if c, ok := m.hosts[host]; ok && c.stamp == stamp {
		return c.info
	}
	info, ok := readHostInfo(m.opt.SSHExe, host)
	if info.endpoint == "" {
		info.endpoint = "alias " + host
	}
	if ok {
		m.hosts[host] = cachedHost{info: info, stamp: stamp}
	}
	return info
}

func (m *Monitor) forgetHostLocked(host string) { delete(m.hosts, host) }

// unreachable reports whether ssh's own message says the server could not be reached at all, as opposed to a
// refused login or forward, which concerns one tunnel only.
func unreachable(stderr string) bool {
	s := strings.ToLower(stderr)
	for _, mark := range []string{"connect to host ", "could not resolve hostname", "timed out"} {
		if strings.Contains(s, mark) {
			return true
		}
	}
	return false
}

// waitsForHostLocked reports whether t, whose next try is due, should leave it to another tunnel that waits for the
// same unreachable server: one that is trying now, or one whose last try was longer ago. Taking turns means a tunnel
// that can never connect does not hold up the others.
func (m *Monitor) waitsForHostLocked(t *tunnelRT) bool {
	if !t.hostDown || m.down[t.endpoint] == nil {
		return false
	}
	if m.hostInfoLocked(t.cfg.Host).endpoint != t.endpoint { // the ssh config now points it elsewhere
		t.hostDown = false
		return false
	}
	for _, x := range m.tunnels {
		if x == t || x.endpoint != t.endpoint {
			continue
		}
		if x.cmd != nil && x.state == "starting" {
			return true
		}
		if x.cmd == nil && x.wanted && x.hostDown && x.startedAt.Before(t.startedAt) {
			return true
		}
	}
	return false
}

// hostDownLocked notes that t could not reach its server and sets one next try for every tunnel waiting for it.
func (m *Monitor) hostDownLocked(t *tunnelRT) {
	d := m.down[t.endpoint]
	if d == nil {
		d = &downHost{}
		m.down[t.endpoint] = d
	}
	if t.startedAt.After(d.lastFail) { // tunnels that were already trying side by side count as one failure
		d.failures++
		d.lastFail = time.Now()
	}
	t.hostDown = true
	next := time.Now().Add(min(backoff(d.failures), maxDownDelay))
	for _, x := range m.tunnels {
		if x.hostDown && x.endpoint == t.endpoint && x.cmd == nil {
			x.nextRetry = next
		}
	}
}

// hostReachedLocked lets the tunnels that waited for t's server connect at once.
func (m *Monitor) hostReachedLocked(t *tunnelRT) {
	if m.down[t.endpoint] == nil {
		return
	}
	delete(m.down, t.endpoint)
	for _, x := range m.tunnels {
		if x != t && x.hostDown && x.endpoint == t.endpoint && x.cmd == nil {
			x.hostDown = false
			x.failures = 0
			x.nextRetry = time.Now()
		}
	}
}

// watchReady closes the returned channel once ssh accepts connections on port, its end of a forward. ssh opens its
// forwards only after the login succeeded, so that is the proof that the tunnel is up. It gives up when ctx ends.
func watchReady(ctx context.Context, port int) <-chan struct{} {
	ready := make(chan struct{})
	go func() {
		for ctx.Err() == nil {
			if dialForward(port) {
				if ctx.Err() == nil {
					close(ready)
				}
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(300 * time.Millisecond):
			}
		}
	}()
	return ready
}
