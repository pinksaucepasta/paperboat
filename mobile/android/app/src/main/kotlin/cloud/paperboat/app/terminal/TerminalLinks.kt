package cloud.paperboat.app.terminal

/**
 * The web links printed in the terminal's screen text, newest first, each once. Like ConnectBot's URL scan
 * (ui/components/UrlScanDialog.kt lists what the console scanned); only http and https are offered because
 * those are the only ones the view opens.
 */
internal object TerminalLinks {
  const val MAX_LINKS = 200
  private const val MAX_LENGTH = 2048
  private const val TRIM_SLACK = 16

  private val link = Regex("""https?://[^\s<>"'`\u0000-\u001f\u007f]+""", RegexOption.IGNORE_CASE)

  // A closing bracket belongs to the link only when it has its opening one inside the link.
  private val pairs = mapOf(')' to '(', ']' to '[', '}' to '{')
  private const val TRAILING = ".,;:!?"

  fun scan(text: String): List<String> {
    val found = LinkedHashSet<String>()
    for (match in link.findAll(text).toList().asReversed()) {
      // Trimming walks back over trailing punctuation: a huge match is skipped first, so one long line costs nothing.
      if (match.value.length > MAX_LENGTH + TRIM_SLACK) continue
      val url = trim(match.value)
      if (url.length <= MAX_LENGTH && url.substringAfter("://").isNotEmpty()) found.add(url)
      if (found.size >= MAX_LINKS) break
    }
    return found.toList()
  }

  private fun trim(raw: String): String {
    var end = raw.length
    while (end > 0) {
      val last = raw[end - 1]
      val open = pairs[last]
      val drop = last in TRAILING || (open != null && raw.substring(0, end).count { it == open } < raw.substring(0, end).count { it == last })
      if (!drop) break
      end--
    }
    return raw.substring(0, end)
  }

  /** True for a link the view may hand to the system: http or https with a host. */
  fun isOpenable(url: String): Boolean {
    val uri = try { java.net.URI(url) } catch (_: java.net.URISyntaxException) { return false }
    return (uri.scheme == "https" || uri.scheme == "http") && !uri.host.isNullOrEmpty()
  }
}
