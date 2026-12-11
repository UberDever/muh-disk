package org.gioui;

import android.app.job.JobParameters;
import android.app.job.JobService;
import android.content.Context;
import android.os.Handler;
import android.os.Looper;
import android.util.Log;
import android.util.SparseArray;

// Both device jobs run in the Activity's process and can also start it cold.
// Only Gio.init starts Go main and creates a window.
abstract class RepositoryJob extends JobService {
    protected static final Object jobsLock = new Object();
    protected static final SparseArray<Work> workers = new SparseArray<>();
    private final Handler main = new Handler(Looper.getMainLooper());

    abstract boolean runRepositoryJob(long token, Context context, String dataDir, int jobID);

    // Called on the main thread under jobsLock, before the executing ID is released.
    boolean ending(Work work, boolean retry) { return retry; }

    @Override public final boolean onStartJob(JobParameters params) {
        Work work = new Work(params);
        synchronized (jobsLock) {
            workers.put(params.getJobId(), work);
        }
        new Thread(work, "muh-disk-" + getClass().getSimpleName()).start();
        return true;
    }

    @Override public final boolean onStopJob(JobParameters params) {
        synchronized (jobsLock) {
            Work work = workers.get(params.getJobId());
            if (work == null) return false;
            work.stopped = true;
            String reason = android.os.Build.VERSION.SDK_INT >= 31 ? Integer.toString(params.getStopReason()) : "unavailable";
            getSharedPreferences("job-diagnostics", 0).edit().putString("stop",
                    java.time.Instant.now() + " job " + params.getJobId() + " reason " + reason).apply();
            if (work.token != 0) cancel(work.token, false);
            boolean retry = ending(work, true);
            workers.remove(params.getJobId());
            return retry;
        }
    }

    final class Work implements Runnable {
        final JobParameters params;
        boolean stopped, handedOff;
        long token;

        Work(JobParameters params) { this.params = params; }

        @Override public void run() {
            boolean retry = true;
            try {
                System.loadLibrary("gio");
                long handle = prepare();
                synchronized (jobsLock) {
                    token = handle;
                    if (stopped) return;
                }
                Context context = getApplicationContext();
                retry = !runRepositoryJob(handle, context, context.getFilesDir().getAbsolutePath(), params.getJobId());
            } catch (RuntimeException | LinkageError err) {
                Log.e("muh-disk", RepositoryJob.this.getClass().getSimpleName() + " failed", err);
            } finally {
                synchronized (jobsLock) {
                    if (token != 0) cancel(token, true);
                    token = 0;
                }
                final boolean reschedule = retry;
                main.post(new Runnable() {
                    @Override public void run() {
                        synchronized (jobsLock) {
                            if (workers.get(params.getJobId()) != Work.this) return;
                            boolean retry = ending(Work.this, reschedule);
                            workers.remove(params.getJobId());
                            jobFinished(params, retry);
                        }
                    }
                });
            }
        }
    }

    private static native long prepare();
    private static native void cancel(long token, boolean release);
}
