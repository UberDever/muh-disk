package replica

/*
#cgo LDFLAGS: -landroid
#include <android/multinetwork.h>
#include <errno.h>
#include <jni.h>
#include <linux/filter.h>
#include <net/if.h>
#include <string.h>
#include <sys/socket.h>

// Network binding selects egress and asks netd to check this UID's access.
// Bind ingress as well: Linux can accept a local address on another interface.
static int bind_peer_socket(net_handle_t network, int fd, const char *iface) {
	if (android_setsocknetwork(network, fd) < 0) return errno;
	if (setsockopt(fd, SOL_SOCKET, SO_BINDTODEVICE, iface, strlen(iface) + 1) == 0) return 0;
	if (errno != EPERM && errno != EACCES) return errno;
	// Older Android kernels require a capability for SO_BINDTODEVICE. On those
	// kernels restrict incoming packets by ifindex on the network-bound socket.
	unsigned int idx = if_nametoindex(iface);
	if (idx == 0) return errno ? errno : ENODEV;
	struct sock_filter instructions[] = {
		BPF_STMT(BPF_LD | BPF_W | BPF_ABS, SKF_AD_OFF + SKF_AD_IFINDEX),
		BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, idx, 0, 1),
		BPF_STMT(BPF_RET | BPF_K, UINT32_MAX),
		BPF_STMT(BPF_RET | BPF_K, 0),
	};
	struct sock_fprog filter = {.len = 4, .filter = instructions};
	return setsockopt(fd, SOL_SOCKET, SO_ATTACH_FILTER, &filter, sizeof(filter)) == 0 ? 0 : errno;
}
*/
import "C"

import (
	"context"
	"log"
	"net/netip"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"gioui.org/app"
	_ "gioui.org/app/permission/networkstate"
	"git.wow.st/gmp/jni"
)

var androidNetwork = newPeerNetwork(bindWifiSocket)
var androidWifi = wifiTracker{network: androidNetwork}
var wifiCallbacks struct {
	sync.Mutex
	generation C.jlong
}
var foregroundWifi struct {
	sync.Mutex
	observing bool
}

func systemPeerNetwork() *peerNetwork {
	ObserveForegroundWiFi()
	return androidNetwork
}

// ObserveForegroundWiFi retains the Activity's network callbacks when it
// opens or adopts a repository. A JobService holds its own, shorter lease.
func ObserveForegroundWiFi() {
	setForegroundWiFi(true)
}

// ReleaseForegroundWiFi drops the foreground lease after its last repo closes.
func ReleaseForegroundWiFi() {
	setForegroundWiFi(false)
}

func setForegroundWiFi(observe bool) {
	foregroundWifi.Lock()
	defer foregroundWifi.Unlock()
	if foregroundWifi.observing == observe {
		return
	}
	err := jni.Do(jni.JVMFor(app.JavaVM()), func(e jni.Env) error {
		ctx := jni.Object(app.AppContext())
		class, err := jni.LoadClass(e, jni.ClassLoaderFor(e, ctx), "org.gioui.PeerWifi")
		if err != nil {
			return err
		}
		if observe {
			acquire := jni.GetStaticMethodID(e, class, "acquire", "(Landroid/content/Context;)V")
			return jni.CallStaticVoidMethod(e, class, acquire, jni.Value(ctx))
		}
		release := jni.GetStaticMethodID(e, class, "release", "()V")
		return jni.CallStaticVoidMethod(e, class, release)
	})
	if err != nil {
		if observe {
			androidNetwork.set(peerRoute{problem: "Could not observe Wi-Fi. Check this app’s network access (" + err.Error() + ")"})
		} else {
			log.Printf("Release foreground Wi-Fi callbacks: %v", err)
		}
		return
	}
	foregroundWifi.observing = observe
}

// SyncJob has already registered the callbacks with its Application context.
func scheduledPeerNetwork() *peerNetwork { return androidNetwork }

