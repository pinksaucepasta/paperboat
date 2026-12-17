package cloud.paperboat.app.terminal

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class TerminalBellTest {
  @Test
  fun aBurstRingsOnce() {
    val gate = BellGate(minGapMs = 1000)
    assertTrue(gate.ring(10_000))
    assertFalse(gate.ring(10_500))
    assertFalse(gate.ring(10_999))
    assertTrue(gate.ring(11_000))
  }

  @Test
  fun theFirstBellAfterAResetRingsAtOnce() {
    // The host's checkpoint holds no BEL, so a bell right after a reset is news and nothing is skipped.
    assertTrue(BellGate().ring(0))
  }
}
