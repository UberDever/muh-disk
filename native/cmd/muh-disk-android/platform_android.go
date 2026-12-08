package main

import (
	"fmt"
	"gioui.org/app"
	"git.wow.st/gmp/jni"
	"strings"
)

func sharedVolume() (string, error) {
	var path string
	err := jni.Do(jni.JVMFor(app.JavaVM()), func(e jni.Env) error {
		env := jni.FindClass(e, "android/os/Environment")
		method := jni.GetStaticMethodID(e, env, "getExternalStorageDirectory", "()Ljava/io/File;")
		f, err := jni.CallStaticObjectMethod(e, env, method)
		if err != nil {
			return err
		}
		get := jni.GetMethodID(e, jni.GetObjectClass(e, f), "getAbsolutePath", "()Ljava/lang/String;")
		s, err := jni.CallObjectMethod(e, f, get)
		if err == nil {
			path = jni.GoString(e, jni.String(s))
		}
		return err
	})
	if err == nil && path == "" {
		err = fmt.Errorf("Android returned an empty shared-storage path")
	}
	return path, err
}

// parseUri constructs the Intent inside Android. The pinned JNI module's
// NewObject wrapper calls the variadic constructor with a jvalue array.
func openStorageSettings() error {
	return jni.Do(jni.JVMFor(app.JavaVM()), func(e jni.Env) error {
		const target = "intent:dev.uberdever.muhdisk.nativeapp#Intent;scheme=package;action=android.settings.MANAGE_APP_ALL_FILES_ACCESS_PERMISSION;launchFlags=0x10000000;end"
		intentClass := jni.FindClass(e, "android/content/Intent")
		parse := jni.GetStaticMethodID(e, intentClass, "parseUri", "(Ljava/lang/String;I)Landroid/content/Intent;")
		intent, err := jni.CallStaticObjectMethod(e, intentClass, parse, jni.Value(jni.JavaString(e, target)), 1) // URI_INTENT_SCHEME
		if err != nil {
			return err
		}
		ctx := jni.Object(app.AppContext())
		start := jni.GetMethodID(e, jni.GetObjectClass(e, ctx), "startActivity", "(Landroid/content/Intent;)V")
		return jni.CallVoidMethod(e, ctx, start, jni.Value(intent))
	})
}

func withTransferService(call func(jni.Env, jni.Class, jni.Object) error) error {
	return withAppClass("dev.uberdever.muhdisk.nativeapp.TransferService", call)
}

func withAppClass(name string, call func(jni.Env, jni.Class, jni.Object) error) error {
	return jni.Do(jni.JVMFor(app.JavaVM()), func(e jni.Env) error {
		ctx := jni.Object(app.AppContext())
		getLoader := jni.GetMethodID(e, jni.GetObjectClass(e, ctx), "getClassLoader", "()Ljava/lang/ClassLoader;")
		loader, err := jni.CallObjectMethod(e, ctx, getLoader)
		if err != nil {
			return err
		}
		cls, err := jni.LoadClass(e, loader, name)
		if err != nil {
			return err
		}
		return call(e, cls, ctx)
	})
}
func beginService(label string) error {
	return withTransferService(func(e jni.Env, cls jni.Class, ctx jni.Object) error {
		method := jni.GetStaticMethodID(e, cls, "begin", "(Landroid/content/Context;Ljava/lang/String;)V")
		return jni.CallStaticVoidMethod(e, cls, method, jni.Value(ctx), jni.Value(jni.JavaString(e, label)))
	})
}
func transferPass(begin bool) error {
	return withTransferService(func(e jni.Env, cls jni.Class, ctx jni.Object) error {
		var active jni.Value
		if begin {
			active = 1
		}
		method := jni.GetStaticMethodID(e, cls, "transferPass", "(Landroid/content/Context;Z)V")
		return jni.CallStaticVoidMethod(e, cls, method, jni.Value(ctx), active)
	})
}
func serviceActive() (bool, error) {
	var active bool
	err := withTransferService(func(e jni.Env, cls jni.Class, ctx jni.Object) error {
		var err error
		active, err = jni.CallStaticBooleanMethod(e, cls, jni.GetStaticMethodID(e, cls, "active", "()Z"))
		return err
	})
	return active, err
}
func finishService() error {
	return withTransferService(func(e jni.Env, cls jni.Class, ctx jni.Object) error {
		return jni.CallStaticVoidMethod(e, cls, jni.GetStaticMethodID(e, cls, "finish", "()V"))
	})
}
func notificationSettings(view uintptr) error {
	if view == 0 {
		return fmt.Errorf("open this app to enable notifications")
	}
	return withTransferService(func(e jni.Env, cls jni.Class, ctx jni.Object) error {
		method := jni.GetStaticMethodID(e, cls, "askForNotifications", "(Landroid/view/View;)V")
		return jni.CallStaticVoidMethod(e, cls, method, jni.Value(view))
	})
}

func lanAddresses() ([]string, error) {
	var addresses []string
	err := withTransferService(func(e jni.Env, cls jni.Class, ctx jni.Object) error {
		method := jni.GetStaticMethodID(e, cls, "addresses", "(Landroid/content/Context;)Ljava/lang/String;")
		s, err := jni.CallStaticObjectMethod(e, cls, method, jni.Value(ctx))
		if err == nil {
			addresses = strings.Fields(jni.GoString(e, jni.String(s)))
		}
		return err
	})
	return addresses, err
}
