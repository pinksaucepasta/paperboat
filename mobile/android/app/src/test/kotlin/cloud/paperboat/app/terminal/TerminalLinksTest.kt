package cloud.paperboat.app.terminal

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class TerminalLinksTest {
  @Test
  fun findsLinksNewestFirstOnceEach() {
    val text = "see https://a.test/one then\nhttp://b.test:8080/x?y=1#z and again https://a.test/one\n"
    assertEquals(listOf("https://a.test/one", "http://b.test:8080/x?y=1#z"), TerminalLinks.scan(text))
  }

  @Test
  fun leavesPunctuationAroundTheLinkOut() {
    assertEquals(listOf("https://a.test/p"), TerminalLinks.scan("(see https://a.test/p)."))
    assertEquals(listOf("https://a.test/p"), TerminalLinks.scan("<https://a.test/p>, ok"))
    assertEquals(listOf("https://a.test/p"), TerminalLinks.scan("\"https://a.test/p\"!"))
  }

  @Test
  fun keepsABracketThatBelongsToTheLink() {
    assertEquals(listOf("https://a.test/w/Foo_(bar)"), TerminalLinks.scan("https://a.test/w/Foo_(bar)."))
    assertEquals(listOf("https://a.test/w/Foo_(bar)"), TerminalLinks.scan("(https://a.test/w/Foo_(bar))"))
  }

  @Test
  fun ignoresOtherSchemesAndBareScheme() {
    assertTrue(TerminalLinks.scan("ssh://host/x file:///etc/passwd javascript:alert(1) https://").isEmpty())
  }

  @Test
  fun stopsAtTheCap() {
    val text = (1..TerminalLinks.MAX_LINKS + 50).joinToString("\n") { "https://a.test/$it" }
    val found = TerminalLinks.scan(text)
    assertEquals(TerminalLinks.MAX_LINKS, found.size)
    assertEquals("https://a.test/${TerminalLinks.MAX_LINKS + 50}", found.first())
  }

  @Test
  fun opensOnlyWebLinksWithAHost() {
    assertTrue(TerminalLinks.isOpenable("https://a.test/x"))
    assertTrue(TerminalLinks.isOpenable("http://a.test"))
    assertFalse(TerminalLinks.isOpenable("file:///etc/passwd"))
    assertFalse(TerminalLinks.isOpenable("intent://x#Intent;scheme=a;end"))
    assertFalse(TerminalLinks.isOpenable("https://"))
    assertFalse(TerminalLinks.isOpenable("https://a b"))
  }

  @Test
  fun aHugeLineOfBracketsIsSkippedQuickly() {
    val started = System.nanoTime()
    val found = TerminalLinks.scan("https://a" + ")".repeat(500_000) + "\nhttps://b.test/ok")
    assertEquals(listOf("https://b.test/ok"), found)
    assertTrue((System.nanoTime() - started) / 1_000_000 < 2000)
  }
}
