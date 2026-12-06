package dev.uberdever.muhdisk

import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable

@Composable
internal fun RepositoryForm(create: Boolean, path: String, onPath: (String) -> Unit,
    chooseFolder: () -> Unit, pending: Boolean, submit: (List<String>) -> Unit) {
    var advanced by rememberSaveable { mutableStateOf(false) }
    var device by rememberSaveable { mutableStateOf("") }
    var mime by rememberSaveable { mutableStateOf("") }
    var history by rememberSaveable { mutableStateOf("") }
    var stage by rememberSaveable { mutableStateOf("") }
    var git by rememberSaveable { mutableStateOf("") }
    if (create) {
        Action("Choose folder", !pending, chooseFolder)
        Field("Folder path in Termux", path, onPath)
        Action(if (advanced) "Hide options" else "Repository options") { advanced = !advanced }
    }
    if (!create || advanced) {
        Text(if (create) "Leave fields blank to use defaults." else "Leave fields blank to keep current settings.")
        Field("Device name", device) { device = it }
        Field("MIME patterns, comma-separated", mime) { mime = it }
        Field("History (full, none, or e.g. 30d)", history) { history = it }
        Field("Stage files (true or false)", stage) { stage = it }
        Field("Separate Git directory", git) { git = it }
    }
    Action(if (create) "Create repository" else "Save settings",
        !pending && path.startsWith("/") && stage in listOf("", "true", "false")) {
        val args = mutableListOf("repo", if (create) "create" else "update")
        for ((flag, value) in listOf("--device" to device, "--mime" to mime,
            "--history" to history, "--git-dir" to git)) {
            if (value.isNotEmpty()) args.addAll(listOf(flag, value))
        }
        if (stage.isNotEmpty()) args.add("--stage=$stage")
        submit(args + path)
    }
}
