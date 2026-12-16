package org.gioui;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.pm.ServiceInfo;
import android.os.IBinder;
import android.os.PowerManager;
import android.util.Log;

import java.time.Instant;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;

// An exact alarm starts this service only for a configured UTC window.
// The worker uses the same Go catalog and Wi-Fi callbacks as the fallback job.
public final class SyncService extends Service {
    private static final String CHANNEL = "scheduled-sync";
    private final ExecutorService worker = Executors.newSingleThreadExecutor();
    private PowerManager.WakeLock wake;
    private long token;
    private boolean stopped;

    static void record(Context context, String message) {
        context.getSharedPreferences("job-diagnostics", 0).edit()
                .putString("alarm", Instant.now() + " " + message).apply();
    }

    @Override public IBinder onBind(Intent intent) { return null; }

    @Override public int onStartCommand(Intent intent, int flags, int startId) {
        long due = intent == null ? -1 : intent.getLongExtra(SyncJob.DUE, -1);
        try {
            NotificationManager notifications = getSystemService(NotificationManager.class);
            notifications.createNotificationChannel(new NotificationChannel(
                    CHANNEL, "Scheduled sync", NotificationManager.IMPORTANCE_LOW));
            Notification notification = new Notification.Builder(this, CHANNEL)
                    .setSmallIcon(android.R.drawable.stat_notify_sync)
                    .setContentTitle("muh disk")
                    .setContentText("Scheduled sync on Wi-Fi")
                    .setOngoing(true).setOnlyAlertOnce(true).build();
            startForeground(41005, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC);
            if (wake == null) {
                wake = getSystemService(PowerManager.class).newWakeLock(
                        PowerManager.PARTIAL_WAKE_LOCK, "muh-disk:scheduled-sync");
                wake.setReferenceCounted(false);
            }
            // Safety ceiling matches Android 15's dataSync foreground budget.
            wake.acquire(TimeUnit.HOURS.toMillis(6));
            worker.execute(new Runnable() {
                @Override public void run() { runWindow(due, startId); }
            });
        } catch (RuntimeException err) {
            record(this, "Foreground setup failed · " + err);
            Log.w("muh-disk", "Using the scheduled backup", err);
            stopSelf(startId);
        }
        return START_NOT_STICKY;
    }

    private void runWindow(long due, int startId) {
        try {
            if (due <= 0) return;
            System.loadLibrary("gio");
            long handle = RepositoryJob.prepare();
            synchronized (this) {
                token = handle;
                if (stopped) return;
            }
            record(this, "Started · due " + Instant.ofEpochSecond(due));
            boolean ok = SyncJob.runWindow(handle, getApplicationContext(),
                    getFilesDir().getAbsolutePath(), SyncJob.FOREGROUND, due);
            synchronized (this) {
                if (!stopped) record(this, (ok ? "Finished" : "Interrupted") + " · due " + Instant.ofEpochSecond(due));
            }
        } catch (RuntimeException | LinkageError err) {
            record(this, "Worker failed · " + err);
            Log.e("muh-disk", "Scheduled sync failed", err);
        } finally {
            synchronized (this) {
                if (token != 0) RepositoryJob.cancel(token, true);
                token = 0;
            }
            stopSelf(startId);
        }
    }

    @Override public void onTimeout(int startId, int type) {
        record(this, "Android foreground service timeout");
        stopSelf();
    }

    @Override public synchronized void onDestroy() {
        stopped = true;
        if (token != 0) RepositoryJob.cancel(token, false);
        worker.shutdownNow();
        if (wake != null && wake.isHeld()) wake.release();
        stopForeground(STOP_FOREGROUND_REMOVE);
        super.onDestroy();
    }
}
