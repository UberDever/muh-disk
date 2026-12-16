package main

/*
#include <jni.h>
*/
import "C"

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"runtime/cgo"
	"time"
	"unsafe"

	"gioui.org/app"
	"git.wow.st/gmp/jni"
)

func updateSyncJob() error {
	deviceRepos.cancelChangedWindows()
	dir, err := app.DataDir()
	if err != nil {
		return err
	}
	deviceRepos.mu.Lock()
	defer deviceRepos.mu.Unlock()
	return scheduleSyncFromSettings(filepath.Join(dir, "repositories"))
}

// Called by the Activity while it already holds the catalog lock.
func scheduleSyncFromSettings(dir string) error {
	if deviceRepos.wakeChanged != nil {
		deviceRepos.signalWindowsLocked()
		return nil
	}
	next, err := nextSyncTime(dir, time.Now())
	if err != nil {
		return err
	}
	return jni.Do(jni.JVMFor(app.JavaVM()), func(e jni.Env) error {
		appCtx := jni.Object(app.AppContext())
		class, err := jni.LoadClass(e, jni.ClassLoaderFor(e, appCtx), "org.gioui.SyncJob")
		if err != nil {
			return err
		}
		journal := deviceRepos.journal
		if journal != nil {
			inspect := jni.GetStaticMethodID(e, class, "pending", "(Landroid/content/Context;)Ljava/lang/String;")
			value, readErr := jni.CallStaticObjectMethod(e, class, inspect, jni.Value(appCtx))
			if readErr == nil {
				journal.Add("", "info", "Android sync scheduler · "+jni.GoString(e, jni.String(value)))
			} else {
				journal.AddError("", readErr)
			}
		}
		err = scheduleSyncJNI(e, class, appCtx, next, 0, 0, false)
		if err == nil && journal != nil {
			journal.Add("", "info", syncRequestMessage(next))
		}
		return err
	})
}

func scheduleSyncJNI(e jni.Env, class jni.Class, appCtx jni.Object, at int64, finishing int, token C.jlong, clock bool) error {
	schedule := jni.GetStaticMethodID(e, class, "schedule", "(Landroid/content/Context;JIJZ)V")
	var resetClock jni.Value
	if clock {
		resetClock = jni.TRUE
	}
	return jni.CallStaticVoidMethod(e, class, schedule, jni.Value(appCtx), jni.Value(at), jni.Value(finishing), jni.Value(token), resetClock)
}

//export Java_org_gioui_SyncJob_runDue
func Java_org_gioui_SyncJob_runDue(env *C.JNIEnv, class C.jclass, token C.jlong, appCtx C.jobject, path C.jstring, id C.jint, due C.jlong, diagnostics C.jstring) C.jboolean {
	e := jni.EnvFor(uintptr(unsafe.Pointer(env)))
	dir := jni.GoString(e, jni.String(path))
	ctx := cgo.Handle(token).Value().(repositoryJobRun).ctx
	err := deviceRepos.scheduledSyncs(ctx, dir, int64(due), func(next int64) error {
		return scheduleSyncJNI(e, jni.Class(class), jni.Object(appCtx), next, int(id), token, false)
	}, jni.GoString(e, jni.String(diagnostics)))
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Printf("Scheduled Android sync: %v", err)
		}
		return C.JNI_FALSE
	}
	return C.JNI_TRUE
}
