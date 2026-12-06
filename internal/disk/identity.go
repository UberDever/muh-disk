package disk

import (
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"sort"
	"strings"
)

// Some Android versions restrict interface enumeration. Connecting a UDP socket
// asks the kernel to select a source address without transmitting a packet.
func localAddresses() []netip.Addr {
	var ips []netip.Addr
	add := func(ip netip.Addr) {
		ip = ip.Unmap()
		if !ip.IsGlobalUnicast() {
			return
		}
		for _, seen := range ips {
			if seen == ip {
				return
			}
		}
		ips = append(ips, ip)
	}
	for _, dst := range []string{"192.0.2.1:9", "[2001:db8::1]:9"} {
		if c, err := net.Dial("udp", dst); err == nil {
			add(c.LocalAddr().(*net.UDPAddr).AddrPort().Addr())
			c.Close()
		}
	}
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, _ := iface.Addrs()
		for _, a := range addresses {
			if prefix, err := netip.ParsePrefix(a.String()); err == nil {
				add(prefix.Addr())
			}
		}
	}
	sort.SliceStable(ips, func(i, j int) bool { return ips[i].Is4() && !ips[j].Is4() })
	return ips
}

func shellArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func localLogin() (string, error) {
	if runtime.GOOS == "android" {
		// os/user may return the generic "android" account in Termux.
		out, err := exec.Command("/system/bin/id", "-un").Output()
		return strings.TrimSpace(string(out)), err
	}
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.Username, nil
}

func Whoami(w io.Writer, dir string, explicit bool) error {
	host, _ := os.Hostname()
	fmt.Fprintln(w, "Hostname:", host)
	login, err := localLogin()
	if err != nil {
		return fmt.Errorf("read SSH login: %w", err)
	}
	fmt.Fprintln(w, "Local login:", login)
	ips := localAddresses()
	for _, ip := range ips {
		fmt.Fprintln(w, "IP:", ip)
	}
	if len(ips) == 0 {
		fmt.Fprintln(w, "No usable IP address found. Connect to Wi-Fi or Ethernet and try again.")
	}
	paths := []string{dir}
	if !explicit {
		if _, err := Open(dir); err != nil {
			paths, err = Repos()
			if err != nil {
				return err
			}
		}
	}
	if len(paths) == 0 {
		fmt.Fprintln(w, "Enroll your folder with muh-disk repo create DIRECTORY to get a peer command.")
	}
	for _, path := range paths {
		r, err := Open(path)
		if err != nil {
			if explicit {
				return err
			}
			fmt.Fprintf(w, "Unavailable worktree: %s\n", path)
			continue
		}
		fmt.Fprintf(w, "\nDevice: %s\nWorktree: %s\n", r.Device, r.Root)
		if len(ips) != 0 {
			writePeerExample(w, r, login, ips[0], runtime.GOOS == "android")
		}
	}
	return nil
}

func writePeerExample(w io.Writer, r *Repo, login string, ip netip.Addr, android bool) {
	name := r.Device
	if !nameRE.MatchString(name) {
		name = "peer-device"
	}
	host := login + "@" + ip.String()
	if android || !ip.Is4() || !hostRE.MatchString(host) {
		port := 22
		if android {
			port = 8022
		}
		host = "muh-disk-" + name
		fmt.Fprintf(w, "On the other device, add to ~/.ssh/config (adjust port if needed):\nHost %s\n  HostName %s\n  User %s\n  Port %d\n", host, ip, login, port)
	}
	fmt.Fprintf(w, "From the other worktree, with SSH access to this device:\n  muh-disk peer create %s %s\n", name, shellArg(host+":"+r.Root))
}
