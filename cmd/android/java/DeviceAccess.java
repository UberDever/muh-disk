package org.gioui;

import android.app.ActivityManager;
import android.app.ApplicationExitInfo;
import android.app.usage.UsageStatsManager;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.Uri;
import android.os.Build;
import android.os.Environment;
import android.os.PowerManager;
import android.provider.Settings;
import org.json.JSONObject;

public final class DeviceAccess {
    public static String report(Context ctx) throws Exception {
        JSONObject out = new JSONObject();
        out.put("Android", Build.VERSION.RELEASE + " (API " + Build.VERSION.SDK_INT + ")");
        out.put("Shared storage", Environment.isExternalStorageManager() ? "All files" : "Scoped");
        out.put("Network permission", ctx.checkSelfPermission(android.Manifest.permission.INTERNET)
                == PackageManager.PERMISSION_GRANTED ? "Granted" : "Denied");
        out.put("Battery optimization", ctx.getSystemService(PowerManager.class)
                .isIgnoringBatteryOptimizations(ctx.getPackageName()) ? "Exempt" : "Active");
        out.put("Exact alarms", Build.VERSION.SDK_INT < 31 || ctx.getSystemService(android.app.AlarmManager.class).canScheduleExactAlarms());
        out.put("Background restricted", ctx.getSystemService(ActivityManager.class).isBackgroundRestricted());
        out.put("Install updates", ctx.getPackageManager().canRequestPackageInstalls());
        out.put("Standby bucket", ctx.getSystemService(UsageStatsManager.class).getAppStandbyBucket());
        ConnectivityManager manager = ctx.getSystemService(ConnectivityManager.class);
        boolean wifi = false;
        for (Network network : manager.getAllNetworks()) {
            NetworkCapabilities caps = manager.getNetworkCapabilities(network);
            if (caps != null && caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)
                    && caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)) wifi = true;
        }
        out.put("Physical Wi-Fi visible", wifi);
        try {
            out.put("Next sync job", SyncJob.pending(ctx));
        } catch (RuntimeException err) {
            out.put("Next sync job", "Unavailable: " + err);
        }
        try {
            java.util.List<ApplicationExitInfo> exits = ctx.getSystemService(ActivityManager.class)
                    .getHistoricalProcessExitReasons(ctx.getPackageName(), 0, 1);
            if (exits.isEmpty()) out.put("Last Android process exit", "Unavailable");
            else {
                ApplicationExitInfo exit = exits.get(0);
                out.put("Last Android process exit", java.time.Instant.ofEpochMilli(exit.getTimestamp())
                        + " reason " + exit.getReason() + " status " + exit.getStatus());
            }
        } catch (RuntimeException err) {
            out.put("Last Android process exit", "Unavailable: " + err);
        }
        out.put("Last alarm sync", ctx.getSharedPreferences("job-diagnostics",0)
                .getString("alarm","Unavailable"));
        out.put("Last Android job stop", ctx.getSharedPreferences("job-diagnostics",0)
                .getString("stop","Unavailable"));
        return out.toString();
    }

    public static void settings(Context ctx, String access) {
        String action = Settings.ACTION_APPLICATION_DETAILS_SETTINGS;
        Uri uri = Uri.fromParts("package", ctx.getPackageName(), null);
        if ("storage".equals(access)) action = Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION;
        if ("alarms".equals(access) && Build.VERSION.SDK_INT >= 31) action = Settings.ACTION_REQUEST_SCHEDULE_EXACT_ALARM;
        if ("updates".equals(access)) action = Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES;
        if ("battery".equals(access)) {
            action = Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS;
            uri = null;
        }
        try {
            ctx.startActivity(new Intent(action, uri).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK));
        } catch (android.content.ActivityNotFoundException err) {
            ctx.startActivity(new Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
                    Uri.fromParts("package", ctx.getPackageName(), null)).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK));
        }
    }
}
