package replica

/*
#cgo LDFLAGS: -landroid
#include <android/multinetwork.h>
#include <jni.h>
*/
import "C"

import (
	"log"
	"net/netip"
	"sync"
	"syscall"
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

func bindWifiSocket(route peerRoute, fd uintptr) error {
	if route.handle == 0 || route.iface == "" {
		return syscall.ENETUNREACH
	}
	// Android's Network.bindSocket checks this UID's permission for the
	// physical network. Listeners also bind to its specific local addresses.
	if rc, err := C.android_setsocknetwork(C.net_handle_t(route.handle), C.int(fd)); rc != 0 {
		return err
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
