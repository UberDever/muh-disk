package main

/*
#cgo LDFLAGS: -landroid
#include <android/multinetwork.h>
*/
import "C"

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"gioui.org/app"
	"git.wow.st/gmp/jni"
	"github.com/UberDever/muh-disk/native/engine"
)

func scheduledLANContext(parent context.Context) (context.Context, error) {
	offline := engine.WithLAN(parent)
	if app.JavaVM() == 0 || app.AppContext() == 0 {
		return offline, fmt.Errorf("Android application context unavailable")
	}
	var snapshot string
	err := withAppClass("dev.uberdever.muhdisk.nativeapp.ScheduledLAN", func(e jni.Env, cls jni.Class, ctx jni.Object) error {
		m := jni.GetStaticMethodID(e, cls, "snapshot", "(Landroid/content/Context;)Ljava/lang/String;")
		value, err := jni.CallStaticObjectMethod(e, cls, m, jni.Value(ctx))
		if err == nil {
			snapshot = jni.GoString(e, jni.String(value))
		}
		return err
	})
	if err != nil || snapshot == "" {
		return offline, err
	}
	var links []engine.LANLink
	for _, line := range strings.Split(snapshot, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			return offline, fmt.Errorf("invalid Android LAN routes")
		}
		handle, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil || handle == 0 {
			return offline, fmt.Errorf("invalid Android network handle")
		}
		link := engine.LANLink{Zone: fields[1]}
		for _, val := range fields[2:] {
			if raw, ok := strings.CutPrefix(val, "dns="); ok {
				ip, err := netip.ParseAddr(raw)
				if err != nil {
					return offline, err
				}
				link.DNS = append(link.DNS, ip.WithZone("").Unmap())
				continue
			}
			prefix, err := netip.ParsePrefix(val)
			if err != nil {
				return offline, err
			}
			link.Prefixes = append(link.Prefixes, prefix)
		}
		link.Bind = func(fd uintptr) error {
			// The NDK binding fails if this Network disconnects. It never falls back
			// to the process default when cellular becomes the active connection.
			result, err := C.android_setsocknetwork(C.net_handle_t(handle), C.int(fd))
			if result != 0 {
				return fmt.Errorf("bind Android LAN socket: %w", err)
			}
			return nil
		}
		links = append(links, link)
	}
	return engine.WithLAN(parent, links...), nil
}
