package org.gioui;

import android.app.AlarmManager;
import android.app.PendingIntent;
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
    static final int FOREGROUND = -1;
    static final String DUE = "utcSeconds";
    // JobScheduler may still return a finished ID until the system receives
    // jobFinished. It cannot satisfy a new request for the same timestamp.
    private static final SparseBooleanArray finished = new SparseBooleanArray();
    private static Long deferred;
    private static boolean clockChanged;

    public static void schedule(Context context, long due, int finishing, long token, boolean resetClock) {
        synchronized (jobsLock) {
            Work work = workers.get(finishing);
            if (finishing > 0 && (work == null || work.token != token || work.stopped)) return;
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

    // Read before registration can replace an overdue job and erase its history.
    public static String pending(Context context) {
        JobScheduler scheduler = context.getSystemService(JobScheduler.class);
        StringBuilder text = new StringBuilder();
        for (int id : new int[]{FIRST, SECOND}) {
            JobInfo job = scheduler.getPendingJob(id);
            if (job == null) continue;
            if (text.length() > 0) text.append(", ");
            long due = job.getExtras().getLong(DUE, 0);
            text.append(id).append(" due ").append(due == 0 ? "on restore" : java.time.Instant.ofEpochSecond(due));
            if (android.os.Build.VERSION.SDK_INT >= 34) {
                text.append(" · Android reason ").append(scheduler.getPendingJobReason(id));
            }
            if (android.os.Build.VERSION.SDK_INT >= 36) {
                for (android.app.job.PendingJobReasonsInfo entry : scheduler.getPendingJobReasonsHistory(id)) {
                    text.append(" · ").append(java.time.Instant.ofEpochMilli(entry.getTimestampMillis()))
                            .append(" reasons ").append(java.util.Arrays.toString(entry.getPendingJobReasons()));
                }
            }
        }
        return text.length() == 0 ? "no registered job" : text.toString();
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
        AlarmManager alarms = context.getSystemService(AlarmManager.class);
        long now = System.currentTimeMillis();
        boolean exact = due > now / 1000 &&
                (android.os.Build.VERSION.SDK_INT < 31 || alarms.canScheduleExactAlarms());
        if (due >= 0) {
            if (target == 0) return; // Both IDs are finishing. ending() retries.
            if (matching != null) target = matching.getId();
            if (matching == null || clockChanged) {
                PersistableBundle extras = new PersistableBundle();
                extras.putLong(DUE, due);
                // Give the alarm a head start. Its service normally replaces this
                // backup with the next slot before any peer requests start.
                long delay = Math.max(0, TimeUnit.SECONDS.toMillis(due) - now);
                if (exact) delay += 30_000;
                // Request access to physical Wi-Fi for the scheduled worker.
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
        Intent intent = new Intent(context, Restore.class).setAction("org.gioui.SYNC_WINDOW");
        PendingIntent signal = PendingIntent.getBroadcast(context, 0, intent.putExtra(DUE, due),
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);
        if (exact) {
            try {
                alarms.setExactAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, TimeUnit.SECONDS.toMillis(due), signal);
            } catch (SecurityException denied) {
                Log.w("muh-disk", "Exact wake unavailable", denied);
            }
        } else {
            alarms.cancel(signal);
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
        long due;
        synchronized (jobsLock) {
            Work work = workers.get(jobID);
            if (work == null || work.token != token) return false;
            due = work.params.getExtras().getLong(DUE, 0);
        }
        return runWindow(token, context, dataDir, jobID, due);
    }

    static boolean runWindow(long token, Context context, String dataDir, int jobID, long due) {
        android.net.ConnectivityManager manager = context.getSystemService(android.net.ConnectivityManager.class);
        android.net.ConnectivityManager.NetworkCallback request = null;
        boolean observing = false;
        try {
            try {
                PeerWifi.acquire(context);
                observing = true;
            } catch (RuntimeException err) {
                Log.w("muh-disk", "Could not observe Wi-Fi for the sync window", err);
            }
            if (due > 0) {
                try {
                    android.net.ConnectivityManager.NetworkCallback callback = new android.net.ConnectivityManager.NetworkCallback();
                    manager.requestNetwork(PeerWifi.physicalNetwork(), callback);
                    request = callback;
                } catch (RuntimeException denied) {
                    Log.w("muh-disk", "Scheduled Wi-Fi request unavailable", denied);
                }
            }
            String diagnostics;
            try { diagnostics = DeviceAccess.report(context); }
            catch (Exception err) { diagnostics = "Unavailable: " + err; }
            return runDue(token, context, dataDir, jobID, due, diagnostics);
        } finally {
            try { if (request != null) manager.unregisterNetworkCallback(request); }
            finally { if (observing) PeerWifi.release(); }
        }
    }

    // A broadcast has a short startup budget. Let JobScheduler read saved
    // UTC settings and restore the next window in a worker, even on a cold
    // process. The receiver never loads Go or touches repository storage.
    public static final class Restore extends BroadcastReceiver {
        @Override public void onReceive(Context context, Intent intent) {
            if ("org.gioui.SYNC_WINDOW".equals(intent.getAction())) {
                long due = intent.getLongExtra(DUE, -1);
                // An exact user-requested alarm may start a data-sync service.
                // Keep the persisted job in place until Go arms the successor.
                if (due <= 0 || due > System.currentTimeMillis() / 1000) return;
                try {
                    context.startForegroundService(new Intent(context, SyncService.class).putExtra(DUE, due));
                } catch (RuntimeException denied) {
                    SyncService.record(context, "Foreground start denied · " + denied);
                    Log.w("muh-disk", "Using the scheduled backup", denied);
                }
                return;
            }
            boolean clock = Intent.ACTION_TIME_CHANGED.equals(intent.getAction());
            schedule(context, 0, 0, 0, clock);
        }
    }

    private static native boolean runDue(long token, Context context, String dataDir, int jobID, long due, String diagnostics);
}
