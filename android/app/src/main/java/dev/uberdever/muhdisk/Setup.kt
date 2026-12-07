package dev.uberdever.muhdisk

import android.content.Context
import android.content.Intent
import android.net.Uri
import android.provider.DocumentsContract
import java.util.Properties
import android.os.Build
import mobile.HelperDownload
import mobile.Mobile

internal fun Context.helperDownload(): HelperDownload {
    val arch = Build.SUPPORTED_ABIS.firstNotNullOfOrNull {
        when (it) { "arm64-v8a" -> "arm64"; "x86_64" -> it; else -> null }
    } ?: error("This device needs an ARM64 or x86-64 Termux installation.")
    return assets.open("helpers/$arch/muh-disk").use { Mobile.newHelperDownload(it.readBytes()) }
}

// The URL and expected digest come directly from this APK. Keep the old binary
// usable until the download is verified and all dependencies are available.
internal val installTools = """
    set -eu
    cd "§PREFIX/bin"
    tmp=§(mktemp .muh-disk.XXXXXXXX)
    trap 'rm -f -- "§tmp"' EXIT
    curl --noproxy '*' -fsS "§1" -o "§tmp"
    printf '%s  %s\n' "§2" "§tmp" | sha256sum -c -
    if ! command -v git >/dev/null || ! command -v ssh-copy-id >/dev/null; then
        DEBIAN_FRONTEND=noninteractive pkg install -y git openssh
    fi
    chmod 755 "§tmp"
    mv -f -- "§tmp" muh-disk
""".trimIndent().replace('§', '$')

private const val settingsDir = "/data/data/com.termux/files/home/.termux"

// The user grants access to the settings file with the system document picker.
internal fun termuxSettingsPicker() = Intent(Intent.ACTION_OPEN_DOCUMENT).apply {
    addCategory(Intent.CATEGORY_OPENABLE)
    type = "*/*"
    putExtra(DocumentsContract.EXTRA_INITIAL_URI,
        DocumentsContract.buildDocumentUri("com.termux.documents", settingsDir))
    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_GRANT_WRITE_URI_PERMISSION)
}

internal fun Context.enableTermuxCommands(uri: Uri) {
    require(uri.authority == "com.termux.documents" &&
        DocumentsContract.getDocumentId(uri) == "$settingsDir/termux.properties") {
        "Select Termux → .termux → termux.properties."
    }
    fun enabled() = contentResolver.openInputStream(uri)!!.use { input ->
        Properties().apply { load(input) }.getProperty("allow-external-apps")?.trim() == "true"
    }
    if (!enabled()) {
        val output = contentResolver.openOutputStream(uri, "wa") ?: error("Cannot edit Termux settings.")
        output.use { it.write("\nallow-external-apps=true\n".toByteArray()) }
        check(enabled()) { "Termux settings could not be updated." }
    }
}
