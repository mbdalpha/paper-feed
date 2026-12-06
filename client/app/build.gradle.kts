plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.compose)
    alias(libs.plugins.kotlin.serialization)
}

val keystorePath = providers.environmentVariable("KEYSTORE_PATH").orNull
val tunnelArchitectures = mapOf(
    "arm64-v8a" to "android/arm64",
    "armeabi-v7a" to "android/arm",
    "x86_64" to "android/amd64",
    "x86" to "android/386",
)

android {
    namespace = "dev.paperfeed"
    compileSdk {
        version = release(37) { minorApiLevel = 2 }
    }
    ndkVersion = "27.1.12297006"

    defaultConfig {
        applicationId = "dev.paperfeed"
        minSdk = 26
        targetSdk = 36
        versionCode = providers.environmentVariable("GITHUB_RUN_NUMBER").orElse("1").get().toInt()
        versionName = "1.0.$versionCode"
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
        ndk { abiFilters += tunnelArchitectures.keys }
    }

    // The tunnel's Go library is about 20 MB per ABI. Compressed, the APK is a third the size, and
    // a device extracts only its own ABI's copy.
    packaging { jniLibs { useLegacyPackaging = true } }

    signingConfigs {
        if (keystorePath != null) {
            create("release") {
                storeFile = file(keystorePath)
                storePassword = providers.environmentVariable("KEYSTORE_PASSWORD").get()
                keyAlias = providers.environmentVariable("KEY_ALIAS").get()
                keyPassword = providers.environmentVariable("KEY_PASSWORD").get()
            }
        }
    }

    buildTypes {
        debug {
            applicationIdSuffix = ".debug"
        }
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"))
            signingConfig = signingConfigs.findByName("release") ?: signingConfigs.getByName("debug")
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    testOptions {
        unitTests.all { test ->
            val examples = rootProject.file("../docs/examples")
            test.inputs.dir(examples)
            test.systemProperty("catalogExamples", examples.path)
        }
    }

    buildFeatures {
        compose = true
        buildConfig = true
    }
}

val tunnelAar = layout.buildDirectory.file("tunnel/tunnel.aar")
val bindTunnel by tasks.registering(Exec::class) {
    val module = rootProject.file("tunnel")
    val sdk = androidComponents.sdkComponents.sdkDirectory
    val ndk = androidComponents.sdkComponents.ndkDirectory
    val targets = tunnelArchitectures.values.joinToString(",")
    inputs.files(fileTree(module) { include("*.go", "go.mod", "go.sum", "bind.sh") })
    inputs.property("targets", targets)
    outputs.file(tunnelAar)
    commandLine("sh", module.resolve("bind.sh").path, tunnelAar.get().asFile.path, targets)
    doFirst {
        environment("ANDROID_HOME", sdk.get().asFile.path)
        environment("ANDROID_NDK_HOME", ndk.get().asFile.path)
        environment("JAVA_HOME", System.getProperty("java.home"))
    }
}

dependencies {
    implementation(files(tunnelAar).builtBy(bindTunnel))
    implementation(platform(libs.compose.bom))
    implementation(libs.compose.material3)
    implementation(libs.activity.compose)
    implementation(libs.work.runtime)
    implementation(libs.serialization.json)

    testImplementation(libs.junit)
    testImplementation(libs.coroutines.test)

    androidTestImplementation(platform(libs.compose.bom))
    androidTestImplementation(libs.compose.ui.test.junit4)
    androidTestImplementation(libs.test.runner)
    androidTestImplementation(libs.work.testing)
    debugImplementation(libs.compose.ui.test.manifest)
}
