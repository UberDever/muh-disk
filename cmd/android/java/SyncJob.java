package org.gioui;

import android.app.job.JobInfo;
import android.app.job.JobScheduler;
import android.content.BroadcastReceiver;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.os.PersistableBundle;
import android.util.Log;
import android.util.SparseBooleanArray;

import java.util.concurrent.TimeUnit;

public final class SyncJob extends RepositoryJob {
    private static final int FIRST = 41003;
    private static final int SECOND = 41004;
    private static final String DUE = "utcSeconds";
    // JobScheduler may still return a finished ID until the system receives
    // jobFinished. It cannot satisfy a new request for the same timestamp.
    private static final SparseBooleanArray finished = new SparseBooleanArray();
    private static Long deferred;
    private static boolean clockChanged;

    public static void schedule(Context context, long due, int finishing, long token, boolean resetClock) {
        synchronized (jobsLock) {
            Work work = workers.get(finishing);
            if (finishing != 0 && (work == null || work.token != token || work.stopped)) return;
            clockChanged |= resetClock;
            // The coordinator reads the current settings when it hands off.
            // Keeping the request also covers a platform stop before that point.
            if (finishing == 0 && (working(FIRST) || working(SECOND))) {
                deferred = due;
                return;
            }
            register(context, due);
            if (work != null) work.handedOff = true;
        }
    }

    private static boolean working(int id) {
        Work work = workers.get(id);
        return work != null && !work.handedOff;
    }

    // Under jobsLock. Keep at most one waiting job, distinct from executing
    // jobs. A successor can start before its predecessor's finish callback.
    private static void register(Context context, long due) {
        deferred = due;
        JobScheduler scheduler = context.getSystemService(JobScheduler.class);
        int target = 0;
        JobInfo matching = null;
        for (int id : new int[]{FIRST, SECOND}) {
            if (workers.get(id) != null) continue;
            JobInfo pending = scheduler.getPendingJob(id);
            if (pending == null) finished.delete(id);
            if (due < 0) {
                if (pending != null && !finished.get(id)) scheduler.cancel(id);
                continue;
            }
            if (target == 0 || finished.get(target)) target = id;
            if (pending != null && !finished.get(id) && pending.getExtras().getLong(DUE, -1) == due) {
                matching = pending;
            }
        }
        if (due >= 0) {
            if (target == 0) return; // Both IDs are finishing. ending() retries.
            if (matching != null) target = matching.getId();
            if (matching == null || clockChanged) {
                PersistableBundle extras = new PersistableBundle();
                extras.putLong(DUE, due);
                long delay = Math.max(0, TimeUnit.SECONDS.toMillis(due) - System.currentTimeMillis());
                // JobScheduler tests the UID's default network. A VPN can
                // hide usable Wi-Fi from that test. At the requested UTC
                // time let the worker check the physical route itself.
                JobInfo job = new JobInfo.Builder(target, new ComponentName(context, SyncJob.class))
                        .setRequiredNetwork(PeerWifi.physicalNetwork())
                        .setMinimumLatency(delay).setOverrideDeadline(delay)
                        .setExtras(extras).setPersisted(true).build();
                if (scheduler.schedule(job) != JobScheduler.RESULT_SUCCESS) {
                    throw new IllegalStateException("Android could not schedule the sync window");
                }
                finished.delete(target);
            }
            int other = target == FIRST ? SECOND : FIRST;
            if (workers.get(other) == null && !finished.get(other) && scheduler.getPendingJob(other) != null) {
                scheduler.cancel(other);
            }
        }
        deferred = null;
        clockChanged = false;
    }

    @Override boolean ending(Work work, boolean retry) {
        int id = work.params.getJobId();
        try {
            if (deferred != null && !working(id == FIRST ? SECOND : FIRST)) {
                register(getApplicationContext(), deferred);
                if (deferred == null) work.handedOff = true;
            }
        } catch (RuntimeException err) {
            Log.e("muh-disk", "Could not hand off the sync window", err);
            return true;
        }
        if (work.handedOff) finished.put(id, true);
        // A successor that found the previous Go coordinator still exiting
        // may return before it has installed a job of its own.
        return !work.handedOff && (retry || !working(id == FIRST ? SECOND : FIRST));
    }

    @Override boolean runRepositoryJob(long token, Context context, String dataDir, int jobID) {
        boolean observing = false;
        try {
            try {
                PeerWifi.acquire(context);
                observing = true;
            } catch (RuntimeException err) {
                Log.w("muh-disk", "Could not observe Wi-Fi for the sync window", err);
            }
            return runDue(token, context, dataDir, jobID, observing);
        } finally {
            if (observing) PeerWifi.release();
        }
    }

    // A broadcast has a short startup budget. Let JobScheduler read saved
    // UTC settings and restore the next window in a worker, even on a cold
    // process. The receiver never loads Go or touches repository storage.
    public static final class Restore extends BroadcastReceiver {
        @Override public void onReceive(Context context, Intent intent) {
            boolean clock = Intent.ACTION_TIME_CHANGED.equals(intent.getAction());
            schedule(context, 0, 0, 0, clock);
        }
    }

    private static native boolean runDue(long token, Context context, String dataDir, int jobID, boolean observing);
}
