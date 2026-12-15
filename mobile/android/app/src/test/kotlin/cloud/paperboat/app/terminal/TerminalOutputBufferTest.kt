package cloud.paperboat.app.terminal

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Test

class TerminalOutputBufferTest {
  @Test
  fun keepsWritesInOrderAndResetClears() {
    val buffer = TerminalOutputBuffer()
    buffer.write("ab".toByteArray(), false)
    buffer.write("cd".toByteArray(), false)
    assertArrayEquals("abcd".toByteArray(), buffer.data)
    buffer.write("x".toByteArray(), true)
    assertArrayEquals("x".toByteArray(), buffer.data)
  }

  @Test
  fun trimsToTheLimitOnACharacterBoundary() {
    val buffer = TerminalOutputBuffer()
    val limit = 512 * 1024
    buffer.write(ByteArray(limit) { 'a'.code.toByte() }, false)
    buffer.write("é".toByteArray(), false)
    val text = String(buffer.data, Charsets.UTF_8)
    assertEquals('é', text.last())
    assertEquals(false, text.contains('�'))
  }
}
