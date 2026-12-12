package replica

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const wifiUnavailable = "Connect both devices to the same Wi-Fi and check that your VPN permits local network access."
const wifiBlocked = "Android blocked direct Wi-Fi access. Check this app’s network permission and the VPN’s local network policy."

type peerRoute struct {
	handle     uint64
	iface      string
	ifindex    int
	ips        []netip.Addr
	dns        []netip.AddrPort
	privateDNS bool
	problem    string
}

// A route's context ends when Android changes the network, its local addresses,
// or the app's permission to use it. Every HTTP exchange uses one generation.
type peerNetwork struct {
	source net.Addr // Optional source address selected by the Linux CLI.
	mu     sync.Mutex
	route  peerRoute
	live   context.Context
	end    context.CancelFunc
	bind   func(peerRoute, uintptr) error
}

func newPeerNetwork(bind func(peerRoute, uintptr) error) *peerNetwork {
	live, end := context.WithCancel(context.Background())
	return &peerNetwork{route: peerRoute{problem: wifiUnavailable}, live: live, end: end, bind: bind}
}

func (n *peerNetwork) current() (peerRoute, context.Context) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.route, n.live
}

func (n *peerNetwork) set(route peerRoute) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.route.handle == route.handle && n.route.iface == route.iface && n.route.ifindex == route.ifindex &&
		n.route.problem == route.problem && n.route.privateDNS == route.privateDNS &&
		slices.Equal(n.route.ips, route.ips) && slices.Equal(n.route.dns, route.dns) {
		return
	}
	n.route = route
	n.renewLocked()
}

// A default VPN can start or stop while the physical Wi-Fi remains connected.
// Recheck socket permissions and withdraw the previous listener immediately.
func (n *peerNetwork) policyChanged() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.route.handle != 0 {
		n.renewLocked()
	}
}

func (n *peerNetwork) renewLocked() {
	n.end()
	n.live, n.end = context.WithCancel(context.Background())
}

// Android restricts Go's netlink interface enumeration. A numeric scope does
// not depend on resolving the interface name through that API.
func (r peerRoute) zone() string {
	if r.ifindex > 0 {
		return strconv.Itoa(r.ifindex)
	}
	return r.iface
}

func (n *peerNetwork) socketControl(route peerRoute) func(string, string, syscall.RawConn) error {
	return func(_, _ string, conn syscall.RawConn) error {
		var bindErr error
		if err := conn.Control(func(fd uintptr) { bindErr = n.bind(route, fd) }); err != nil {
			return err
		}
		if bindErr != nil {
			if errors.Is(bindErr, syscall.EPERM) || errors.Is(bindErr, syscall.EACCES) {
				return fmt.Errorf("Android denied direct Wi-Fi on %s. Check the app’s network permission and the VPN’s LAN setting (%w)", route.iface, bindErr)
			}
			return fmt.Errorf("bind to Wi-Fi %s: %w", route.iface, bindErr)
		}
		return nil
	}
}

// Android's system resolver can switch to the default VPN DNS if access to
// an explicitly requested network is revoked. Send each DNS query on a bound
// socket to a resolver advertised by the selected Wi-Fi network itself.
func (n *peerNetwork) resolve(ctx context.Context, route peerRoute, host string) ([]netip.Addr, error) {
	if route.privateDNS {
		return nil, errors.New("Android Private DNS is enabled. Use the IP invitation from the peer’s Peers screen")
	}
	var last error = errors.New("Wi-Fi has no DNS server. Use the IP invitation from the peer’s Peers screen")
	d := net.Dialer{Control: n.socketControl(route)}
	for _, server := range route.dns {
		resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return d.DialContext(ctx, network, server.String())
		}}
		query, cancel := context.WithTimeout(ctx, 5*time.Second)
		ips, err := resolver.LookupNetIP(query, "ip", host)
		cancel()
		if err == nil {
			return ips, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		last = err
	}
	return nil, last
}

func (n *peerNetwork) dial(ctx context.Context, route peerRoute, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var targets []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		targets = []netip.Addr{ip}
	} else {
		targets, err = n.resolve(ctx, route, host)
		if err != nil {
			return nil, fmt.Errorf("resolve %s on Wi-Fi (%w)", host, err)
		}
	}
	d := net.Dialer{Timeout: 10 * time.Second, LocalAddr: n.source, Control: n.socketControl(route)}
	var last error
	for _, ip := range targets {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		ip = ip.Unmap()
		// A link-local invitation can be shared across devices with different interface names.
		if ip.Is6() && ip.IsLinkLocalUnicast() {
			ip = ip.WithZone(route.zone())
		}
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if err == nil || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			return conn, err
		}
		last = err
	}
	if last == nil {
		last = errors.New("no IP address returned")
	}
	return nil, fmt.Errorf("could not reach %s on Wi-Fi. Check the peer’s current invitation and the VPN’s local network policy (%w)", address, last)
}

type peerService struct {
	invite, status string
	live           context.Context
}

// Invitation is a frame-safe snapshot of the bound listener, including its
// actual port. An invalidated network immediately invalidates its invitation.
func (r *Repo) Invitation() (invite, status string) {
	if r.ctx.Err() != nil {
		return "", "Repository closed"
	}
	if r.device != nil {
		return r.device.Invitation()
	}
	s := r.service.Load()
	if s == nil || s.live.Err() != nil {
		return "", "Updating Wi-Fi connection…"
	}
	return s.invite, s.status
}

