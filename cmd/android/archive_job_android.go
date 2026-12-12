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
	"unsafe"

	"gioui.org/app"
	"git.wow.st/gmp/jni"
)

func updateArchiveJob() error {
	if current := deviceRepos.running.Load(); current != nil {
		cfg := current.repo.Config()
		if cfg.ArchiveFolder != current.cfg.ArchiveFolder || cfg.ArchiveDays != current.cfg.ArchiveDays {
			current.cancel()
		}
	}
	deviceRepos.mu.Lock()
	defer deviceRepos.mu.Unlock()
	dir, err := app.DataDir()
	if err != nil {
		return err
	}
	return scheduleArchiveFromSettings(filepath.Join(dir, "repositories"))
}

func scheduleArchiveFromSettings(dir string) error {
	next, err := nextArchiveTime(dir, nil)
	if err != nil {
		return err
	}
	return jni.Do(jni.JVMFor(app.JavaVM()), func(e jni.Env) error {
		appCtx := jni.Object(app.AppContext())
		class, err := jni.LoadClass(e, jni.ClassLoaderFor(e, appCtx), "org.gioui.ArchiveJob")
		if err != nil {
			return err
		}
		return scheduleArchiveJNI(e, class, appCtx, next, 0)
	})
}

func scheduleArchiveJNI(e jni.Env, class jni.Class, appCtx jni.Object, at int64, finishing int) error {
	schedule := jni.GetStaticMethodID(e, class, "schedule", "(Landroid/content/Context;JI)V")
	return jni.CallStaticVoidMethod(e, class, schedule, jni.Value(appCtx), jni.Value(at), jni.Value(finishing))
}

type repositoryJobRun struct {
	ctx    context.Context
	cancel context.CancelFunc
}

//export Java_org_gioui_RepositoryJob_prepare
func Java_org_gioui_RepositoryJob_prepare(env *C.JNIEnv, class C.jclass) C.jlong {
	ctx, cancel := context.WithCancel(context.Background())
	return C.jlong(cgo.NewHandle(repositoryJobRun{ctx, cancel}))
}

//export Java_org_gioui_RepositoryJob_cancel
func Java_org_gioui_RepositoryJob_cancel(env *C.JNIEnv, class C.jclass, token C.jlong, release C.jboolean) {
	h := cgo.Handle(token)
	h.Value().(repositoryJobRun).cancel()
	if release != 0 {
		h.Delete()
	}
}

//export Java_org_gioui_ArchiveJob_runDue
func Java_org_gioui_ArchiveJob_runDue(env *C.JNIEnv, class C.jclass, token C.jlong, appCtx C.jobject, path C.jstring, id C.jint) C.jboolean {
	e := jni.EnvFor(uintptr(unsafe.Pointer(env)))
	dir := jni.GoString(e, jni.String(path))
	ctx := cgo.Handle(token).Value().(repositoryJobRun).ctx
	err := deviceRepos.scheduledArchives(ctx, dir, func(next int64) error {
		return scheduleArchiveJNI(e, jni.Class(class), jni.Object(appCtx), next, int(id))
	})
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Printf("Schedule Android archive: %v", err)
		}
		return C.JNI_FALSE
	}
	return C.JNI_TRUE
}
