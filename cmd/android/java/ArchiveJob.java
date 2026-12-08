package org.gioui;

import android.app.job.JobInfo;
import android.app.job.JobParameters;
import android.app.job.JobScheduler;
import android.app.job.JobService;
import android.content.BroadcastReceiver;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.os.Handler;
import android.os.Looper;
import android.util.Log;
import android.util.SparseArray;

import java.util.concurrent.TimeUnit;

public final class ArchiveJob extends JobService {
    // Install the successor before finishing the current job. Reusing the
    // executing ID here would tell JobScheduler to stop the worker itself.
    private static final int FIRST = 41001;
    private static final int SECOND = 41002;
    private final Handler main = new Handler(Looper.getMainLooper());
    private final SparseArray<Work> workers = new SparseArray<>();

    public static synchronized void schedule(Context context, long due, int finishing) {
        JobScheduler scheduler = context.getSystemService(JobScheduler.class);
        if (due < 0) {
            if (finishing != FIRST) scheduler.cancel(FIRST);
            if (finishing != SECOND) scheduler.cancel(SECOND);
            return;
        }
        int nextID = finishing == FIRST ? SECOND : FIRST;
        int other = nextID == FIRST ? SECOND : FIRST;
        long delay = Math.max(0, TimeUnit.SECONDS.toMillis(due) - System.currentTimeMillis());
        JobInfo job = new JobInfo.Builder(nextID, new ComponentName(context, ArchiveJob.class))
                .setMinimumLatency(delay).setPersisted(true).build();
        // A finishing worker can still appear in getPendingJob. Install a
        // fresh job even when the owner saved the same due time in that gap.
        if (scheduler.schedule(job) != JobScheduler.RESULT_SUCCESS) {
            throw new IllegalStateException("Android could not schedule the archive");
        }
        if (other != finishing) scheduler.cancel(other);
    }

    // Persisted jobs survive reboot. Recheck restored settings if an update
    // left the app with no jobs; the native worker sleeps again until due.
    public static final class PackageUpdated extends BroadcastReceiver {
        @Override public void onReceive(Context context, Intent intent) {
            JobScheduler scheduler = context.getSystemService(JobScheduler.class);
            if (scheduler.getPendingJob(FIRST) == null && scheduler.getPendingJob(SECOND) == null) {
                schedule(context, 0, 0);
            }
        }
    }

    @Override public boolean onStartJob(JobParameters params) {
        Work work = new Work(params);
        workers.put(params.getJobId(), work);
        new Thread(work, "muh-disk-archive").start();
        return true;
    }

    @Override public boolean onStopJob(JobParameters params) {
        Work work = workers.get(params.getJobId());
        if (work != null) {
            workers.remove(params.getJobId());
            work.stop();
        }
        return true;
    }

    private final class Work implements Runnable {
        final JobParameters params;
        private boolean stopped;
        private long token;

        Work(JobParameters params) { this.params = params; }

        synchronized void stop() {
            stopped = true;
            if (token != 0) cancel(token, false);
        }

        @Override public void run() {
            boolean retry = true;
            try {
                // Loading a Go shared library initializes its packages. Only
                // Gio.init starts Go main and creates a window for an Activity.
                System.loadLibrary("gio");
                long handle = prepare();
                synchronized (this) {
                    token = handle;
                    if (stopped) return;
                }
                Context context = getApplicationContext();
                retry = !runDue(handle, context, context.getFilesDir().getAbsolutePath(), params.getJobId());
            } catch (RuntimeException | LinkageError err) {
                Log.e("muh-disk", "Scheduled archive failed", err);
            } finally {
                synchronized (this) {
                    if (token != 0) cancel(token, true);
                    token = 0;
                }
                final boolean reschedule = retry;
                main.post(new Runnable() {
                    @Override public void run() {
                        if (workers.get(params.getJobId()) == Work.this) {
                            workers.remove(params.getJobId());
                            jobFinished(params, reschedule);
                        }
                    }
                });
            }
        }
    }

    private static native long prepare();
    private static native void cancel(long token, boolean release);
    private static native boolean runDue(long token, Context context, String dataDir, int jobID);
}