func (r *Repo) listenPeers(ready chan struct{}) {
	defer r.checkoutWG.Done()
	for r.ctx.Err() == nil {
		route, live := r.network.current()
		ctx, cancel := context.WithCancel(r.ctx)
		expire := context.AfterFunc(live, cancel)
		listeners, status := r.listen(ctx, route)
		s := &peerService{status: status, live: live}
		var serving sync.WaitGroup
		if len(listeners) > 0 {
			addr := listeners[0].Addr().(*net.TCPAddr).AddrPort()
			// The recipient supplies its own interface scope for link-local IPv6.
			addr = netip.AddrPortFrom(addr.Addr().WithZone(""), addr.Port())
			s.invite = r.PeerInvitation(Peer{Address: addr.String(), ID: r.ID})
		}
		for _, ln := range listeners {
			serving.Go(func() { r.serve(ctx, ln) })
		}
		old := r.service.Swap(s)
		if s.invite != "" && (old == nil || old.invite != s.invite || old.live != s.live) {
			if r.hub != nil {
				r.hub.notify()
			} else {
				r.peerWake.notify()
			}
		}
		if old == nil || old.invite != s.invite || old.status != s.status {
			switch {
			case s.invite != "":
				r.event("info", "Listening for peers on Wi-Fi · "+listeners[0].Addr().String())
			case status == wifiUnavailable:
				r.event("waiting", status)
			case status != "" && ctx.Err() == nil:
				if status == wifiBlocked {
					r.event("warning", "Wi-Fi listener · "+status)
				} else {
					r.event("warning", status)
				}
			}
		}
		if ready != nil {
			close(ready)
			ready = nil
		}
		// Android can lift a bind restriction without assigning a new Wi-Fi address.
		// Retry only a failed listener. Rejoining Wi-Fi never initiates a sync.
		var retry <-chan time.Time
		if len(listeners) == 0 && route.handle != 0 {
			retry = time.After(10 * time.Second)
		}
		select {
		case <-ctx.Done():
		case <-retry:
		}
		cancel()
		expire()
		serving.Wait()
	}
}

func (r *Repo) listen(ctx context.Context, route peerRoute) ([]net.Listener, string) {
	if route.handle == 0 {
		return nil, route.problem
	}
	port := r.Config().Port
	lc := net.ListenConfig{Control: r.network.socketControl(route)}
	var listeners []net.Listener
	var last error
	for _, ip := range route.ips {
		ln, err := lc.Listen(ctx, "tcp", net.JoinHostPort(ip.String(), strconv.Itoa(port)))
		if err != nil {
			last = err
			continue
		}
		if port == 0 {
			port = ln.Addr().(*net.TCPAddr).Port
			if r.hub != nil {
				err = r.hub.update(func(s *deviceState) error { s.Port = port; return nil })
			} else {
				r.mu.Lock()
				cfg := r.cfg
				cfg.Port = port
				err = r.saveCfg(cfg)
				r.mu.Unlock()
			}
			if err != nil {
				ln.Close()
				return nil, "Could not save the Wi-Fi port · " + err.Error()
			}
		}
		listeners = append(listeners, ln)
	}
	if len(listeners) == 0 && last != nil {
		return nil, "Wi-Fi listener unavailable · " + last.Error()
	}
	return listeners, ""
}

type wifiCandidate struct {
	peerRoute
	wifi, vpn, notVPN, checked, allowed bool
}

// ConnectivityManager serializes callbacks on its connectivity thread. A
// network becomes eligible only after capabilities, addresses and an explicit
// unblocked status have all arrived. Keep a working Wi-Fi network when possible.
type wifiTracker struct {
	network *peerNetwork
	links   map[uint64]*wifiCandidate
}

func (w *wifiTracker) update(handle uint64, change func(*wifiCandidate)) {
	if handle == 0 {
		return
	}
	if w.links == nil {
		w.links = make(map[uint64]*wifiCandidate)
	}
	if change == nil {
		delete(w.links, handle)
	} else {
		if w.links[handle] == nil {
			w.links[handle] = &wifiCandidate{peerRoute: peerRoute{handle: handle}}
		}
		change(w.links[handle])
	}
	old, _ := w.network.current()
	best := peerRoute{problem: wifiUnavailable}
	for _, s := range w.links {
		if !s.wifi || s.vpn || !s.notVPN || s.iface == "" || len(s.ips) == 0 {
			continue
		}
		if !s.allowed {
			if s.checked && best.handle == 0 {
				best.problem = wifiBlocked
			}
			continue
		}
		if s.handle == old.handle {
			best = s.peerRoute
			break
		}
		if best.handle == 0 || s.handle < best.handle {
			best = s.peerRoute
		}
	}
	w.network.set(best)
}

func interfaceAddresses(zone, raw string) []netip.Addr {
	var ips []netip.Addr
	for _, host := range strings.Fields(raw) {
		ip, err := netip.ParseAddr(host)
		if err != nil || ip.IsLoopback() || !(ip.IsGlobalUnicast() || ip.IsLinkLocalUnicast()) {
			continue
		}
		ip = ip.Unmap().WithZone("")
		if ip.Is6() && ip.IsLinkLocalUnicast() {
			ip = ip.WithZone(zone)
		}
		if !slices.Contains(ips, ip) {
			ips = append(ips, ip)
		}
	}
	return ips
}

func wifiAddresses(zone, raw string) []netip.Addr {
	ips := interfaceAddresses(zone, raw)
	slices.SortStableFunc(ips, func(a, b netip.Addr) int {
		return addressPreference(a) - addressPreference(b)
	})
	return ips
}

func addressPreference(ip netip.Addr) int {
	if ip.Is4() {
		return 0
	}
	if ip.IsLinkLocalUnicast() {
		return 2
	}
	return 1
}
