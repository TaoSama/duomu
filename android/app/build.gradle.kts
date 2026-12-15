plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.plugin.compose")
}

abstract class SyncProjectLicenseTask : DefaultTask() {
    @get:InputFile
    @get:PathSensitive(PathSensitivity.NONE)
    abstract val licenseFile: RegularFileProperty

    @get:OutputDirectory
    abstract val outputDir: DirectoryProperty

    @TaskAction
    fun sync() {
        val src = licenseFile.get().asFile
        check(src.isFile) { "Missing repository MIT LICENSE at ${src.absolutePath}" }
        val dst = outputDir.get().file("LICENSE.txt").asFile
        dst.parentFile.mkdirs()
        src.copyTo(dst, overwrite = true)
    }
}

// vivo SuperX activation is an explicit, machine-local selfuse profile: local package ids never
// enter the source tree. The values live in android/vivo-local.properties (git-ignored) and are
// applied only when the build is invoked with -Pcollie.vivo.local. Ordinary dev/prod, Xiaomi, and
// CI builds keep the official Collie application ids and an empty selfuse package list, so the
// SuperX adapter stays dormant. Command-line -Pcollie.vivo.applicationId /
// -Pcollie.vivo.selfusePackages / -Pcollie.vivo.superxScene override the local file.
val vivoLocalProfileEnabled = providers.gradleProperty("collie.vivo.local").isPresent

// Machine-local profile values from the git-ignored vivo-local.properties (simple key=value).
// The file sits at the Gradle root (android/), next to local.properties, so resolve via
// rootProject: this script belongs to the :app module.
val vivoLocalValues: Map<String, String> = rootProject.file("vivo-local.properties")
    .takeIf { it.exists() }
    ?.readLines()
    ?.map { it.trim() }
    ?.filter { it.isNotEmpty() && !it.startsWith("#") }
    ?.mapNotNull { line ->
        val separator = line.indexOf('=')
        if (separator <= 0) {
            null
        } else {
            line.substring(0, separator).trim() to line.substring(separator + 1).trim()
        }
    }
    ?.toMap()
    .orEmpty()

fun vivoLocalConfig(key: String): String? {
    val commandLineValue = providers.gradleProperty(key).orNull
    if (!commandLineValue.isNullOrBlank()) return commandLineValue
    if (vivoLocalProfileEnabled) {
        return vivoLocalValues[key]?.takeIf { it.isNotBlank() }
    }
    return null
}

val vivoSuperxApplicationId: String? = vivoLocalConfig("collie.vivo.applicationId")
val vivoSuperxSelfusePackages: String =
    vivoLocalConfig("collie.vivo.selfusePackages")?.trim().orEmpty()
val vivoSuperxScene: String =
    vivoLocalConfig("collie.vivo.superxScene")?.trim().orEmpty()

android {
    namespace = "io.github.taosama.duomu"
    compileSdk = 36

    defaultConfig {
        applicationId = vivoSuperxApplicationId ?: "io.github.taosama.collie"
        minSdk = 36
        targetSdk = 36
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
        versionCode = providers.environmentVariable("ANDROID_VERSION_CODE").orNull?.toInt() ?: 14
        versionName = providers.environmentVariable("ANDROID_VERSION_NAME").getOrElse("0.1.13")
        resValue("string", "app_name", "Duomu")
        // Build-injected SuperX selfuse package list (comma-separated); empty for stock builds.
        resValue("string", "vivo_superx_selfuse_packages", vivoSuperxSelfusePackages)
        // Optional build-injected SuperX scene code; empty falls back to NAVIGATION.
        resValue("string", "vivo_superx_scene", vivoSuperxScene)
        // Build-injected flag marking a custom local build.
        resValue("bool", "collie_custom_build", (vivoSuperxApplicationId != null).toString())
    }

    flavorDimensions += "environment"
    productFlavors {
        create("dev") {
            dimension = "environment"
            // A selfuse applicationId override must stay exact without appending the .dev suffix.
            if (vivoSuperxApplicationId == null) applicationIdSuffix = ".dev"
            versionNameSuffix = "-dev"
            // The overridden identity is a local selfuse build, not the .dev test package.
            resValue("string", "app_name", if (vivoSuperxApplicationId == null) "Duomu Dev" else "Duomu")
        }
        create("prod") {
            dimension = "environment"
        }
    }

    val signingValues = listOf(
        "ANDROID_KEYSTORE_PATH", "ANDROID_KEYSTORE_PASSWORD", "ANDROID_KEY_ALIAS", "ANDROID_KEY_PASSWORD",
    ).map { providers.environmentVariable(it).orNull }
    if (signingValues.all { !it.isNullOrBlank() }) {
        signingConfigs.create("release") {
            storeFile = file(requireNotNull(signingValues[0]))
            storePassword = signingValues[1]
            keyAlias = signingValues[2]
            keyPassword = signingValues[3]
        }
        buildTypes.getByName("release").signingConfig = signingConfigs.getByName("release")
    }

    buildFeatures {
        compose = true
        resValues = true
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_21
        targetCompatibility = JavaVersion.VERSION_21
    }

    // Robolectric resolves app string/mipmap resources (including build-generated resValues)
    // from the merged variant resources; without this the test Resources only see framework ids.
    testOptions {
        unitTests {
            isIncludeAndroidResources = true
        }
    }
}

