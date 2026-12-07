package dev.uberdever.muhdisk

import android.app.Activity
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.net.Uri
import java.util.UUID

internal const val helperVersion = "0.2.10"
internal const val permission = "com.termux.permission.RUN_COMMAND"
private const val prefix = "com.termux.RUN_COMMAND_"
internal fun Context.bridgeState() = getSharedPreferences("termux", Context.MODE_PRIVATE)

internal fun Context.execute(args: List<String>, purpose: String, repo: String = "", input: String? = null,
    executable: String = "muh-disk", quiet: Boolean = false): String? {
    val id = UUID.randomUUID().toString()
    val callback = Intent(this, CommandResult::class.java).apply {
        data = Uri.parse("muhdisk://command/$id")
        putExtra("purpose", purpose)
        putExtra("quiet", quiet)
        putExtra("repo", repo)
    }
    val pending = PendingIntent.getBroadcast(this, 0, callback,
        PendingIntent.FLAG_ONE_SHOT or PendingIntent.FLAG_MUTABLE)
    val command = Intent("com.termux.RUN_COMMAND").apply {
        component = ComponentName("com.termux", "com.termux.app.RunCommandService")
        putExtra(prefix + "PATH", "/data/data/com.termux/files/usr/bin/$executable")
        putExtra(prefix + "ARGUMENTS", (if (executable == "muh-disk") listOf("android-ui") + args else args).toTypedArray())
        putExtra(prefix + "BACKGROUND", true)
        if (input != null) putExtra(prefix + "STDIN", input)
        putExtra(prefix + "PENDING_INTENT", pending)
    }
    val prefs = bridgeState()
    prefs.edit().putString("latest:$purpose", id).apply()
    return try {
        check(startService(command) != null) { "Install Termux with RUN_COMMAND support." }
        if (!quiet) prefs.edit().putString("message:repo", repo).putString("message", if (purpose == "daemon")
            "Worker requested. Termux reports its result when the worker exits."
            else if (purpose == "pair") "Connecting over SSH…"
            else "Waiting for Termux. If no result arrives, check allow-external-apps and the Termux notification.").apply()
        id
    } catch (e: Exception) {
        pending.cancel()
        prefs.edit().putString("message:repo", repo).putString("message", e.message ?: "Could not start Termux.").apply()
        null
    }
}

class CommandResult : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val prefs = context.bridgeState()
        val purpose = intent.getStringExtra("purpose") ?: return
        val id = intent.data?.lastPathSegment ?: return
        if (prefs.getString("latest:$purpose", "") != id) return
        val bundle = intent.getBundleExtra("result")
        val code = bundle?.getInt("exitCode", -1) ?: -1
        val out = bundle?.getString("stdout").orEmpty()
        val stderr = bundle?.getString("stderr").orEmpty()
        val diagnostic = listOf(out, stderr, bundle?.getString("errmsg"))
            .filterNot { it.isNullOrBlank() }.joinToString("\n").trimEnd()
        val bridgeCode = bundle?.getInt("err", Activity.RESULT_CANCELED)
        val ok = commandSucceeded(code, bridgeCode)
        val machine = purpose in setOf("repos", "peers", "changes")
        val truncated = truncatedOutput(bundle?.getString("stdout_original_length"), out) ||
            truncatedOutput(bundle?.getString("stderr_original_length"), stderr)
        val invalid = ok && machine && !truncated && runCatching { records(out, purpose) }.isFailure
        val edit = prefs.edit()
        if (purpose in setOf("create", "delete", "peer", "pair", "install")) {
            edit.putString("$purpose:finished", id).putBoolean("$purpose:success", ok)
        }
        if (ok && purpose == "install") edit.putString("helperVersion", helperVersion)
        if (ok && (purpose == "peer" || purpose == "pair")) edit.putString("peers:mutation", id)
        if (ok && purpose in setOf("create", "update", "delete")) {
            edit.putString("repos:mutation", id)
        }
        if (ok && machine && !truncated && !invalid) {
            edit.putString(purpose, out)
            edit.putString("$purpose:result", id)
            edit.putString("$purpose:repo", intent.getStringExtra("repo"))
        }
        if (intent.getBooleanExtra("quiet", false) && ok && !invalid && !truncated) {
            edit.apply()
            return
        }
        edit.putString("message:repo", intent.getStringExtra("repo")).putString("message", when {
            purpose == "pair" -> if (ok) "Peer paired." else stderr.trim().takeLast(1400).ifEmpty {
                bundle?.getString("errmsg") ?: "Pairing failed. Check SSH access and the installed helper."
            }
            ok && purpose == "sync" && diagnostic.isEmpty() -> "Sync finished."
            ok && purpose == "install" -> "Termux tools installed."
            !ok -> "Termux command failed (exit $code, bridge $bridgeCode).\n$diagnostic"
            machine && truncated -> "Termux truncated the list. Review the full output in Termux."
            invalid -> "Termux returned an invalid list. Check the installed muh-disk CLI version."
            purpose == "peers" -> "Peer list refreshed."
            purpose == "jobs" && diagnostic.isEmpty() -> "No delivery jobs."
            purpose == "repos" -> "Repository list refreshed."
            purpose == "changes" -> "Confirmation list refreshed."
            else -> diagnostic.ifEmpty { "Termux command completed." }
        }).apply()
    }
}
