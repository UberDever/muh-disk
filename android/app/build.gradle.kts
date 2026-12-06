plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
    id("org.jetbrains.kotlin.plugin.compose")
}

android {
    namespace = "dev.uberdever.muhdisk"
    compileSdk = 36
    buildToolsVersion = "36.0.0"
    ndkVersion = "27.2.12479018"
    defaultConfig {
        applicationId = "dev.uberdever.muhdisk"
        ndk { abiFilters += listOf("arm64-v8a", "x86_64") }
        minSdk = 26
        targetSdk = 36
        versionCode = 12
        versionName = "0.2.10"
        if (providers.gradleProperty("localBuild").isPresent) applicationIdSuffix = ".local"
    }
    signingConfigs.getByName("debug") {
        System.getenv("MUH_DISK_DEBUG_KEYSTORE")?.let { storeFile = file(it) }
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    buildFeatures { compose = true }
}

kotlin {
    compilerOptions.jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17)
}

val repo = rootDir.parentFile
val goBinding = tasks.register<Exec>("buildGoBinding") {
    workingDir(repo)
    commandLine("make", "android-bind")
    inputs.files(fileTree(repo.resolve("blob")) { include("*.go") },
        fileTree(repo.resolve("internal/pairui")) { include("*.go") },
        fileTree(repo.resolve("mobile")) { include("*.go") },
        repo.resolve("go.mod"), repo.resolve("go.sum"), repo.resolve("Makefile"))
    outputs.file(repo.resolve("build/mobile.aar"))
}

val termuxHelpers = tasks.register<Exec>("buildTermuxHelpers") {
    workingDir(repo)
    commandLine("make", "termux")
    inputs.files(fileTree(repo) { include("cmd/**/*.go", "internal/**/*.go", "blob/**/*.go", "go.*", "Makefile") })
    outputs.files(repo.resolve("build/termux-arm64/muh-disk"), repo.resolve("build/termux-x86_64/muh-disk"))
}
val helperAssets = tasks.register<Sync>("bundleTermuxHelpers") {
    dependsOn(termuxHelpers)
    for (arch in listOf("arm64", "x86_64")) {
        from(repo.resolve("build/termux-$arch/muh-disk")) { into("helpers/$arch") }
    }
    into(layout.buildDirectory.dir("generated/termux-assets"))
}
android.sourceSets["main"].assets.srcDir(layout.buildDirectory.dir("generated/termux-assets"))
tasks.named("preBuild") { dependsOn(helperAssets) }

dependencies {
    implementation(files(repo.resolve("build/mobile.aar")).builtBy(goBinding))
    implementation(platform("androidx.compose:compose-bom:2025.10.01"))
    implementation("androidx.compose.material3:material3")
    implementation("androidx.activity:activity-compose:1.11.0")
}
