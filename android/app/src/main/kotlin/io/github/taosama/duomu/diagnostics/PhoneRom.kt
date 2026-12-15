package io.github.taosama.duomu.diagnostics

import android.os.Build
import android.util.Log
import java.io.IOException

internal enum class PhoneRom {
    HYPER_OS, MIUI, COLOR_OS, ORIGIN_OS, MAGIC_OS, ANDROID,
    ;

    val isXiaomi: Boolean get() = this == HYPER_OS || this == MIUI
}

private const val HYPER_OS_VERSION = "ro.mi.os.version.name"
private const val MIUI_VERSION = "ro.miui.ui.version.name"
private const val COLOR_OS_VERSION = "ro.build.version.opporom"
private const val OPLUS_VERSION = "ro.build.version.oplusrom"
private const val MANUFACTURER = "ro.product.manufacturer"
private const val ORIGIN_OS_VERSION = "ro.build.version.originos"
private const val VIVO_OS_NAME = "ro.vivo.os.name"
private const val VIVO_OS_DISPLAY = "ro.vivo.os.build.display.id"
// Numeric OriginOS generation: OriginOS 6 reports "16" (the SuperX button template needs >= 16).
internal const val VIVO_OS_VERSION = "ro.vivo.os.version"
private const val MAGIC_OS_VERSION = "ro.build.version.magicos"
private const val MAGIC_VERSION = "ro.build.version.magic"
private const val MAGIC_UI_VERSION = "ro.build.version.magicui"
private const val EMUI_VERSION = "ro.build.version.emui"

private val romProperties = setOf(
    HYPER_OS_VERSION, MIUI_VERSION, COLOR_OS_VERSION, OPLUS_VERSION, MANUFACTURER,
    ORIGIN_OS_VERSION, VIVO_OS_NAME, VIVO_OS_DISPLAY, VIVO_OS_VERSION,
    MAGIC_OS_VERSION, MAGIC_VERSION, MAGIC_UI_VERSION, EMUI_VERSION,
)
private val propertyLine = Regex("""^\[([^]]+)]\s*:\s*\[(.*)]$""")
private val romsByFingerprint = mutableMapOf<String, PhoneRom>()

internal fun deviceRom(): PhoneRom = synchronized(romsByFingerprint) {
    romsByFingerprint.getOrPut(Build.FINGERPRINT) { identifyRom(readRomProperties()) }
}

internal fun identifyRom(properties: Map<String, String>): PhoneRom {
    fun has(key: String): Boolean = !properties[key].isNullOrBlank()
    fun contains(key: String, name: String): Boolean = properties[key]?.contains(name, ignoreCase = true) == true
    return when {
        has(HYPER_OS_VERSION) -> PhoneRom.HYPER_OS
        has(MIUI_VERSION) -> PhoneRom.MIUI
        has(COLOR_OS_VERSION) || contains(OPLUS_VERSION, "ColorOS") ||
            (has(OPLUS_VERSION) && properties[MANUFACTURER].equals("OPPO", ignoreCase = true)) -> PhoneRom.COLOR_OS
        has(ORIGIN_OS_VERSION) || contains(VIVO_OS_NAME, "OriginOS") ||
            contains(VIVO_OS_DISPLAY, "OriginOS") -> PhoneRom.ORIGIN_OS
        has(MAGIC_OS_VERSION) || has(MAGIC_VERSION) || has(MAGIC_UI_VERSION) ||
            contains(EMUI_VERSION, "Magic") -> PhoneRom.MAGIC_OS
        else -> PhoneRom.ANDROID
    }
}

internal fun readRomProperties(): Map<String, String> = try {
    val process = ProcessBuilder("/system/bin/getprop").redirectErrorStream(true).start()
    try {
        val properties = process.inputStream.bufferedReader().useLines { lines ->
            lines.mapNotNull { line ->
                val (key, value) = propertyLine.matchEntire(line)?.destructured ?: return@mapNotNull null
                if (key in romProperties) key to value else null
            }.toMap()
        }
        val exit = process.waitFor()
        if (exit != 0) {
            Log.i(DIAGNOSTICS_TAG, "Could not read phone system properties (exit $exit)")
            emptyMap()
        } else {
            properties
        }
    } finally {
        process.destroy()
    }
} catch (error: IOException) {
    Log.i(DIAGNOSTICS_TAG, "Could not read phone system properties", error)
    emptyMap()
} catch (error: SecurityException) {
    Log.i(DIAGNOSTICS_TAG, "Access to phone system properties is restricted", error)
    emptyMap()
}