// WaitForScheduledWiFi gives the initial availability, link and policy callbacks
// a chance to arrive. The coordinator records the ordinary unavailable outcome
// if the route stays unusable. Subsequent route changes still cancel bound I/O.
func WaitForScheduledWiFi(ctx context.Context) {
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	for {
		route, changed := androidNetwork.current()
		if route.handle != 0 || route.problem == wifiBlocked {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			return
		case <-changed.Done():
		}
	}
}

func bindWifiSocket(route peerRoute, fd uintptr) error {
	if route.handle == 0 || route.iface == "" {
		return syscall.ENETUNREACH
	}
	iface := C.CString(route.iface)
	defer C.free(unsafe.Pointer(iface))
	if code := C.bind_peer_socket(C.net_handle_t(route.handle), C.int(fd), iface); code != 0 {
		return syscall.Errno(code)
	}
	return nil
}

//export Java_org_gioui_PeerWifi_reset
func Java_org_gioui_PeerWifi_reset(env *C.JNIEnv, class C.jclass) C.jlong {
	wifiCallbacks.Lock()
	defer wifiCallbacks.Unlock()
	wifiCallbacks.generation++
	androidWifi.links = nil
	androidNetwork.set(peerRoute{problem: wifiUnavailable})
	return wifiCallbacks.generation
}

//export Java_org_gioui_PeerWifi_policyChanged
func Java_org_gioui_PeerWifi_policyChanged(env *C.JNIEnv, class C.jclass, generation C.jlong) {
	wifiCallbacks.Lock()
	defer wifiCallbacks.Unlock()
	if generation == wifiCallbacks.generation {
		androidNetwork.policyChanged()
	}
}

func updateWifi(generation, id C.jlong, change func(*wifiCandidate)) {
	wifiCallbacks.Lock()
	defer wifiCallbacks.Unlock()
	if generation == wifiCallbacks.generation {
		androidWifi.update(uint64(id), change)
	}
}

//export Java_org_gioui_PeerWifi_capabilities
func Java_org_gioui_PeerWifi_capabilities(env *C.JNIEnv, class C.jclass, generation, id C.jlong, wifi, vpn, notVPN C.jboolean) {
	updateWifi(generation, id, func(s *wifiCandidate) {
		s.wifi, s.vpn, s.notVPN = wifi != 0, vpn != 0, notVPN != 0
	})
}

//export Java_org_gioui_PeerWifi_addresses
func Java_org_gioui_PeerWifi_addresses(env *C.JNIEnv, class C.jclass, generation, id C.jlong, ifindex C.jint, iface, addresses, servers C.jbyteArray, private C.jboolean) {
	e := jni.EnvFor(uintptr(unsafe.Pointer(env)))
	updateWifi(generation, id, func(s *wifiCandidate) {
		s.ifindex = int(ifindex)
		s.iface = string(jni.GetByteArrayElements(e, jni.ByteArray(iface)))
		s.ips = wifiAddresses(s.zone(), string(jni.GetByteArrayElements(e, jni.ByteArray(addresses))))
		s.privateDNS = private != 0
		s.dns = nil
		for _, ip := range interfaceAddresses(s.zone(), string(jni.GetByteArrayElements(e, jni.ByteArray(servers)))) {
			s.dns = append(s.dns, netip.AddrPortFrom(ip, 53))
		}
	})
}

//export Java_org_gioui_PeerWifi_allowed
func Java_org_gioui_PeerWifi_allowed(env *C.JNIEnv, class C.jclass, generation, id C.jlong, allowed C.jboolean) {
	updateWifi(generation, id, func(s *wifiCandidate) { s.checked, s.allowed = true, allowed != 0 })
}

//export Java_org_gioui_PeerWifi_lost
func Java_org_gioui_PeerWifi_lost(env *C.JNIEnv, class C.jclass, generation, id C.jlong) {
	updateWifi(generation, id, nil)
}
