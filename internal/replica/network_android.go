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
	"net/netip"
	"sync"
	"syscall"
	"unsafe"

	"gioui.org/app"
	_ "gioui.org/app/permission/networkstate"
	"git.wow.st/gmp/jni"
)

var (
	androidNetwork = newPeerNetwork(bindWifiSocket)
	androidWifi    = wifiTracker{network: androidNetwork}
	startWifi      sync.Once
)

func systemPeerNetwork() *peerNetwork {
	startWifi.Do(func() {
		go func() {
			err := jni.Do(jni.JVMFor(app.JavaVM()), func(e jni.Env) error {
				ctx := jni.Object(app.AppContext())
				class, err := jni.LoadClass(e, jni.ClassLoaderFor(e, ctx), "org.gioui.PeerWifi")
				if err != nil {
					return err
				}
				start := jni.GetStaticMethodID(e, class, "start", "(Landroid/content/Context;)V")
				return jni.CallStaticVoidMethod(e, class, start, jni.Value(ctx))
			})
			if err != nil {
				androidNetwork.set(peerRoute{problem: "Could not observe Wi-Fi. Check this app’s network access (" + err.Error() + ")"})
			}
		}()
	})
	return androidNetwork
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

//export Java_org_gioui_PeerWifi_policyChanged
func Java_org_gioui_PeerWifi_policyChanged(env *C.JNIEnv, class C.jclass) {
	androidNetwork.policyChanged()
}

//export Java_org_gioui_PeerWifi_capabilities
func Java_org_gioui_PeerWifi_capabilities(env *C.JNIEnv, class C.jclass, id C.jlong, wifi, vpn, notVPN C.jboolean) {
	androidWifi.update(uint64(id), func(s *wifiCandidate) {
		s.wifi, s.vpn, s.notVPN = wifi != 0, vpn != 0, notVPN != 0
	})
}

//export Java_org_gioui_PeerWifi_addresses
func Java_org_gioui_PeerWifi_addresses(env *C.JNIEnv, class C.jclass, id C.jlong, ifindex C.jint, iface, addresses, servers C.jbyteArray, private C.jboolean) {
	e := jni.EnvFor(uintptr(unsafe.Pointer(env)))
	androidWifi.update(uint64(id), func(s *wifiCandidate) {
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
func Java_org_gioui_PeerWifi_allowed(env *C.JNIEnv, class C.jclass, id C.jlong, allowed C.jboolean) {
	androidWifi.update(uint64(id), func(s *wifiCandidate) { s.checked, s.allowed = true, allowed != 0 })
}

//export Java_org_gioui_PeerWifi_lost
func Java_org_gioui_PeerWifi_lost(env *C.JNIEnv, class C.jclass, id C.jlong) {
	androidWifi.update(uint64(id), nil)
}
