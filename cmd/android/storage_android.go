package main

import (
	"fmt"
	"gioui.org/app"
	"git.wow.st/gmp/jni"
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

func openStorageSettings() error {
	return launchIntent("intent:dev.uberdever.muhdisk.v03#Intent;scheme=package;action=android.settings.MANAGE_APP_ALL_FILES_ACCESS_PERMISSION;end")
}

// parseUri constructs the Intent inside Android. The pinned JNI module's
// NewObject wrapper calls the variadic constructor with a jvalue array.
func launchIntent(target string) error {
	return jni.Do(jni.JVMFor(app.JavaVM()), func(e jni.Env) error {
		intentClass := jni.FindClass(e, "android/content/Intent")
		parse := jni.GetStaticMethodID(e, intentClass, "parseUri", "(Ljava/lang/String;I)Landroid/content/Intent;")
		intent, err := jni.CallStaticObjectMethod(e, intentClass, parse, jni.Value(jni.JavaString(e, target)), 1) // URI_INTENT_SCHEME
		if err != nil {
			return err
		}
		addFlags := jni.GetMethodID(e, intentClass, "addFlags", "(I)Landroid/content/Intent;")
		const newTask = 0x10000000 // Starting from the application context.
		if _, err := jni.CallObjectMethod(e, intent, addFlags, newTask); err != nil {
			return err
		}
		ctx := jni.Object(app.AppContext())
		start := jni.GetMethodID(e, jni.GetObjectClass(e, ctx), "startActivity", "(Landroid/content/Intent;)V")
		return jni.CallVoidMethod(e, ctx, start, jni.Value(intent))
	})
}

func checkAppUpdate() (message string, err error) {
	err = jni.Do(jni.JVMFor(app.JavaVM()), func(e jni.Env) error {
		ctx := jni.Object(app.AppContext())
		cls, err := jni.LoadClass(e, jni.ClassLoaderFor(e, ctx), "org.gioui.AppUpdate")
		if err != nil {
			return err
		}
		method := jni.GetStaticMethodID(e, cls, "check", "(Landroid/content/Context;)Ljava/lang/String;")
		result, err := jni.CallStaticObjectMethod(e, cls, method, jni.Value(ctx))
		if err == nil {
			message = jni.GoString(e, jni.String(result))
		}
		return err
	})
	return
}

func deviceAccess(action string) (string, error) {
	var report string
	err := jni.Do(jni.JVMFor(app.JavaVM()), func(e jni.Env) error {
		ctx := jni.Object(app.AppContext())
		cls, err := jni.LoadClass(e, jni.ClassLoaderFor(e, ctx), "org.gioui.DeviceAccess")
		if err != nil {
			return err
		}
		if action != "" {
			method := jni.GetStaticMethodID(e, cls, "settings", "(Landroid/content/Context;Ljava/lang/String;)V")
			return jni.CallStaticVoidMethod(e, cls, method, jni.Value(ctx), jni.Value(jni.JavaString(e, action)))
		}
		method := jni.GetStaticMethodID(e, cls, "report", "(Landroid/content/Context;)Ljava/lang/String;")
		value, err := jni.CallStaticObjectMethod(e, cls, method, jni.Value(ctx))
		if err == nil {
			report = jni.GoString(e, jni.String(value))
		}
		return err
	})
	return report, err
}