androidComponents {
    beforeVariants { variant ->
        val environment = variant.productFlavors.single().second
        variant.enable = (environment == "dev" && variant.buildType == "debug") ||
            (environment == "prod" && variant.buildType == "release")
    }
    onVariants { variant ->
        val syncLicense = tasks.register<SyncProjectLicenseTask>(
            "sync${variant.name.replaceFirstChar { it.uppercaseChar() }}License",
        ) {
            licenseFile.set(rootProject.layout.projectDirectory.file("../LICENSE"))
        }
        variant.sources.assets?.addGeneratedSourceDirectory(
            syncLicense,
            SyncProjectLicenseTask::outputDir,
        )
    }
}

kotlin {
    jvmToolchain(21)
}

dependencies {
    implementation(platform("androidx.compose:compose-bom:2026.05.00"))
    implementation("androidx.activity:activity-compose:1.13.0")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.compose.ui:ui")
    implementation("androidx.datastore:datastore-preferences:1.2.1")
    implementation("androidx.glance:glance-appwidget:1.1.1")
    implementation("androidx.lifecycle:lifecycle-process:2.10.0")
    implementation("androidx.lifecycle:lifecycle-runtime-compose:2.10.0")
    implementation("androidx.work:work-runtime-ktx:2.11.2")
    implementation("com.squareup.okhttp3:okhttp:4.12.0")

    androidTestImplementation("androidx.test:runner:1.7.0")
    androidTestImplementation("junit:junit:4.13.2")
    androidTestImplementation("com.squareup.okhttp3:mockwebserver:4.12.0")
    androidTestImplementation("com.squareup.okhttp3:okhttp-tls:4.12.0")

    testImplementation("junit:junit:4.13.2")
    testImplementation("org.json:json:20250517")
    testImplementation("org.jetbrains.kotlinx:kotlinx-coroutines-test:1.10.2")
    testImplementation("org.robolectric:robolectric:4.18.1")
}

tasks.register("testDebugUnitTest") { dependsOn("testDevDebugUnitTest") }
tasks.register("lintDebug") { dependsOn("lintDevDebug") }

val checkSourceFileLengths = tasks.register("checkSourceFileLengths") {
    val sourceFiles = fileTree("src") { include("**/*.kt", "**/*.java") }
    inputs.files(sourceFiles)
    doLast {
        val maxLines = 500
        val oversized = sourceFiles.files.mapNotNull { source ->
            val lineCount = source.useLines { it.count() }
            if (lineCount > maxLines) "${source.relativeTo(projectDir)} ($lineCount lines)" else null
        }.sorted()
        check(oversized.isEmpty()) {
            "Android source files exceeding $maxLines lines:\n${oversized.joinToString("\n")}"
        }
    }
}

tasks.named("testDebugUnitTest") { dependsOn(checkSourceFileLengths) }
