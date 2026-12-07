package engine

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/UberDever/muh-disk/native/content"
	"golang.org/x/sys/unix"
)

type lanRoute struct {
	dns    []netip.Addr
	prefix netip.Prefix
	device string // Linux interface, or empty when the platform binds a Network.
	bind   func(uintptr) error
}
type lanRoutes []lanRoute
type lanRoutesKey struct{}

// LANLink describes the directly connected prefixes of one app-accessible
// Wi-Fi or Ethernet network. Bind attaches a fresh socket to that network.
// Zone is the interface name or numeric IPv6 zone for link-local addresses.
type LANLink struct {
	DNS      []netip.Addr
	Zone     string
	Prefixes []netip.Prefix
	Bind     func(uintptr) error
}

// WithLAN limits automatic requests to these platform-provided links. An
// empty snapshot disables scheduled traffic for this attempt.
func WithLAN(ctx context.Context, links ...LANLink) context.Context {
	var routes lanRoutes
	for _, link := range links {
		if link.Bind == nil {
			continue
		}
		for _, prefix := range link.Prefixes {
			if prefix.IsValid() && prefix.Bits() > 0 {
				routes = append(routes, lanRoute{prefix: prefix.Masked(), device: link.Zone, bind: link.Bind, dns: link.DNS})
			}
		}
	}
	return context.WithValue(ctx, lanRoutesKey{}, routes)
}

// Use genuine Ethernet/Wi-Fi devices (including VM NICs) and their VLANs,
// bonds or bridges. TAPs and other software-only tunnels are not LAN links.
func ethernetDevice(name string, seen map[string]bool) bool {
	if seen[name] {
		return false
	}
	seen[name] = true
	base := filepath.Join("/sys/class/net", name)
	typ, err := os.ReadFile(filepath.Join(base, "type"))
	if err != nil || strings.TrimSpace(string(typ)) != "1" {
		return false
	}
	uevent, _ := os.ReadFile(filepath.Join(base, "uevent"))
	driver, _ := os.Readlink(filepath.Join(base, "device/driver"))
	if strings.Contains(string(uevent), "DEVTYPE=wwan") || strings.HasPrefix(name, "wwan") || strings.HasPrefix(name, "rmnet") {
		return false
	}
	switch filepath.Base(driver) {
	case "qmi_wwan", "cdc_mbim", "mhi_net", "ipa", "iosm", "t7xx", "huawei_cdc_ncm":
		return false
	}
	if _, err := os.Stat(filepath.Join(base, "device")); err == nil {
		return true
	}
	lowers, _ := filepath.Glob(filepath.Join(base, "lower_*"))
	for _, lower := range lowers {
		if ethernetDevice(strings.TrimPrefix(filepath.Base(lower), "lower_"), seen) {
			return true
		}
	}
	return false
}

func currentLAN(ctx context.Context) (lanRoutes, error) {
	if routes, ok := ctx.Value(lanRoutesKey{}).(lanRoutes); ok {
		return routes, nil
	}
	// Android netlink cannot reliably distinguish app-accessible networks.
	if runtime.GOOS == "android" {
		return nil, nil
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var routes lanRoutes
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		if iface.Flags&net.FlagLoopback == 0 && !ethernetDevice(iface.Name, make(map[string]bool)) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			prefix, err := netip.ParsePrefix(a.String())
			if err == nil && prefix.Bits() > 0 {
				routes = append(routes, lanRoute{prefix: prefix.Masked(), device: iface.Name})
			}
		}
	}
	return routes, nil
}

func (r lanRoute) accepts(ip netip.Addr) bool {
	return (ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) && r.prefix.Contains(ip)
}

func (r lanRoute) bindSocket(_, _ string, raw syscall.RawConn) error {
	var bindErr error
	err := raw.Control(func(fd uintptr) {
		// Refuse gateway routes even if the routing table changes after discovery.
		bindErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_DONTROUTE, 1)
		if bindErr != nil {
			return
		}
		if r.bind != nil {
			bindErr = r.bind(fd)
		} else {
			bindErr = unix.BindToDevice(int(fd), r.device)
		}
	})
	if err != nil {
		return err
	}
	return bindErr
}

