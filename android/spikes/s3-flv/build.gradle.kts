plugins {
    kotlin("jvm") version "2.0.21"
    application
}

repositories {
    mavenCentral()
}

dependencies {
    // No runtime dependencies: the spike core is pure Kotlin/JVM so it can be
    // verified on a desktop with only a JDK. The future Android app adds
    // android.media.MediaMuxer on its side of the Sample boundary (README).
}

application {
    mainClass.set("s3flv.MainKt")
}

java {
    toolchain {
        languageVersion.set(JavaLanguageVersion.of(17))
    }
}

kotlin {
    jvmToolchain(17)
}

// Desktop verification harness (src/test/kotlin/s3flv/VerifyMain.kt):
//   gradle verifyKotlin --args="fixtures/clean_60s.flv fixtures/damaged_60s.flv"
tasks.register<JavaExec>("verifyKotlin") {
    group = "verification"
    mainClass.set("s3flv.VerifyMainKt")
    classpath = sourceSets["test"].runtimeClasspath
    dependsOn(tasks.named("testClasses"))
}
