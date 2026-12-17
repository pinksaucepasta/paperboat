package cloud.paperboat.app.terminal

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class TerminalBellTest {
  @Test
  fun aBurstRingsOnce() {
    val gate = BellGate(minGapMs = 1000, replayMs = 2000)
    assertTrue(gate.ring(10_000))
    assertFalse(gate.ring(10_500))
    assertFalse(gate.ring(10_999))
    assertTrue(gate.ring(11_000))
  }

  @Test
  fun aReplayedHistoryDoesNotRing() {
    val gate = BellGate(minGapMs = 1000, replayMs = 2000)
    gate.replayStarted(5_000)
    assertFalse(gate.ring(5_000))
    assertFalse(gate.ring(6_999))
    assertTrue(gate.ring(7_000))
  }
}
