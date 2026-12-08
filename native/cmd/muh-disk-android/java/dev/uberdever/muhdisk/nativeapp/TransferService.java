package dev.uberdever.muhdisk.nativeapp;

import android.Manifest;
import android.app.Activity;
import android.app.AlarmManager;
import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.ContextWrapper;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.content.pm.ServiceInfo;
import android.net.ConnectivityManager;
import android.net.LinkAddress;
import android.net.LinkProperties;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.NetworkRequest;
import android.os.Build;
import android.os.Handler;
import android.os.IBinder;
import android.os.Looper;
import android.os.PowerManager;
import android.os.SystemClock;
import android.provider.Settings;
import android.view.View;
import java.net.InetAddress;
import java.util.LinkedHashSet;
import java.util.TimeZone;
import org.gioui.Gio;

/** Keeps enrolled LAN peers reachable and wakes Go to check repository schedules. */
public final class TransferService extends Service {
    private static final String CHANNEL = "sync";
    private static final String STOP = "dev.uberdever.muhdisk.STOP";
    private static final long MINUTE = 60_000L;
    private static final Handler MAIN = new Handler(Looper.getMainLooper());
    private static TransferService running;
    private static boolean starting;
    private static boolean manualTransfer;
    private static long ticket;
    private static int activePasses;
    private static PowerManager.WakeLock transferLock;
    private boolean persistent;
    private boolean stopping;
    private long nextAlarm;
    private final LinkedHashSet<Network> localNetworks = new LinkedHashSet<>();
    private PowerManager.WakeLock wakeLock;
    private ConnectivityManager.NetworkCallback networks;
    private BroadcastReceiver clockChanges;

    private static native void daemonSignal(boolean active, long ticket);

    private static SharedPreferences preferences(Context c) {
        return c.getSharedPreferences("repository-service", MODE_PRIVATE);
    }

    private static boolean enabled(Context c) {
        return preferences(c).getBoolean("enabled", false);
    }

    public static String timeZone() {
        TimeZone zone = TimeZone.getDefault();
        return zone.getID() + "\n" + zone.getOffset(System.currentTimeMillis());
    }

    public static boolean notificationsEnabled(Context c) {
        NotificationManager m = c.getSystemService(NotificationManager.class);
        NotificationChannel channel = m.getNotificationChannel(CHANNEL);
        return m.areNotificationsEnabled() && (channel == null || channel.getImportance() != NotificationManager.IMPORTANCE_NONE);
    }

    public static void offerNotifications(View view) { notificationPermission(view, true); }
    public static void askForNotifications(View view) { notificationPermission(view, false); }

