"""The three verdicts and how an exception becomes one.

PASS        every assertion held.
FAIL        the product did not do what the row says. An unexplained exception in the test phase is FAIL.
SETUP-FAIL  the test never got a fair chance: no runner, no build, no account, or the harness itself broke
            before the behaviour under test started.
"""

PASS = 'PASS'
FAIL = 'FAIL'
SETUP_FAIL = 'SETUP-FAIL'
VERDICTS = (PASS, FAIL, SETUP_FAIL)
# result.json's `verdict` until the cell's cleanup is over; `provisional_verdict` then holds what it is so far
PROVISIONAL = 'PROVISIONAL'

# Exit codes of one cell process and of a whole run (a run takes its worst cell).
EXIT = {PASS: 0, FAIL: 1, SETUP_FAIL: 3}


class CheckFailed(AssertionError):
    """An asserted product condition did not hold."""


class SetupError(Exception):
    """The harness or its environment, not the behaviour under test, is why this cell cannot run."""


def classify(error, in_setup):
    if error is None:
        return PASS
    if in_setup or isinstance(error, SetupError):
        return SETUP_FAIL
    return FAIL


def settled(verdicts):
    """The verdict of one cell that ran more than once (reruns, in order). A FAIL seen in any attempt stays FAIL; only a
    SETUP-FAIL (the cell never got a fair chance) is cleared by a later PASS."""
    verdicts = list(verdicts)
    if FAIL in verdicts:
        return FAIL
    return PASS if PASS in verdicts else SETUP_FAIL


def worst(verdicts):
    """FAIL beats SETUP-FAIL beats PASS. No verdicts at all is SETUP-FAIL: nothing was shown."""
    verdicts = list(verdicts)
    if not verdicts:
        return SETUP_FAIL
    if FAIL in verdicts:
        return FAIL
    return SETUP_FAIL if SETUP_FAIL in verdicts else PASS
