package io.github.taosama.duomu.notification

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class ChoiceLabelsTest {
    @Test
    fun shortChoiceLabelKeepsTheActionAfterColonAndStripsRecommendationNotes() {
        assertEquals("任务面板加目标", shortChoiceLabel("B 一期：任务面板加目标（推荐）"))
        assertEquals("主聊天话题快切", shortChoiceLabel("A：主聊天话题快切"))
        assertEquals("工作台目标看板", shortChoiceLabel("C：工作台目标看板"))
        assertEquals("按图做", shortChoiceLabel("按图做（推荐）"))
        assertEquals("按图做", shortChoiceLabel("按图做(推荐)"))
        assertEquals("同意", shortChoiceLabel("同意"))
        assertEquals("稍后", shortChoiceLabel("稍后"))
        assertEquals("拒绝", shortChoiceLabel("拒绝"))
        assertEquals("同意", shortChoiceLabel("  同意  "))
        assertEquals("实际按钮文案", shortChoiceLabel("选项（备注）：实际按钮文案"))
    }

    @Test
    fun shortChoiceLabelTruncatesLongLabelsAtEightCodePoints() {
        val label = shortChoiceLabel("这是一个非常非常长的选项标签超过八个字哦")
        assertEquals("这是一个非常非常…", label)
        assertEquals(9, label!!.codePointCount(0, label.length))
    }

    @Test
    fun shortChoiceLabelReturnsNullForBlankInput() {
        assertNull(shortChoiceLabel(null))
        assertNull(shortChoiceLabel(""))
        assertNull(shortChoiceLabel("   "))
        assertNull(shortChoiceLabel("（推荐）"))
    }

    @Test
    fun distinctChoiceLabelsPreservesPrefixesOrParenthesizedNotesWhenShortLabelsCollide() {
        assertEquals(
            listOf("A：保留", "B：保留"),
            distinctChoiceLabels(listOf("A：保留（只限本次）", "B：保留（长期）"), "已看"),
        )
        assertEquals(
            listOf("保留（只限本次）", "保留（长期）"),
            distinctChoiceLabels(listOf("保留（只限本次）", "保留（长期）"), "已看"),
        )
        assertNull(
            distinctChoiceLabels(
                listOf("这是一个非常非常长的选项甲", "这是一个非常非常长的选项乙"),
                "已看",
            ),
        )
        // Narrow 3-button cards ellipsize past the leading 3 CJK glyphs: options differing only
        // at the tail must not emit direct-submit buttons, while explicit option prefixes survive.
        assertNull(
            distinctChoiceLabels(
                listOf("保留当前设置仅本", "保留当前设置仅长", "恢复默认设置"),
                "已看",
            ),
        )
        assertEquals(
            listOf("A：保留当前设置…", "B：保留当前设置…", "C：恢复默认设置"),
            distinctChoiceLabels(
                listOf("A：保留当前设置仅本", "B：保留当前设置仅长", "C：恢复默认设置"),
                "已看",
            ),
        )
    }

    @Test
    fun decisionHeadlineTakesTheFirstClauseOfTheSummaryLead() {
        val realSummary =
            "话题+目标方案三选一，推荐先做 B 第一期（已过 agyn 复审，0 个严重/重要问题）。 | 方向 | 选项 |"
        assertEquals("话题+目标方案三选一", decisionHeadline(realSummary, "话题+类 OKR 目标", "Collie"))
        assertEquals("话题三选一", decisionHeadline("话题三选一，推荐 B", null, null))
        assertEquals("核对结果", decisionHeadline("核对结果", "页面构建", "worker"))
        assertEquals("按图做", decisionHeadline("按图做（推荐）", null, null))
    }

    @Test
    fun decisionHeadlineFallsBackToTaskTitleAndTaskName() {
        assertEquals("页面构建", decisionHeadline(null, "页面构建", "worker"))
        assertEquals("页面构建", decisionHeadline("   ", "页面构建", "worker"))
        assertEquals("Collie", decisionHeadline(null, "  ", "Collie"))
        assertEquals("Collie", decisionHeadline("", "", "Collie"))
    }

    @Test
    fun cleanDecisionSummaryDropsTheTableTailAndCollapsesWhitespace() {
        val realSummary =
            "话题+目标方案三选一，推荐先做 B 第一期（已过 agyn 复审，0 个严重/重要问题）。 | 方向 | 选项 |"
        assertEquals(
            "话题+目标方案三选一，推荐先做 B 第一期（已过 agyn 复审，0 个严重/重要问题）。",
            cleanDecisionSummary(realSummary),
        )
        assertEquals("多 空格", cleanDecisionSummary("  多   空格  "))
        assertEquals("没有表格的正文", cleanDecisionSummary("没有表格的正文"))
        assertEquals("", cleanDecisionSummary(null))
    }
}