    private static void notificationPermission(View view, boolean firstOffer) {
        Context c = view.getContext();
        while (!(c instanceof Activity) && c instanceof ContextWrapper) {
            c = ((ContextWrapper)c).getBaseContext();
        }
        if (!(c instanceof Activity)) return;
        Activity activity = (Activity)c;
        activity.runOnUiThread(() -> {
            if (activity.isFinishing() || activity.isDestroyed() || (firstOffer && notificationsEnabled(activity))) return;
            SharedPreferences prefs = preferences(activity);
            boolean asked = prefs.getBoolean("notificationsOffered", false);
            boolean needsPermission = Build.VERSION.SDK_INT >= 33 && activity.checkSelfPermission(
                    Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED;
            if (firstOffer && (asked || !needsPermission)) return;
            if (needsPermission && (!asked || activity.shouldShowRequestPermissionRationale(Manifest.permission.POST_NOTIFICATIONS))) {
                prefs.edit().putBoolean("notificationsOffered", true).apply();
                activity.requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, 1);
                return;
            }
            NotificationManager m = activity.getSystemService(NotificationManager.class);
            Intent settings = new Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS).putExtra(Settings.EXTRA_APP_PACKAGE, activity.getPackageName());
            if (m.areNotificationsEnabled() && m.getNotificationChannel(CHANNEL) != null) {
                settings.setAction(Settings.ACTION_CHANNEL_NOTIFICATION_SETTINGS).putExtra(Settings.EXTRA_CHANNEL_ID, CHANNEL);
            }
            activity.startActivity(settings);
        });
    }

    // Called with a visible Activity on first enrollment or reopening. A manual stop persists.
    public static synchronized void openDaemon(Context c) {
        if (!preferences(c).contains("enabled")) setDaemon(c, true);
        else if (enabled(c)) start(c);
    }

    public static synchronized void setDaemon(Context c, boolean enable) {
        if (!preferences(c).edit().putBoolean("enabled", enable).commit()) {
            throw new IllegalStateException("Could not save background service preference");
        }
        if (enable) {
            start(c);
        } else {
            starting = false;
            if (manualTransfer && (running == null || !running.persistent)) daemonSignal(false, ++ticket);
            manualTransfer = false;
            cancelAlarm(c);
            if (running != null) {
                running.stopping = true;
                running.deactivate();
            }
            c.stopService(new Intent(c, TransferService.class));
        }
    }

    static synchronized void startSaved(Context c) {
        if (enabled(c)) start(c);
    }

    private static void start(Context c) {
        if (running != null && running.persistent) {
            MAIN.post(() -> pulseIfRunning());
            return;
        }
        if (starting) return;
        c.startForegroundService(new Intent(c, TransferService.class));
        starting = true;
    }

    public static synchronized void begin(Context c, String label) {
        manualTransfer = true;
        if ((running != null && !running.stopping) || starting) return;
        try {
            Intent intent = new Intent(c, TransferService.class).putExtra("label", label);
            c.startForegroundService(intent);
            starting = true;
        } catch (RuntimeException error) {
            manualTransfer = false;
            throw error;
        }
    }

    public static synchronized void finish() {
        manualTransfer = false;
        if (running != null && !enabled(running)) {
            running.stopping = true;
            running.stopSelf();
        }
    }

    // More than one repo can transfer at once. Release on the last completed
    // pass; a worker sleeping between attempts does not own this lock.
    public static synchronized void transferPass(Context c, boolean begin) {
        if (begin) {
            if (transferLock == null) {
                transferLock = c.getSystemService(PowerManager.class).newWakeLock(
                        PowerManager.PARTIAL_WAKE_LOCK, "muh-disk:transfer");
                transferLock.setReferenceCounted(false);
            }
            transferLock.acquire(10 * MINUTE);
            activePasses++;
        } else if (activePasses > 0 && --activePasses == 0 && transferLock.isHeld()) {
            transferLock.release();
        }
    }

    public static synchronized boolean active() {
        return manualTransfer || starting || (running != null && running.persistent);
    }

    public static synchronized String daemonState(Context c) {
        if (preferences(c).contains("enabled") && !enabled(c)) return "stopped";
        if (running != null && running.persistent) return "running";
        return starting && enabled(c) ? "starting" : "inactive";
    }

    public static String addresses(Context context) {
        ConnectivityManager manager = context.getSystemService(ConnectivityManager.class);
        LinkedHashSet<String> addresses = new LinkedHashSet<>();
        for (Network network : manager.getAllNetworks()) {
            NetworkCapabilities caps = manager.getNetworkCapabilities(network);
            if (caps == null || !(caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)
                    || caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET))) continue;
            LinkProperties props = manager.getLinkProperties(network);
            if (props == null) continue;
            for (LinkAddress link : props.getLinkAddresses()) {
                InetAddress address = link.getAddress();
                if (!address.isLinkLocalAddress() && !address.isLoopbackAddress() && !address.isAnyLocalAddress()) {
                    addresses.add(address.getHostAddress());
                }
            }
        }
        return String.join("\n", addresses);
    }

    private void foreground(String label) {
        NotificationManager notifications = getSystemService(NotificationManager.class);
        notifications.createNotificationChannel(new NotificationChannel(CHANNEL, "Repository peer service", NotificationManager.IMPORTANCE_LOW));
        Intent launch = getPackageManager().getLaunchIntentForPackage(getPackageName());
        PendingIntent open = PendingIntent.getActivity(this, 0, launch, PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT);
        Intent stopIntent = new Intent(this, TransferService.class).setAction(STOP);
        PendingIntent stop = PendingIntent.getService(this, 1, stopIntent, PendingIntent.FLAG_IMMUTABLE);
        Notification.Builder builder = new Notification.Builder(this, CHANNEL)
                .setSmallIcon(android.R.drawable.stat_sys_upload_done)
                .setContentTitle("muh-disk")
                .setContentText(label)
                .setContentIntent(open)
                .addAction(new Notification.Action.Builder(null, "Stop", stop).build())
                .setOngoing(true)
                .setOnlyAlertOnce(true);
        if (Build.VERSION.SDK_INT >= 31) builder.setForegroundServiceBehavior(Notification.FOREGROUND_SERVICE_IMMEDIATE);
        Notification notification = builder.build();
        startForeground(1, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE);
    }

    @Override public int onStartCommand(Intent intent, int flags, int startId) {
        synchronized (TransferService.class) {
            starting = false;
            running = this;
            stopping = false;
            boolean saved = enabled(this);
            String label = intent == null ? null : intent.getStringExtra("label");
            foreground(saved ? "LAN peer service is running" : (label != null ? label : "Repository transfer"));
            if (intent != null && STOP.equals(intent.getAction())) {
                setDaemon(this, false);
                return START_NOT_STICKY;
            }
            if (saved) {
                // A sticky restart or boot can precede the creation of any Activity.
                Gio.init(getApplicationContext());
                if (!persistent) activate();
                else pulseIfRunning();
                return START_STICKY;
            }
            if (!manualTransfer) stopSelf(startId);
            return START_NOT_STICKY;
        }
    }

    private void activate() {
        persistent = true;
        wakeLock = getSystemService(PowerManager.class).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "muh-disk:scheduled-peers");
        wakeLock.setReferenceCounted(false);
        networks = new ConnectivityManager.NetworkCallback() {
            @Override public void onAvailable(Network n) {
                synchronized (TransferService.class) {
                    if (persistent && localNetworks.add(n)) pulseIfRunning();
                }
            }
            @Override public void onLost(Network n) {
                synchronized (TransferService.class) {
                    if (persistent && localNetworks.remove(n) && localNetworks.isEmpty()) {
                        setScheduleAlarm(0);
                    }
                }
            }
        };
        NetworkRequest request = new NetworkRequest.Builder()
                .addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
                .addTransportType(NetworkCapabilities.TRANSPORT_ETHERNET).build();
        getSystemService(ConnectivityManager.class).registerNetworkCallback(request, networks, MAIN);
        clockChanges = new BroadcastReceiver() {
            @Override public void onReceive(Context c, Intent i) { pulseIfRunning(); }
        };
        IntentFilter filter = new IntentFilter(Intent.ACTION_TIME_CHANGED);
        filter.addAction(Intent.ACTION_TIMEZONE_CHANGED);
        registerReceiver(clockChanges, filter);
        pulseIfRunning();
    }

    // Handler time stops during deep sleep. Only the user's daily schedule
    // uses a wakeup alarm; retries and retention can wait until the CPU runs.
    private final Runnable retryWork = TransferService::pulseIfRunning;

    public static synchronized void pulseIfRunning() {
        if (running == null || !running.persistent) return;
        // A service alone does not keep the CPU awake after delivery of an alarm.
        running.wakeLock.acquire(10 * MINUTE);
        daemonSignal(true, ++ticket);
    }

    public static synchronized void finishPulse(long completed) {
        if (completed == ticket && running != null && running.wakeLock != null && running.wakeLock.isHeld()) {
            running.wakeLock.release();
        }
    }

    private static PendingIntent alarm(Context c, String action) {
        return PendingIntent.getBroadcast(c, 2, new Intent(c, DaemonAlarm.class).setAction(action), PendingIntent.FLAG_IMMUTABLE);
    }

    public static synchronized void setTimers(long epochMillis, long retryMillis) {
        if (running == null || !running.persistent) return;
        AlarmManager alarms = running.getSystemService(AlarmManager.class);
        PendingIntent retry = alarm(running, DaemonAlarm.RETRY);
        MAIN.removeCallbacks(running.retryWork);
        if (retryMillis > MINUTE) {
            // Include time asleep in TTL and long retry deadlines. Delivery
            // waits until Android is awake and can batch it with other work.
            alarms.set(AlarmManager.ELAPSED_REALTIME, SystemClock.elapsedRealtime() + retryMillis, retry);
        } else {
            alarms.cancel(retry);
            if (retryMillis > 0) MAIN.postDelayed(running.retryWork, retryMillis);
        }
        running.setScheduleAlarm(running.localNetworks.isEmpty() ? 0 : epochMillis);
    }

    private void setScheduleAlarm(long epochMillis) {
        if (nextAlarm == epochMillis) return;
        AlarmManager alarms = getSystemService(AlarmManager.class);
        PendingIntent wake = alarm(this, DaemonAlarm.WAKE);
        if (epochMillis == 0) alarms.cancel(wake);
        else alarms.setAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, epochMillis, wake);
        nextAlarm = epochMillis;
    }

    private static void cancelAlarm(Context c) {
        AlarmManager alarms = c.getSystemService(AlarmManager.class);
        alarms.cancel(alarm(c, DaemonAlarm.WAKE));
        alarms.cancel(alarm(c, DaemonAlarm.RETRY));
    }

    static synchronized void alarmFired(Context c, String action) {
        if (running != null && running.persistent && enabled(c)) {
            if (DaemonAlarm.WAKE.equals(action)) running.nextAlarm = 0;
            pulseIfRunning();
        }
    }

    private void deactivate() {
        if (!persistent) return;
        persistent = false;
        MAIN.removeCallbacks(retryWork);
        localNetworks.clear();
        cancelAlarm(this);
        nextAlarm = 0;
        getSystemService(ConnectivityManager.class).unregisterNetworkCallback(networks);
        unregisterReceiver(clockChanges);
        if (wakeLock.isHeld()) wakeLock.release();
        daemonSignal(false, ++ticket);
    }

    @Override public void onDestroy() {
        synchronized (TransferService.class) {
            if (running == this) {
                if (manualTransfer && !persistent) daemonSignal(false, ++ticket);
                deactivate();
                running = null;
                if (!starting) manualTransfer = false;
            }
        }
        super.onDestroy();
    }
    @Override public IBinder onBind(Intent intent) { return null; }
}
