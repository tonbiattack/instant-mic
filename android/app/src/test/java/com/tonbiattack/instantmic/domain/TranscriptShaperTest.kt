package com.tonbiattack.instantmic.domain

import org.junit.Assert.assertEquals
import org.junit.Test

class TranscriptShaperTest {

    @Test
    fun `removes spaces between japanese words`() {
        assertEquals("こんにちは世界", TranscriptShaper.normalize(" こんにちは 世界 "))
    }

    @Test
    fun `keeps spaces between english words and code`() {
        assertEquals("hello world", TranscriptShaper.normalize("hello world"))
        assertEquals("const value = 1", TranscriptShaper.normalize("const value = 1"))
        assertEquals("https://example.com/a b", TranscriptShaper.normalize("https://example.com/a b"))
    }

    @Test
    fun `removes space next to japanese punctuation`() {
        assertEquals("はい、そうです。", TranscriptShaper.normalize("はい、 そうです。"))
    }

    @Test
    fun `collapses repeated japanese punctuation`() {
        assertEquals("そう。", TranscriptShaper.normalize("そう。。"))
        assertEquals("え、そう", TranscriptShaper.normalize("え、、そう"))
    }

    @Test
    fun `empty stays empty`() {
        assertEquals("", TranscriptShaper.normalize("  \u3000 "))
    }
}