func (routes lanRoutes) dial(ctx context.Context, network, address string) (net.Conn, error) {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, err
	}
	ip := ap.Addr().Unmap()
	var last error
	for _, route := range routes {
		if !route.accepts(ip) {
			continue
		}
		dial := net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second, Control: route.bindSocket}
		dest := ap
		if ip.Is6() && ip.IsLinkLocalUnicast() && route.device != "" {
			dest = netip.AddrPortFrom(ip.WithZone(route.device), ap.Port())
		}
		conn, err := dial.DialContext(ctx, network, dest.String())
		if err == nil {
			return conn, nil
		}
		last = err
	}
	if last != nil {
		return nil, last
	}
	return nil, fmt.Errorf("%s is outside local network routes", address)
}

// Android supplies DNS servers per Network. Only send queries to an on-link
// server, through the interface on which Android reported it. Linux uses its
// configured resolver addresses with the same direct-route restriction.
func (routes lanRoutes) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	type nameServer struct {
		device  string
		address netip.Addr
	}
	tried := make(map[nameServer]bool)
	for _, route := range routes {
		for _, ip := range route.dns {
			if !route.accepts(ip) {
				continue
			}
			dns := nameServer{device: route.device, address: ip}
			if tried[dns] {
				continue
			}
			tried[dns] = true
			resolver := net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (lanRoutes{route}).dial(ctx, network, netip.AddrPortFrom(ip, 53).String())
			}}
			if ips, err := resolver.LookupNetIP(ctx, "ip", host); err == nil {
				return ips, nil
			}
		}
	}
	resolver := net.Resolver{PreferGo: true, Dial: routes.dial}
	return resolver.LookupNetIP(ctx, "ip", host)
}

func (routes lanRoutes) candidates(ctx context.Context, p content.Peer) []content.Peer {
	host, port, err := net.SplitHostPort(p.Address)
	if err != nil {
		return nil
	}
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip.Unmap()}
	} else if strings.EqualFold(host, "localhost") {
		ips = []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback()}
	} else {
		if !slices.ContainsFunc(routes, func(r lanRoute) bool { return !r.prefix.Addr().IsLoopback() }) {
			return nil
		}
		// Scoped DNS uses only reachable on-link name servers. Pin the numeric
		// result so a later lookup cannot change the destination mid-cycle.
		ips, err = routes.lookup(ctx, host)
		if err != nil {
			return nil
		}
	}
	var out []content.Peer
	for _, ip := range ips {
		ip = ip.Unmap()
		if slices.ContainsFunc(routes, func(r lanRoute) bool { return r.accepts(ip) }) {
			out = append(out, content.Peer{ID: p.ID, Address: net.JoinHostPort(ip.String(), port)})
		}
	}
	return out
}

// scheduledPeers admits peers only after a mutually authenticated metadata
// request succeeds. The returned context binds all subsequent requests in
// the same cycle, including UnixFS block transfers, to those local routes.
func (e *Engine) scheduledPeers(ctx context.Context) (context.Context, []content.Peer, error) {
	routes, err := currentLAN(ctx)
	ctx = e.node.WithDialer(ctx, routes.dial)
	if err != nil || len(routes) == 0 {
		return ctx, nil, err
	}
	peers := e.view().Peers
	selected := make([]content.Peer, len(peers))
	var group sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, p := range peers {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			group.Wait()
			return ctx, nil, ctx.Err()
		}
		group.Go(func() {
			defer func() { <-slots }()
			probe, done := context.WithTimeout(ctx, 3*time.Second)
			defer done()
			for _, candidate := range routes.candidates(probe, p) {
				if _, err := e.node.Head(probe, candidate); err == nil {
					selected[i] = candidate
					return
				}
			}
		})
	}
	group.Wait()
	if ctx.Err() != nil {
		return ctx, nil, ctx.Err()
	}
	return ctx, slices.DeleteFunc(selected, func(p content.Peer) bool { return p.ID == "" }), nil
}
