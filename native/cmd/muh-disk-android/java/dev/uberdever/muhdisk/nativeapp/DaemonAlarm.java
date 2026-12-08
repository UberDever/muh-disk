package dev.uberdever.muhdisk.nativeapp;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.util.Log;

public final class DaemonAlarm extends BroadcastReceiver {
    static final String WAKE = "dev.uberdever.muhdisk.RECHECK";
    static final String RETRY = "dev.uberdever.muhdisk.RETRY";
    @Override public void onReceive(Context context, Intent intent) {
        if (WAKE.equals(intent.getAction()) || RETRY.equals(intent.getAction())) {
            TransferService.alarmFired(context, intent.getAction());
        } else if (Intent.ACTION_BOOT_COMPLETED.equals(intent.getAction())) {
            try {
                TransferService.startSaved(context);
            } catch (IllegalStateException | SecurityException restricted) {
                // Android can restrict startup. The visible app retries the saved preference.
                Log.w("muh-disk", "Background peer service deferred until app opens", restricted);
            }
        }
    }
}
