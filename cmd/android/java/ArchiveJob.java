package org.gioui;

import android.app.job.JobInfo;
import android.app.job.JobScheduler;
import android.content.BroadcastReceiver;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;

import java.util.concurrent.TimeUnit;

public final class ArchiveJob extends RepositoryJob {
    // Install the successor before finishing the current job. Reusing the
    // executing ID here would tell JobScheduler to stop the worker itself.
    private static final int FIRST = 41001;
    private static final int SECOND = 41002;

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

    @Override boolean runRepositoryJob(long token, Context context, String dataDir, int jobID) {
        return runDue(token, context, dataDir, jobID);
    }

    private static native boolean runDue(long token, Context context, String dataDir, int jobID);
}
