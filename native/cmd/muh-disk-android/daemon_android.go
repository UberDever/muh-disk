package main

/*
#include <jni.h>
*/
import "C"

import (
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // Resolve the device's IANA timezone even on stripped-down Android images.

	"git.wow.st/gmp/jni"
)

var androidDaemon = daemonWorker{cycle: runDaemonCycle, end: daemonEnded, done: finishDaemonPulse}

//export Java_dev_uberdever_muhdisk_nativeapp_TransferService_daemonSignal
func Java_dev_uberdever_muhdisk_nativeapp_TransferService_daemonSignal(env *C.JNIEnv, cls C.jclass, active C.jboolean, ticket C.jlong) {
	androidDaemon.signal(active != 0, int64(ticket))
}

func daemonOpen() error {
	return withTransferService(func(e jni.Env, cls jni.Class, ctx jni.Object) error {
		method := jni.GetStaticMethodID(e, cls, "openDaemon", "(Landroid/content/Context;)V")
		return jni.CallStaticVoidMethod(e, cls, method, jni.Value(ctx))
	})
}

func daemonSetEnabled(enable bool) error {
	return withTransferService(func(e jni.Env, cls jni.Class, ctx jni.Object) error {
		var value jni.Value
		if enable {
			value = 1
		}
		method := jni.GetStaticMethodID(e, cls, "setDaemon", "(Landroid/content/Context;Z)V")
		return jni.CallStaticVoidMethod(e, cls, method, jni.Value(ctx), value)
	})
}

func daemonState() (string, error) {
	var state string
	err := withTransferService(func(e jni.Env, cls jni.Class, ctx jni.Object) error {
		method := jni.GetStaticMethodID(e, cls, "daemonState", "(Landroid/content/Context;)Ljava/lang/String;")
		result, err := jni.CallStaticObjectMethod(e, cls, method, jni.Value(ctx))
		if err == nil {
			state = jni.GoString(e, jni.String(result))
		}
		return err
	})
	return state, err
}

func finishDaemonPulse(ticket int64) {
	_ = withTransferService(func(e jni.Env, cls jni.Class, _ jni.Object) error {
		method := jni.GetStaticMethodID(e, cls, "finishPulse", "(J)V")
		return jni.CallStaticVoidMethod(e, cls, method, jni.Value(ticket))
	})
}

func androidLocalNow() time.Time {
	now := time.Now()
	var spec string
	err := withTransferService(func(e jni.Env, cls jni.Class, _ jni.Object) error {
		method := jni.GetStaticMethodID(e, cls, "timeZone", "()Ljava/lang/String;")
		result, err := jni.CallStaticObjectMethod(e, cls, method)
		if err == nil {
			spec = jni.GoString(e, jni.String(result))
		}
		return err
	})
	if err != nil {
		return now
	}
	id, offset, _ := strings.Cut(spec, "\n")
	if zone, err := time.LoadLocation(id); id != "" && err == nil {
		return now.In(zone)
	}
	if ms, err := strconv.Atoi(offset); err == nil {
		return now.In(time.FixedZone(id, ms/1000))
	}
	return now
}

func daemonWake() error {
	return withTransferService(func(e jni.Env, cls jni.Class, _ jni.Object) error {
		method := jni.GetStaticMethodID(e, cls, "pulseIfRunning", "()V")
		return jni.CallStaticVoidMethod(e, cls, method)
	})
}

func setDaemonTimers(next time.Time, retry time.Duration) error {
	var millis int64
	if !next.IsZero() {
		millis = next.UnixMilli()
	}
	return withTransferService(func(e jni.Env, cls jni.Class, _ jni.Object) error {
		method := jni.GetStaticMethodID(e, cls, "setTimers", "(JJ)V")
		return jni.CallStaticVoidMethod(e, cls, method, jni.Value(millis), jni.Value(retry.Milliseconds()))
	})
}

func daemonNotificationsEnabled() (bool, error) {
	var enabled bool
	err := withTransferService(func(e jni.Env, cls jni.Class, ctx jni.Object) error {
		method := jni.GetStaticMethodID(e, cls, "notificationsEnabled", "(Landroid/content/Context;)Z")
		var err error
		enabled, err = jni.CallStaticBooleanMethod(e, cls, method, jni.Value(ctx))
		return err
	})
	return enabled, err
}

func offerDaemonNotifications(view uintptr) error {
	if view == 0 {
		return nil
	}
	return withTransferService(func(e jni.Env, cls jni.Class, _ jni.Object) error {
		method := jni.GetStaticMethodID(e, cls, "offerNotifications", "(Landroid/view/View;)V")
		return jni.CallStaticVoidMethod(e, cls, method, jni.Value(view))
	})
}
