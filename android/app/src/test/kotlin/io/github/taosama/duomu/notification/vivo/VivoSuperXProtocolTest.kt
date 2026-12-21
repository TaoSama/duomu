package io.github.taosama.duomu.notification.vivo

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class VivoSuperXProtocolTest {

    @Test
    fun originOsGenerationComesFromTheNumericVivoOsVersionProperty() {
        assertEquals(16, VivoSuperX.originOsMajorVersion(mapOf("ro.vivo.os.version" to "16")))
        assertEquals(16, VivoSuperX.originOsMajorVersion(mapOf("ro.vivo.os.version" to "16.1.0")))
        // The marketing OriginOS version is a different numbering and must not drive the gate.
        assertNull(
            VivoSuperX.originOsMajorVersion(
                mapOf(
                    "ro.build.version.originos" to "6",
                    "ro.vivo.os.build.display.id" to "OriginOS 6.0.1",
                ),
            ),
        )
        assertNull(VivoSuperX.originOsMajorVersion(emptyMap()))
        assertNull(VivoSuperX.originOsMajorVersion(mapOf("ro.vivo.os.version" to "unknown")))
    }

    @Test
    fun superXRequiresConfiguredSelfusePackageAndOriginOs6() {
        val originOs6 = mapOf("ro.vivo.os.version" to "16")
        val originOs5 = mapOf("ro.vivo.os.version" to "15")
        // Synthetic ids only: real selfuse package ids are machine-local build configuration.
        val selfusePackages = listOf("com.example.vivo.superx.selfuse")

        assertTrue(VivoSuperX.supportsSuperX(originOs6, "com.example.vivo.superx.selfuse", selfusePackages))
        assertFalse(VivoSuperX.supportsSuperX(originOs6, "io.github.taosama.collie", selfusePackages))
        assertFalse(VivoSuperX.supportsSuperX(originOs5, "com.example.vivo.superx.selfuse", selfusePackages))
        assertFalse(VivoSuperX.supportsSuperX(emptyMap(), "com.example.vivo.superx.selfuse", selfusePackages))
    }

    @Test
    fun parseSelfusePackagesSplitsSeparatorsTrimsAndDeduplicates() {
        assertEquals(
            listOf("com.example.one", "com.example.two", "com.example.three"),
            VivoSuperX.parseSelfusePackages(
                " com.example.one,com.example.two\ncom.example.one;com.example.three ",
            ),
        )
        assertEquals(emptyList<String>(), VivoSuperX.parseSelfusePackages("  , ; \n"))
        assertEquals(emptyList<String>(), VivoSuperX.parseSelfusePackages(null))
    }

    @Test
    fun cardSpecMapsCopyAndClampsButtonsToThree() {
        val spec = buildSuperXCardSpec(
            title = "批准接入？",
            body = "Collie Hub 请求岛通道",
            brand = "Collie",
            status = "待确认 1",
            hint = "待你查看",
            buttons = listOf("同意", "稍后", "拒绝", "第四个"),
        )

        assertEquals(listOf("同意", "稍后", "拒绝"), spec.buttons)
        assertEquals("批准接入？", spec.title)
        assertEquals("Collie Hub 请求岛通道", spec.content)
        assertEquals("Collie", spec.left)
        assertEquals("待确认 1", spec.right)
        assertEquals("批准接入？", spec.highlight)
        // The summary is forced onto its own line in template 9's inline highlight+normal flow.
        assertEquals("\nCollie Hub 请求岛通道", spec.normal)
        assertEquals("待确认 1", spec.sub)
        assertEquals("待你查看", spec.assist)
        assertEquals(
            listOf(0xFF1D4ED8.toInt(), 0xFFB45309.toInt(), 0xFFB91C1C.toInt()),
            VivoSuperX.BUTTON_COLORS.toList(),
        )
    }

    @Test
    fun cardSpecBreaksSummaryOntoItsOwnLineAndCapsLongBody() {
        val longBody = "标题链路已核：上游 Router 在 reply 阶段返回了超长的说明文本，" +
            "需要在原子岛展开卡中独立成行展示而不是挤在大标题右侧造成折行灾难。"
        val spec = buildSuperXCardSpec(
            title = "话题+类 OKR 目标",
            body = longBody,
            brand = "Collie",
            status = "进行中 2",
            hint = "待你查看",
            buttons = emptyList(),
        )

        assertTrue(spec.normal.startsWith("\n"))
        // Only the leading forced break is present; the capped summary itself stays one line.
        assertFalse(spec.normal.drop(1).contains('\n'))
        assertEquals(MAX_SUPERX_BODY_CHARS + 1, spec.normal.length)
        assertTrue(spec.normal.endsWith("…"))
        // The uncapped copy remains available via content for the base bundle.
        assertEquals(longBody, spec.content)
        assertEquals("进行中 2", spec.sub)
        assertEquals("进行中 2", spec.right)
    }

    @Test
    fun cardSpecFiltersBlankButtonsAndFallsBackToBrandText() {
        val spec = buildSuperXCardSpec(
            title = "  ",
            body = "",
            brand = "Collie",
            status = "",
            hint = "",
            buttons = listOf("  ", "已看", ""),
        )

        assertEquals(listOf("已看"), spec.buttons)
        assertEquals("Collie", spec.title)
        assertEquals("Collie", spec.content)
        assertEquals("Collie", spec.right)
        assertEquals("Collie", spec.assist)
    }

    @Test
    fun cardSpecSupportsCustomHighlightAndSubTextWhileKeepingDefaultTitleUntouched() {
        val grouped = buildSuperXCardSpec(
            title = "collie · server 3 · 跨项目 2",
            body = "最新：任务浮层「钉住」到右侧（21:45）",
            brand = "Collie",
            status = "进行中 6",
            hint = "进行中",
            buttons = emptyList(),
            highlightTitle = "collie · server",
            subText = "进行中 6 · 今日完成 50 · 在线 7/7",
        )

        assertEquals("collie · server 3 · 跨项目 2", grouped.title)
        assertEquals("collie · server", grouped.highlight)
        assertEquals("进行中 6", grouped.right)
        assertEquals("\n最新：任务浮层「钉住」到右侧（21:45）", grouped.normal)
        assertEquals("进行中 6 · 今日完成 50 · 在线 7/7", grouped.sub)
        assertEquals("进行中", grouped.assist)

        // Non-running cards keep their full title untouched even when containing digits or long CJK.
        val numbered = buildSuperXCardSpec(
            title = "PR 128 · 同步超时 异常",
            body = "等待恢复",
            brand = "Collie",
            status = "异常 1",
            hint = "任务异常",
            buttons = emptyList(),
        )
        assertEquals("PR 128 · 同步超时 异常", numbered.highlight)
    }

    @Test
    fun capSuperXHighlightAppliesPureWidthCapWithoutRegexParsing() {
        assertEquals("collie 2", capSuperXHighlight("collie 2"))
        assertEquals("collie · server", capSuperXHighlight("collie · server"))
        assertEquals("app 2 · server", capSuperXHighlight("app 2 · server"))
        assertEquals("图标与灵动…", capSuperXHighlight("图标与灵动岛验证"))
        assertTrue(capSuperXHighlight("very-long-project-name · server").endsWith("…"))
    }

    @Test
    fun superXProtocolAndSceneConstantsMatchTheVerifiedSpec() {
        assertEquals(3, VivoSuperX.MAX_BUTTONS)
        assertEquals(8, VivoSuperX.TEMPLATE_BUTTONS)
        assertEquals(9, VivoSuperX.TEMPLATE_FOCUS)
        assertEquals("VIVO_SUPERX_TAG", VivoSuperX.TAG)
        assertEquals(17, VivoSuperX.SCENES.size)
        assertTrue(VivoSuperX.SCENES.contains("NAVIGATION"))
        assertTrue(VivoSuperX.SCENES.contains("CRITICAL"))
        assertTrue(VivoSuperX.SCENES.contains("SHOW"))
        assertTrue(VivoSuperX.SCENES.contains("COURSE"))
        assertEquals(3, VivoSuperX.BUTTON_COLORS.size)
    }

    @Test
    fun resolveSceneTrimsConfiguredCodeAndFallsBackToNavigation() {
        assertEquals(VivoSuperX.SCENE_NAVIGATION, VivoSuperX.resolveScene(null))
        assertEquals(VivoSuperX.SCENE_NAVIGATION, VivoSuperX.resolveScene(""))
        assertEquals(VivoSuperX.SCENE_NAVIGATION, VivoSuperX.resolveScene("   "))
        assertEquals("COURSE", VivoSuperX.resolveScene(" COURSE "))
        assertEquals("TAKEOUT", VivoSuperX.resolveScene("TAKEOUT"))
    }

    @Test
    fun operationConstantsMatchTheSuperXLifecycle() {
        // notification.superx.operation: 0 create, 1 update, 2 end.
        assertEquals(0, VivoSuperX.OPERATION_CREATE)
        assertEquals(1, VivoSuperX.OPERATION_UPDATE)
        assertEquals(2, VivoSuperX.OPERATION_END)
    }

    @Test
    fun cardClockIssuesMonotonicTokensAcrossCreateUpdateAndEnd() {
        val clock = SuperXCardClock()

        assertEquals(SuperXCardLifecycle(VivoSuperX.OPERATION_CREATE, 1), clock.create())
        // A count change (2 待确认 -> 1 待确认) is an UPDATE with a strictly growing record.
        assertEquals(SuperXCardLifecycle(VivoSuperX.OPERATION_UPDATE, 2), clock.update())
        assertEquals(SuperXCardLifecycle(VivoSuperX.OPERATION_UPDATE, 3), clock.update())
        // Withdrawal is an END that still advances the ordering token.
        assertEquals(SuperXCardLifecycle(VivoSuperX.OPERATION_END, 4), clock.end())
    }

    @Test
    fun persistedCardClockContinuesMonotonicallyAcrossRestartedInstances() {
        var persisted = 0
        val firstProcess = SuperXCardClock(initialSequence = persisted, persistSequence = { persisted = it; true })
        assertEquals(SuperXCardLifecycle(VivoSuperX.OPERATION_CREATE, 1), firstProcess.create())
        assertEquals(SuperXCardLifecycle(VivoSuperX.OPERATION_UPDATE, 2), firstProcess.update())
        assertEquals(2, persisted)

        // A restarted process restores the persisted sequence instead of resetting back to 1.
        val secondProcess = SuperXCardClock(initialSequence = persisted, persistSequence = { persisted = it; true })
        assertEquals(SuperXCardLifecycle(VivoSuperX.OPERATION_END, 3), secondProcess.end())
        assertEquals(SuperXCardLifecycle(VivoSuperX.OPERATION_CREATE, 4), secondProcess.create())
        assertEquals(4, persisted)
    }

    @Test
    fun cardClockRefusesWrapAtMaxValueAndAbortsOnPersistenceFailure() {
        val exhausted = SuperXCardClock(initialSequence = Int.MAX_VALUE)
        assertEquals(null, exhausted.create())
        assertEquals(null, exhausted.end())
        assertEquals(Int.MAX_VALUE, exhausted.currentSequence())

        val failingStore = SuperXCardClock(initialSequence = 5, persistSequence = { false })
        assertEquals(null, failingStore.update())
        assertEquals(5, failingStore.currentSequence())
    }

    @Test
    fun clockSelectsCreateForFirstTagAndUpdateForSameTag() {
        val clock = SuperXCardClock()

        // First render of a scope's stable live tag opens the card with CREATE record 1.
        assertEquals(
            SuperXCardLifecycle(VivoSuperX.OPERATION_CREATE, 1),
            clock.forTag(null, "collie-live/scope"),
        )
        // A count change (2 待确认 -> 1 待确认) re-renders the same tag as UPDATE.
        assertEquals(
            SuperXCardLifecycle(VivoSuperX.OPERATION_UPDATE, 2),
            clock.forTag("collie-live/scope", "collie-live/scope"),
        )
        assertEquals(
            SuperXCardLifecycle(VivoSuperX.OPERATION_UPDATE, 3),
            clock.forTag("collie-live/scope", "collie-live/scope"),
        )
        // A different logical tag takes the CREATE branch on the same monotonic sequence.
        assertEquals(
            SuperXCardLifecycle(VivoSuperX.OPERATION_CREATE, 4),
            clock.forTag("collie-pending/other", "collie-live/scope2"),
        )
    }
}
