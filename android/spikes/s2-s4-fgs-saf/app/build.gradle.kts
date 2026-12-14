// ---------------------------------------------------------------------------
// FGS type switch (Spike S2, docs/research-android-version.md §4.1 / §6 S2).
// Candidates are tried in the plan's order: specialUse first, then the timed
// dataSync / mediaProcessing types. Override at build time, e.g.:
//   gradlew assembleDebug -PfgsType=dataSync
//   gradlew assembleDebug -PfgsType=mediaProcessing
// The manifest declares ALL THREE types on the single service (allowed), so
// switching needs no manifest edit; startForeground() passes exactly one.
// ---------------------------------------------------------------------------
val fgsTypeProp: String = (project.findProperty("fgsType") as? String) ?: "specialUse"
require(fgsTypeProp in setOf("specialUse", "dataSync", "mediaProcessing")) {
    "Invalid fgsType '$fgsTypeProp'. Use one of: specialUse, dataSync, mediaProcessing"
}

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

android {
    namespace = "com.tiktokliverecorder.spike.s2s4"
    compileSdk = 35

    defaultConfig {
        applicationId = "com.tiktokliverecorder.spike.s2s4"
        // minSdk 29 — spike choice, see README "Toolchain choices":
        //  * §6 S4 pass criteria enumerate API 29/31/33/35 images, and the
        //    scoped-storage behaviour under test starts at API 29 (§4.2).
        //    MediaStore RELATIVE_PATH needs API 29+.
        //  * §4.4 notes Chaquopy's floor is API 24, but this spike is
        //    Kotlin-only; lowering to 26 for production v1 stays open (§9 Q6)
        //    and is NOT decided by this spike.
        minSdk = 29
        targetSdk = 35
        versionCode = 1
        versionName = "0.1-spike"

        // §9 Q6 (minSdk / ABIs): arm64-v8a is the primary target (smallest
        // future curl_cffi/FFmpeg matrix, §4.4; excludes 32-bit). x86_64 is
        // also listed ONLY so the smoke path can run on an x86_64 emulator
        // (§8: emulator = API-level smoke tests, not soak evidence). This
        // spike ships no .so files, so the filter is a declaration of intent.
        ndk {
            abiFilters += listOf("arm64-v8a", "x86_64")
        }

        buildConfigField("String", "FGS_TYPE", "\"$fgsTypeProp\"")
    }

    buildTypes {
        release {
            // Spike build: no shrinking/obfuscation, nothing to strip.
            isMinifyEnabled = false
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions {
        jvmTarget = "17"
    }
    buildFeatures {
        buildConfig = true
    }
}

dependencies {
    // Plain Views spike: no Compose, no AppCompat (platform Activity/theme).
    implementation("androidx.core:core-ktx:1.13.1")
    // WorkManager probe (S2): periodic poll -> background FGS start attempt.
    implementation("androidx.work:work-runtime:2.9.1")
    // DocumentFile for SAF tree child create/find/delete.
    implementation("androidx.documentfile:documentfile:1.0.1")
}
