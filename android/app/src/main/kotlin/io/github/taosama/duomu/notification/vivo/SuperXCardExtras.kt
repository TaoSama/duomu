package io.github.taosama.duomu.notification.vivo

import android.app.PendingIntent
import android.graphics.drawable.Icon
import android.os.Bundle

/**
 * Assemble the full SuperX extras bundle. Field layout matches the protocol behaviour verified
 * on the target OriginOS 6 device: equal-length button icon list with nulls for text-only
 * buttons, and an explicit island.template equal to the top-level template (otherwise tapping
 * the capsule cannot resolve the expanded card and the island vanishes).
 */
internal fun buildSuperXExtras(
    packageName: String,
    scene: String,
    spec: SuperXCardSpec,
    icon: Icon,
    cardClick: PendingIntent,
    buttonIntents: List<PendingIntent>,
    lifecycle: SuperXCardLifecycle,
    capsuleBgColor: Int,
): Bundle {
    val buttonCard = spec.buttons.isNotEmpty()
    val template = if (buttonCard) VivoSuperX.TEMPLATE_BUTTONS else VivoSuperX.TEMPLATE_FOCUS
    val p = VivoSuperX.PREFIX
    val islandPrefix = VivoSuperX.ISLAND_PREFIX

    val baseInfos = Bundle().apply {
        putParcelable(p + "baseInfos.icon", icon)
        putCharSequence(p + "baseInfos.title", spec.title)
        putCharSequence(p + "baseInfos.content", spec.content)
        if (buttonCard) putInt(p + "baseInfos.subInfo", BASE_SUB_INFO_NONE)
    }

    val infos = Bundle()
    if (buttonCard) {
        val buttonColors = ArrayList<Int>()
        val textColors = ArrayList<Int>()
        // The protocol indexes icon and text lists by position: text-only buttons occupy a
        // null icon slot. The element type must be nullable (Icon?) so add(null) compiles;
        // generic erasure keeps the null slot in the parceled ArrayList exactly like the
        // verified Java reference, and Bundle writes/reads null parcelables fine.
        val buttonIcons = ArrayList<Icon?>()
        spec.buttons.indices.forEach { index ->
            buttonColors.add(VivoSuperX.BUTTON_COLORS[index % VivoSuperX.BUTTON_COLORS.size])
            textColors.add(VivoSuperX.BUTTON_TEXT_COLOR)
            buttonIcons.add(null)
        }
        infos.putInt(p + "infos.btnType", VivoSuperX.BTN_TYPE_FILLED)
        infos.putStringArrayList(p + "infos.btnTextList", ArrayList(spec.buttons))
        infos.putParcelableArrayList(p + "infos.btnIconList", buttonIcons)
        infos.putIntegerArrayList(p + "infos.btnTextColorList", textColors)
        infos.putIntegerArrayList(p + "infos.btnColorList", buttonColors)
        infos.putParcelableArrayList(p + "infos.btnClickRespList", ArrayList(buttonIntents))
    } else {
        infos.putParcelable(p + "infos.dirIcon", icon)
        infos.putString(p + "infos.mainHighlightText", spec.highlight)
        infos.putString(p + "infos.mainNormalText", spec.normal)
        infos.putString(p + "infos.dirSubText", spec.sub)
        infos.putString(p + "infos.dirAssistText", spec.assist)
        infos.putInt(p + "infos.dirAssistType", ASSIST_TYPE_TEXT)
        // Template 5 compatibility fields.
        infos.putParcelable(p + "infos.navIcon", icon)
        infos.putString(p + "infos.navMsg", spec.sub)
    }

    val shortInfos = Bundle().apply {
        putParcelable(p + "shortInfos.icon", icon)
        putParcelable(p + "shortInfos.image", icon)
        putParcelable(p + "shortInfos.imageClickResp", cardClick)
        putString(p + "shortInfos.describeShort", spec.left)
        putString(p + "shortInfos.coreInfoShort", spec.right)
    }

    val capsule = Bundle().apply {
        putInt(p + "capsule.state", CAPSULE_STATE_NORMAL)
        putParcelable(p + "capsule.icon", icon)
        putString(p + "capsule.content", spec.right)
        putParcelable(p + "capsule.clickResp", cardClick)
    }

    val leftInfo = Bundle().apply {
        putParcelable(islandPrefix + "leftInfo.icon", icon)
        putCharSequence(islandPrefix + "leftInfo.content", spec.left)
    }
    val rightInfo = Bundle().apply {
        putCharSequence(islandPrefix + "rightInfo.capsuleContent", spec.right)
        putInt(islandPrefix + "rightInfo.capsuleBgColor", capsuleBgColor)
        putCharSequence(islandPrefix + "rightInfo.content", spec.right)
        putParcelable(islandPrefix + "rightInfo.icon", icon)
    }

    val eventInfo = """{"mode":"single","serviceCode":"$scene","source":"collie"}"""
    val island = Bundle().apply {
        putInt(islandPrefix + "leftTemplate", VivoSuperX.ISLAND_LEFT_ICON_TEXT)
        putBundle(islandPrefix + "leftInfo", leftInfo)
        putInt(islandPrefix + "rightTemplate", VivoSuperX.ISLAND_RIGHT_CAPSULE_TEXT)
        putBundle(islandPrefix + "rightInfo", rightInfo)
        putInt(islandPrefix + "islandClick", VivoSuperX.ISLAND_CLICK_SHOW_CARD)
        putParcelable(islandPrefix + "clickResp", cardClick)
        putInt(islandPrefix + "template", template)
        putBundle(islandPrefix + "baseInfos", baseInfos)
        putBundle(islandPrefix + "infos", infos)
        putInt(islandPrefix + "priority", ISLAND_PRIORITY)
        putInt(islandPrefix + "islandType", ISLAND_TYPE)
        putBoolean(islandPrefix + "forceShow", true)
        putBoolean(islandPrefix + "forceShowCard", false)
        putBoolean(islandPrefix + "dismissCard", false)
        putBoolean(islandPrefix + "showBarWhenCard", false)
        putString(islandPrefix + "landingInfo", """{"type":"app","pkn":"$packageName"}""")
        putString(islandPrefix + "eventInfo", eventInfo)
        putString(islandPrefix + "callbackInfos", """{"serviceCodes":["$scene"]}""")
    }

    return Bundle().apply {
        putInt(p + "operation", lifecycle.operation)
        putBoolean(p + "showNotify", false)
        putInt(p + "template", template)
        putString(p + "scene", scene)
        putParcelable(p + "clickResp", cardClick)
        putBoolean(p + "sound", false)
        putBoolean(p + "disableInvertColor", true)
        putInt(p + "changedRecord", lifecycle.changedRecord)
        putInt(p + "displays", VivoSuperX.DISPLAY_BIT_STATUS_BAR)
        putBundle(p + "baseInfos", baseInfos)
        putBundle(p + "infos", infos)
        putBundle(p + "shortInfos", shortInfos)
        putBundle(p + "capsule", capsule)
        putBundle(p + "island", island)
        putString(p + "eventInfo", eventInfo)
    }
}

private const val BASE_SUB_INFO_NONE = 0
private const val ASSIST_TYPE_TEXT = 1
private const val CAPSULE_STATE_NORMAL = 1
private const val ISLAND_PRIORITY = 4
private const val ISLAND_TYPE = 2
