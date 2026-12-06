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

func openSettings(allFiles bool) error {
	return jni.Do(jni.JVMFor(app.JavaVM()), func(e jni.Env) error {
		ctx := jni.Object(app.AppContext())
		uriClass := jni.FindClass(e, "android/net/Uri")
		uri, err := jni.CallStaticObjectMethod(e, uriClass, jni.GetStaticMethodID(e, uriClass, "parse", "(Ljava/lang/String;)Landroid/net/Uri;"), jni.Value(jni.JavaString(e, "package:dev.uberdever.storageprobe")))
		if err != nil {
			return err
		}
		action := "android.settings.APPLICATION_DETAILS_SETTINGS"
		if allFiles {
			action = "android.settings.MANAGE_APP_ALL_FILES_ACCESS_PERMISSION"
		}
		cls := jni.FindClass(e, "android/content/Intent")
		init := jni.GetMethodID(e, cls, "<init>", "(Ljava/lang/String;Landroid/net/Uri;)V")
		intent, err := jni.NewObject(e, cls, init, jni.Value(jni.JavaString(e, action)), jni.Value(uri))
		if err != nil {
			return err
		}
		_, err = jni.CallObjectMethod(e, intent, jni.GetMethodID(e, cls, "addFlags", "(I)Landroid/content/Intent;"), jni.Value(0x10000000))
		if err != nil {
			return err
		}
		return jni.CallVoidMethod(e, ctx, jni.GetMethodID(e, jni.GetObjectClass(e, ctx), "startActivity", "(Landroid/content/Intent;)V"), jni.Value(intent))
	})
}
