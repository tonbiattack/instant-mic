package com.tonbiattack.instantmic.domain

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class HexTranscriptPlannerTest {

    private val custom = listOf(CustomCommand("AIに送信", "ctrl+enter"))

    private fun plan(raw: String, prefix: String = "コマンド", shape: (String) -> String = { TextShaper.shape(it) }) =
        HexTranscriptPlanner.plan(raw, prefix, custom, shape)

    @Test
    fun `plain transcript becomes shaped literal`() {
        val result = plan("これで合ってる はてな")
        assertTrue(result is HexTranscriptPlanner.Plan.Literal)
        assertEquals("これで合ってる？", (result as HexTranscriptPlanner.Plan.Literal).text)
    }

    @Test
    fun `command is resolved from the raw transcript`() {
        val result = plan("コマンド、送信")
        assertTrue(result is HexTranscriptPlanner.Plan.Key)
        assertEquals("Enter", (result as HexTranscriptPlanner.Plan.Key).command.label)
    }

    @Test
    fun `unknown command stays unknown even with shaping`() {
        assertTrue(plan("コマンド、まる") is HexTranscriptPlanner.Plan.UnknownCommand)
        assertTrue(plan("コマンド、知らない") is HexTranscriptPlanner.Plan.UnknownCommand)
    }

    @Test
    fun `sentence containing a command word is literal`() {
        val result = plan("送信してください")
        assertTrue(result is HexTranscriptPlanner.Plan.Literal)
        assertEquals("送信してください", (result as HexTranscriptPlanner.Plan.Literal).text)
    }

    @Test
    fun `erase phrase becomes erase`() {
        assertTrue(plan("コマンド、言い直し") is HexTranscriptPlanner.Plan.Erase)
    }

    @Test
    fun `blank transcript is empty`() {
        assertTrue(plan("   ") is HexTranscriptPlanner.Plan.Empty)
    }

    @Test
    fun `shaping that would create a command is refused`() {
        // Even if a custom shaping step produced a command-looking string, the
        // planner must not type or execute it.
        val result = plan("普通の文", shape = { "コマンド、送信" })
        assertTrue(result is HexTranscriptPlanner.Plan.Refused)
    }

    @Test
    fun `final check rejects a command form after conversion`() {
        assertTrue(HexTranscriptPlanner.isStillLiteral("普通の文", "コマンド", custom))
        assertTrue(!HexTranscriptPlanner.isStillLiteral("コマンド、送信", "コマンド", custom))
    }

    @Test
    fun `custom command is a key command`() {
        val result = plan("コマンド、AIに送信")
        assertTrue(result is HexTranscriptPlanner.Plan.Key)
        assertEquals("Ctrl+Enter", (result as HexTranscriptPlanner.Plan.Key).command.label)
    }

    @Test
    fun `literal outcome is shaped through the command parser`() {
        val result = plan("コマンド一覧を教えて")
        assertTrue(result is HexTranscriptPlanner.Plan.Literal)
    }
}
