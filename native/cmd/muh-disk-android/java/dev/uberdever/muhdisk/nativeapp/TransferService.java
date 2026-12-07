package dev.uberdever.muhdisk.nativeapp;

import android.Manifest;
import android.app.Activity;
import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.content.pm.ServiceInfo;
import android.net.ConnectivityManager;
import android.net.LinkAddress;
import android.net.LinkProperties;
import android.net.Network;
import android.net.NetworkCapabilities;
import java.net.InetAddress;
import java.util.LinkedHashSet;
import android.os.Build;
import android.os.Handler;
import android.os.IBinder;
import android.os.Looper;
import android.view.View;

/** Android lifecycle bridge for the Go worker in the same process. */
public final class TransferService extends Service {
    private static final String CHANNEL = "sync";
    private static final Handler MAIN = new Handler(Looper.getMainLooper());
    private static TransferService running;
    private static int generation;
    private static volatile boolean requested;

    public static void askForNotifications(View view) {
        if (Build.VERSION.SDK_INT < 33 || !(view.getContext() instanceof Activity)) return;
        Activity activity = (Activity) view.getContext();
        if (activity.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            activity.runOnUiThread(() -> activity.requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, 1));
        }
    }

    public static synchronized void begin(Context context, String label) {
        int token = ++generation;
        requested = true;
        Intent intent = new Intent(context, TransferService.class);
        intent.putExtra("generation", token);
        intent.putExtra("label", label);
        try {
            context.startForegroundService(intent);
        } catch (RuntimeException error) {
            requested = false;
            throw error;
        }
    }

    public static synchronized void finish() {
        requested = false;
        int token = generation;
        MAIN.post(() -> {
            synchronized (TransferService.class) {
                if (running != null && token == generation && !requested) running.stopSelf();
            }
        });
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

    public static boolean active() {
        return requested;
    }

    @Override public int onStartCommand(Intent intent, int flags, int startId) {
        NotificationManager notifications = getSystemService(NotificationManager.class);
        notifications.createNotificationChannel(new NotificationChannel(CHANNEL, "Repository transfers", NotificationManager.IMPORTANCE_LOW));
        Intent launch = getPackageManager().getLaunchIntentForPackage(getPackageName());
        PendingIntent open = PendingIntent.getActivity(this, 0, launch, PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT);
        String label = intent == null ? "" : intent.getStringExtra("label");
        Notification notification = new Notification.Builder(this, CHANNEL)
                .setSmallIcon(android.R.drawable.stat_sys_download)
                .setContentTitle("muh-disk")
                .setContentText(label)
                .setContentIntent(open)
                .setOngoing(true)
                .setOnlyAlertOnce(true)
                .build();
        startForeground(1, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC);
        synchronized (TransferService.class) {
            running = this;
            if (!requested) stopSelf(startId);
        }
        // Go persists the queue in the repository. A later foreground session
        // reopens it after process death or the user's explicit Stop.
        return START_NOT_STICKY;
    }

    @Override public void onTimeout(int startId, int type) {
        requested = false;
        stopSelf(startId);
    }

    @Override public void onDestroy() {
        synchronized (TransferService.class) {
            if (running == this) running = null;
        }
        super.onDestroy();
    }
    @Override public IBinder onBind(Intent intent) { return null; }
}
