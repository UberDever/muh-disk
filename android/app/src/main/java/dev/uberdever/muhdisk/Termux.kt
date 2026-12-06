package dev.uberdever.muhdisk

import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.net.Uri
import java.util.UUID

internal const val permission = "com.termux.permission.RUN_COMMAND"
private const val prefix = "com.termux.RUN_COMMAND_"
internal fun Context.bridgeState() = getSharedPreferences("termux", Context.MODE_PRIVATE)

internal fun Context.execute(args: List<String>, purpose: String, repo: String = "") {
    val id = UUID.randomUUID().toString()
    val callback = Intent(this, CommandResult::class.java).apply {
        data = Uri.parse("muhdisk://command/$id")
        putExtra("purpose", purpose)
        putExtra("repo", repo)
    }
    val pending = PendingIntent.getBroadcast(this, 0, callback,
        PendingIntent.FLAG_ONE_SHOT or PendingIntent.FLAG_MUTABLE)
    val command = Intent("com.termux.RUN_COMMAND").apply {
        component = ComponentName("com.termux", "com.termux.app.RunCommandService")
        putExtra(prefix + "PATH", "/data/data/com.termux/files/usr/bin/muh-disk")
        putExtra(prefix + "ARGUMENTS", args.toTypedArray())
        putExtra(prefix + "BACKGROUND", true)
        putExtra(prefix + "PENDING_INTENT", pending)
    }
    val prefs = bridgeState()
    prefs.edit().putString("latest:$purpose", id).apply()
    try {
        check(startService(command) != null) { "Install Termux with RUN_COMMAND support." }
        prefs.edit().putString("message", if (purpose == "daemon")
            "Worker requested. Termux reports its result when the worker exits."
            else "Waiting for Termux. If no result arrives, check allow-external-apps and the Termux notification.").apply()
    } catch (e: Exception) {
        pending.cancel()
        prefs.edit().putString("message", e.message ?: "Could not start Termux.").apply()
    }
}

class CommandResult : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val prefs = context.bridgeState()
        val purpose = intent.getStringExtra("purpose") ?: return
        if (prefs.getString("latest:$purpose", "") != intent.data?.lastPathSegment) return
        val bundle = intent.getBundleExtra("result")
        val code = bundle?.getInt("exitCode", -1) ?: -1
        val out = bundle?.getString("stdout").orEmpty()
        val diagnostic = listOf(out, bundle?.getString("stderr"), bundle?.getString("errmsg"))
            .filterNot { it.isNullOrBlank() }.joinToString("\n").trimEnd()
        val ok = code == 0 && (bundle?.getInt("err", 0) ?: 0) == 0
        val edit = prefs.edit()
        if (ok && (purpose == "repos" || purpose == "changes")) {
            edit.putString(purpose, out)
            edit.putString("$purpose:repo", intent.getStringExtra("repo"))
        }
        edit.putString("message", when {
            !ok -> "Termux command failed (exit $code).\n$diagnostic"
            purpose == "repos" -> "Repository list refreshed."
            purpose == "changes" -> "Confirmation list refreshed."
            else -> diagnostic.ifEmpty { "Termux command completed." }
        }).apply()
    }
}
