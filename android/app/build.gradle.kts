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
        versionCode = 7
        versionName = "0.2.4"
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
        fileTree(repo.resolve("mobile")) { include("*.go") },
        repo.resolve("go.mod"), repo.resolve("go.sum"), repo.resolve("Makefile"))
    outputs.file(repo.resolve("build/mobile.aar"))
}

dependencies {
    implementation(files(repo.resolve("build/mobile.aar")).builtBy(goBinding))
    implementation(platform("androidx.compose:compose-bom:2025.10.01"))
    implementation("androidx.compose.material3:material3")
    implementation("androidx.activity:activity-compose:1.11.0")
}
