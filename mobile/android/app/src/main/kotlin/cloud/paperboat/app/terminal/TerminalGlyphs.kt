package cloud.paperboat.app.terminal

import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Path
import android.util.LruCache
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

private const val NONE = '0'
private const val HEAVY = '2'
private const val DOUBLE = '3'

/** U+2500-257F: how heavy each line's up, right, down and left arm is (0 none, 1 light, 2 heavy, 3 double). */
private val BOXES = (
  "0101 0202 1010 2020 .... .... .... .... " + // 2500
    ".... .... .... .... 0110 0210 0120 0220 " + // 2508
    "0011 0012 0021 0022 1100 1200 2100 2200 " + // 2510
    "1001 1002 2001 2002 1110 1210 2110 1120 " + // 2518
    "2120 2210 1220 2220 1011 1012 2011 1021 " + // 2520
    "2021 2012 1022 2022 0111 0112 0211 0212 " + // 2528
    "0121 0122 0221 0222 1101 1102 1201 1202 " + // 2530
    "2101 2102 2201 2202 1111 1112 1211 1212 " + // 2538
    "2111 1121 2121 2112 2211 1122 1221 2212 " + // 2540
    "1222 2122 2221 2222 .... .... .... .... " + // 2548
    "0303 3030 0310 0130 0330 0013 0031 0033 " + // 2550
    "1300 3100 3300 1003 3001 3003 1310 3130 " + // 2558
    "3330 1013 3031 3033 0313 0131 0333 1303 " + // 2560
    "3101 3303 1313 3131 3333 .... .... .... " + // 2568
    ".... .... .... .... 0001 1000 0100 0010 " + // 2570
    "0002 2000 0200 0020 0201 1020 0102 2010" // 2578
  ).split(' ')

/** U+2596-259F: the filled quarters, 1 upper left, 2 upper right, 4 lower left, 8 lower right. */
private val QUADRANTS = intArrayOf(4, 8, 1, 13, 9, 7, 11, 2, 6, 14)

/** U+1FB3C-1FB6F: the corners of each shape, x in halves and y in sixths of the cell. */
private val WEDGES = (
  "040616 040626 020616 020626 000616 0210202606 " + // 1FB3C
    "02202606 0410202606 04202606 06102026 04222606 162426 " + // 1FB42
    "062426 162226 062226 162026 1000062622 00062622 " + // 1FB48
    "1000062624 00062624 10000626 02062624 0416262000 04262000 " + // 1FB4E
    "0216262000 02262000 00162620 020010 020020 040010 " + // 1FB54
    "040020 060010 04002022 1606002024 06002024 1606002022 " + // 1FB5A
    "06002022 16060020 102022 002022 102024 002024 " + // 1FB60
    "102026 02242000 0020260613 0013202606 0020132606 0020261306 " + // 1FB66
    "001306 002013 202613 062613" // 1FB6C
  ).split(' ')

/** U+25E2-25E5: the filled corner triangles, written as [WEDGES]. */
private val CORNERS = arrayOf("202606", "000626", "002006", "002026")

/** U+1FB7C-1FB97 without the shades: rectangles as left, top, right, bottom in eighths of the cell. */
private val EIGHTHS = mapOf(
  0x1FB7C to "0018 0788",
  0x1FB7D to "0018 0081",
  0x1FB7E to "7088 0081",
  0x1FB7F to "7088 0788",
  0x1FB80 to "0081 0788",
  0x1FB81 to "0081 0283 0485 0788",
  0x1FB95 to "0022 4062 2244 6284 0426 4466 2648 6688",
  0x1FB96 to "2042 6082 0224 4264 2446 6486 0628 4668",
  0x1FB97 to "0284 0688",
).mapValues { (_, rects) -> rects.split(' ').map { it.map(Char::digitToInt) } }

/** U+1FBA0-1FBAE: lines through points, x and y in halves of the cell. */
private val DIAGONALS = (
  "10,01 10,21 01,12 21,12 10,01,12 10,21,12 01,12,21 01,10,21 10,01/21,12 10,21/01,12 " +
    "10,21,12,01 10,01,12,21 01,10,21,12 21,10,01,12 10,21,12,01,10"
  ).split(' ')

/** How far a rounded corner's control points are from its middle, in radii. */
private const val ARC = 0.25f
private const val CACHE_BYTES = 4 * 1024 * 1024

/**
 * The characters that must meet their neighbours, drawn on the cell's own pixels instead of from the font: box drawing,
 * blocks, Braille, Powerline and the block shapes of Symbols for Legacy Computing. A font draws them for its own line
 * height, so they leave gaps and soft edges in any other cell. The rules are Ghostty's (src/font/sprite/draw); the console
 * draws them the same way (console/lib/terminal/glyphs.ts). The shapes of 1FB3C-1FB6F are written as xterm.js has them
 * (addons/addon-webgl/src/customGlyphs). The media signs 23F4-23FA are ours: neither JetBrains Mono nor Android has them.
 */
internal class TerminalGlyphs {
  // Alpha masks: the caller's paint gives the colour. A zoom or another window's grid changes the cell and so the key.
  private val masks = object : LruCache<Long, Bitmap>(CACHE_BYTES) {
    override fun sizeOf(key: Long, value: Bitmap) = value.allocationByteCount
  }

  /** The mask of [text] in a cell of this many pixels with [line] thick lines, or null when the font draws it. */
  fun mask(text: String, width: Int, height: Int, line: Int): Bitmap? {
    if (text[0] < '\u23F4') return null
    val code = text.codePointAt(0)
    if (!drawn(code) || Character.charCount(code) != text.length || width <= 0 || height <= 0) return null
    val key = (code.toLong() shl 40) or (line.toLong() shl 32) or (width.toLong() shl 16) or height.toLong()
    masks.get(key)?.let { return it }
    val mask = Bitmap.createBitmap(width, height, Bitmap.Config.ALPHA_8)
    mask.density = Bitmap.DENSITY_NONE // drawn pixel for pixel
    GlyphPen(Canvas(mask), width, height, line).draw(code)
    masks.put(key, mask)
    return mask
  }

  companion object {
    fun drawn(code: Int): Boolean = code in 0x2500..0x259F || code in 0x2800..0x28FF || code in 0xE0B0..0xE0BF ||
      code in 0x23F4..0x23FA || code in 0x25E2..0x25E5 ||
      code in 0x1FB00..0x1FBAF && code != 0x1FB93 // unassigned
  }
}

/** Draws one character into a cell. Straight edges are on whole pixels; only slopes and curves are smoothed. */
private class GlyphPen(private val canvas: Canvas, private val w: Int, private val h: Int, private val light: Int) {
  private val fill = Paint(Paint.ANTI_ALIAS_FLAG).apply { color = Color.BLACK }

  private val heavy = 2 * light
  private val stroke = Paint(fill).apply {
    style = Paint.Style.STROKE
    strokeWidth = light.toFloat()
    strokeCap = Paint.Cap.SQUARE
    strokeMiter = 10f
  }

  // The light line through the middle; heavy and double lines are around it.
  private val left = (w - light) / 2
  private val right = left + light
  private val top = (h - light) / 2
  private val bottom = top + light
  private val heavyLeft = (w - heavy) / 2
  private val heavyRight = heavyLeft + heavy
  private val heavyTop = (h - heavy) / 2
  private val heavyBottom = heavyTop + heavy
  private val middleX = left + light / 2f
  private val middleY = top + light / 2f

  fun draw(code: Int) {
    when (code) {
      in 0x2504..0x250B -> dashes(if (code < 0x2508) 3 else 4, light * (1 + code % 2), vertical = code and 2 != 0, max(4, light))
      in 0x254C..0x254F -> (light * (1 + code % 2)).let { dashes(2, it, vertical = code and 2 != 0, it) }
      in 0x256D..0x2570 -> corner(right = code == 0x256D || code == 0x2570, down = code < 0x256F)
      in 0x2571..0x2573 -> {
        if (code != 0x2572) line(w.toFloat(), 0f, 0f, h.toFloat())
        if (code != 0x2571) line(0f, 0f, w.toFloat(), h.toFloat())
      }
      in 0x2500..0x257F -> box(BOXES[code - 0x2500])
      0x2580 -> eighths(0, 0, 8, 4)
      in 0x2581..0x2588 -> eighths(0, 0x2588 - code, 8, 8)
      in 0x2589..0x258F -> eighths(0, 0, 0x2590 - code, 8)
      0x2590 -> eighths(4, 0, 8, 8)
      in 0x2591..0x2593 -> shade(0, 0, 8, 8, code - 0x2590)
      0x2594 -> eighths(0, 0, 8, 1)
      0x2595 -> eighths(7, 0, 8, 8)
      in 0x25E2..0x25E5 -> polygon(CORNERS[code - 0x25E2])
      in 0x23F4..0x23FA -> media(code)
      in 0x2596..0x259F -> quadrants(QUADRANTS[code - 0x2596])
      in 0x2800..0x28FF -> braille(code - 0x2800)
      in 0xE0B0..0xE0B7 -> powerline(code - 0xE0B0)
      0xE0B8, 0xE0BA, 0xE0BC, 0xE0BE -> polygon(CORNERS[intArrayOf(1, 0, 2, 3)[(code - 0xE0B8) / 2]])
      0xE0B9, 0xE0BF -> draw(0x2572)
      0xE0BB, 0xE0BD -> draw(0x2571)
      else -> legacy(code)
    }
  }

  private fun legacy(code: Int) {
    when (code) {
      in 0x1FB00..0x1FB3B -> sextants(code - 0x1FB00 + 1)
      in 0x1FB3C..0x1FB6F -> polygon(WEDGES[code - 0x1FB3C])
      in 0x1FB70..0x1FB75 -> (code - 0x1FB6F).let { eighths(it, 0, it + 1, 8) }
      in 0x1FB76..0x1FB7B -> (code - 0x1FB75).let { eighths(0, it, 8, it + 1) }
      in EIGHTHS -> EIGHTHS.getValue(code).forEach { (l, t, r, b) -> eighths(l, t, r, b) }
      0x1FB82, 0x1FB83 -> eighths(0, 0, 8, code - 0x1FB80)
      in 0x1FB84..0x1FB86 -> eighths(0, 0, 8, code - 0x1FB7F)
      0x1FB87, 0x1FB88 -> eighths(0x1FB8D - code, 0, 8, 8)
      in 0x1FB89..0x1FB8B -> eighths(0x1FB8C - code, 0, 8, 8)
      0x1FB8C -> shade(0, 0, 4, 8)
      0x1FB8D -> shade(4, 0, 8, 8)
      0x1FB8E -> shade(0, 0, 8, 4)
      0x1FB8F -> shade(0, 4, 8, 8)
      0x1FB90 -> shade(0, 0, 8, 8)
      0x1FB91 -> { eighths(0, 0, 8, 4); shade(0, 4, 8, 8) }
      0x1FB92 -> { shade(0, 0, 8, 4); eighths(0, 4, 8, 8) }
      0x1FB94 -> { shade(0, 0, 4, 8); eighths(4, 0, 8, 8) }
      0x1FB98, 0x1FB99 -> for (step in -4..4) {
        val from = step * h / 4f
        if (code == 0x1FB98) line(0f, from, w.toFloat(), from + h) else line(w.toFloat(), from, 0f, from + h)
      }
      0x1FB9A -> polygon("002013 062613")
      0x1FB9B -> polygon("001306 202613")
      0x1FB9C -> polygon("002006", MEDIUM)
      0x1FB9D -> polygon("002026", MEDIUM)
      0x1FB9E -> polygon("202606", MEDIUM)
      0x1FB9F -> polygon("002606", MEDIUM)
      in 0x1FBA0..0x1FBAE -> DIAGONALS[code - 0x1FBA0].split('/').forEach(::polyline)
      0x1FBAF -> { box("0101"); rect(left, (h * 0.35f).roundToInt(), right, (h * 0.65f).roundToInt()) }
    }
  }

  private fun rect(l: Int, t: Int, r: Int, b: Int) = canvas.drawRect(l.toFloat(), t.toFloat(), r.toFloat(), b.toFloat(), fill)

  /** Where part [part] of [parts] begins and ends: two halves of an odd size overlap by a pixel and never leave one open. */
  private fun from(part: Int, parts: Int, size: Int) = size - ((parts - part) * size / parts.toFloat()).roundToInt()

  private fun to(part: Int, parts: Int, size: Int) = (part * size / parts.toFloat()).roundToInt()

  /** A part of the cell in eighths, never less than a pixel. */
  private fun eighths(l: Int, t: Int, r: Int, b: Int) {
    val x = min(from(l, 8, w), w - 1)
    val y = min(from(t, 8, h), h - 1)
    rect(x, y, max(x + 1, to(r, 8, w)), max(y + 1, to(b, 8, h)))
  }

  /** An even tint, [quarters] of the colour: dots would show a seam at every cell with an odd size. */
  private fun shade(l: Int, t: Int, r: Int, b: Int, quarters: Int = MEDIUM) {
    fill.alpha = quarters * 64
    eighths(l, t, r, b)
    fill.alpha = 255
  }

  private fun quadrants(filled: Int) {
    if (filled and 1 != 0) eighths(0, 0, 4, 4)
    if (filled and 2 != 0) eighths(4, 0, 8, 4)
    if (filled and 4 != 0) eighths(0, 4, 4, 8)
    if (filled and 8 != 0) eighths(4, 4, 8, 8)
  }

  /** Two columns of three. The left (21) and right (42) half are block elements, so the code points skip them. */
  private fun sextants(position: Int) {
    val filled = position + (if (position >= 21) 1 else 0) + (if (position >= 41) 1 else 0)
    for (bit in 0..5) {
      if (filled shr bit and 1 == 0) continue
      val column = bit % 2
      val row = bit / 2
      rect(from(column, 2, w), from(row, 3, h), to(column + 1, 2, w), to(row + 1, 3, h))
    }
  }

  /** Two columns of four dots, spread as evenly as whole pixels allow (Ghostty braille.zig). */
  private fun braille(dots: Int) {
    var size = min(w / 4, h / 8)
    var gapX = w / 4
    var gapY = h / 8
    var marginX = gapX / 2
    var marginY = gapY / 2
    var restX = w - 2 * marginX - gapX - 2 * size
    var restY = h - 2 * marginY - 3 * gapY - 4 * size
    if (restX >= 2 && restY >= 4 && size == 0) { size += 1; restX -= 2; restY -= 4 }
    if (restX >= 2 && marginX == 0) { marginX = 1; restX -= 2 }
    if (restY >= 2 && marginY == 0) { marginY = 1; restY -= 2 }
    if (restX >= 1) { gapX += 1; restX -= 1 }
    if (restY >= 3) { gapY += 1; restY -= 3 }
    if (restX >= 2) { marginX += 1; restX -= 2 }
    if (restY >= 2) { marginY += 1; restY -= 2 }
    if (restX >= 2 && restY >= 4) size += 1
    for (bit in 0..7) {
      if (dots shr bit and 1 == 0) continue
      // Dots 1-3 and 4-6 go down the two columns; 7 and 8 were added below them.
      val column = if (bit < 6) bit / 3 else bit - 6
      val row = if (bit < 6) bit % 3 else 3
      val x = marginX + column * (size + gapX)
      val y = marginY + row * (size + gapY)
      rect(x, y, x + size, y + size)
    }
  }

  /** Each dash with its gap, the left-over pixels in the first dashes (Ghostty box.zig dashHorizontal, dashVertical). */
  private fun dashes(count: Int, thickness: Int, vertical: Boolean, wanted: Int) {
    val length = if (vertical) h else w
    if (length < 2 * count) return box(if (vertical) "1010" else "0101")
    val gap = min(wanted, length / (2 * count))
    val dash = length / count - gap
    var start = if (vertical) 0 else gap / 2
    for (i in 0 until count) {
      val end = start + dash + (if (i < length % count) 1 else 0)
      if (vertical) (w - thickness).div(2).let { rect(it, start, it + thickness, end) }
      else (h - thickness).div(2).let { rect(start, it, end, it + thickness) }
      start = end + gap
    }
  }

  /** Four arms that end where the lines they meet do, so corners are filled and double lines stay open inside. */
  private fun box(arms: String) {
    val (up, rightArm, down, leftArm) = arms.toList()
    val upEnd = joint(up, down, leftArm, rightArm, top, bottom, heavyBottom, bottom + light)
    val downStart = joint(down, up, leftArm, rightArm, bottom, top, heavyTop, top - light)
    val leftEnd = joint(leftArm, rightArm, up, down, left, right, heavyRight, right + light)
    val rightStart = joint(rightArm, leftArm, up, down, right, left, heavyLeft, left - light)
    when (up) {
      NONE -> Unit
      HEAVY -> rect(heavyLeft, 0, heavyRight, upEnd)
      DOUBLE -> {
        rect(left - light, 0, left, if (leftArm == DOUBLE) top else upEnd)
        rect(right, 0, right + light, if (rightArm == DOUBLE) top else upEnd)
      }
      else -> rect(left, 0, right, upEnd)
    }
    when (down) {
      NONE -> Unit
      HEAVY -> rect(heavyLeft, downStart, heavyRight, h)
      DOUBLE -> {
        rect(left - light, if (leftArm == DOUBLE) bottom else downStart, left, h)
        rect(right, if (rightArm == DOUBLE) bottom else downStart, right + light, h)
      }
      else -> rect(left, downStart, right, h)
    }
    when (leftArm) {
      NONE -> Unit
      HEAVY -> rect(0, heavyTop, leftEnd, heavyBottom)
      DOUBLE -> {
        rect(0, top - light, if (up == DOUBLE) left else leftEnd, top)
        rect(0, bottom, if (down == DOUBLE) left else leftEnd, bottom + light)
      }
      else -> rect(0, top, leftEnd, bottom)
    }
    when (rightArm) {
      NONE -> Unit
      HEAVY -> rect(rightStart, heavyTop, w, heavyBottom)
      DOUBLE -> {
        rect(if (up == DOUBLE) right else rightStart, top - light, w, top)
        rect(if (down == DOUBLE) right else rightStart, bottom, w, bottom + light)
      }
      else -> rect(rightStart, top, w, bottom)
    }
  }

  /**
   * Where [arm] ends inside the cell: at the [near] or [far] side of a light crossing line, or at the far side of a
   * [heavy] or [double] one.
   */
  private fun joint(arm: Char, opposite: Char, side: Char, otherSide: Char, near: Int, far: Int, heavy: Int, double: Int): Int = when {
    side == HEAVY || otherSide == HEAVY -> heavy
    side != otherSide || arm == opposite -> if (side == DOUBLE || otherSide == DOUBLE) double else far
    side == NONE -> far
    else -> near
  }

  private fun line(fromX: Float, fromY: Float, toX: Float, toY: Float) = canvas.drawLine(fromX, fromY, toX, toY, stroke)

  private fun corner(right: Boolean, down: Boolean) {
    val edgeX = if (right) w.toFloat() else 0f
    val edgeY = if (down) h.toFloat() else 0f
    val radius = min(w, h) / 2f
    val x = if (right) radius else -radius
    val y = if (down) radius else -radius
    val path = Path()
    path.moveTo(middleX, edgeY)
    path.lineTo(middleX, middleY + y)
    path.cubicTo(middleX, middleY + y * ARC, middleX + x * ARC, middleY, middleX + x, middleY)
    path.lineTo(edgeX, middleY)
    canvas.drawPath(path, stroke)
  }

  private fun polygon(shapes: String, quarters: Int = 4) {
    val path = Path()
    for (shape in shapes.split(' ')) {
      shape.map(Char::digitToInt).chunked(2).forEachIndexed { i, (column, row) ->
        val x = (column * w / 2f).roundToInt().toFloat()
        val y = (row * h / 6f).roundToInt().toFloat()
        if (i == 0) path.moveTo(x, y) else path.lineTo(x, y)
      }
      path.close()
    }
    fill.alpha = min(255, quarters * 64)
    canvas.drawPath(path, fill)
    fill.alpha = 255
  }

  private fun polyline(points: String) {
    val path = Path()
    val columns = floatArrayOf(0f, middleX, w.toFloat())
    val rows = floatArrayOf(0f, middleY, h.toFloat())
    points.split(',').forEachIndexed { i, point ->
      val x = columns[point[0].digitToInt()]
      val y = rows[point[1].digitToInt()]
      if (i == 0) path.moveTo(x, y) else path.lineTo(x, y)
    }
    canvas.drawPath(path, stroke)
  }

  /** ⏴⏵⏶⏷⏸⏹⏺ in a square as wide as the cell, in the middle of the capitals. */
  private fun media(code: Int) {
    val margin = max(1, w / 12)
    val size = w - 2 * margin
    val top = (h * MEDIA_MIDDLE).roundToInt() - size / 2
    val l = margin.toFloat()
    val t = top.toFloat()
    val far = l + size
    val low = t + size
    val path = Path()
    when (code) {
      0x23F4 -> { path.moveTo(far, t); path.lineTo(far, low); path.lineTo(l, t + size / 2f) }
      0x23F5 -> { path.moveTo(l, t); path.lineTo(l, low); path.lineTo(far, t + size / 2f) }
      0x23F6 -> { path.moveTo(l, low); path.lineTo(far, low); path.lineTo(l + size / 2f, t) }
      0x23F7 -> { path.moveTo(l, t); path.lineTo(far, t); path.lineTo(l + size / 2f, low) }
      0x23F8 -> {
        val bar = max(1, size / 3)
        rect(margin, top, margin + bar, top + size)
        rect(margin + size - bar, top, margin + size, top + size)
      }
      0x23F9 -> rect(margin, top, margin + size, top + size)
      else -> path.addCircle(l + size / 2f, t + size / 2f, size / 2f, Path.Direction.CW)
    }
    canvas.drawPath(path, fill)
  }

  /** A triangle, its outline, a half circle and its outline, each pointing right and then left. */
  private fun powerline(index: Int) {
    if (index and 2 != 0) canvas.scale(-1f, 1f, w / 2f, 0f)
    val outline = index % 2 == 1
    val inset = if (outline) light / 2f else 0f
    val path = Path()
    if (index < 4) {
      // The outline's point is a mitre, which reaches past the line's own end.
      path.moveTo(0f, 0f)
      path.lineTo(w - 2 * inset, h / 2f)
      path.lineTo(0f, h.toFloat())
    } else {
      path.addArc(-w + inset, inset, w - inset, h - inset, -90f, 180f)
    }
    canvas.drawPath(path, if (outline) stroke else fill)
  }

  private companion object {
    const val MEDIUM = 2

    /** The middle of a capital letter from the cell's top: 1.02 em to the baseline less half of 0.73 em, of 1.32 em. */
    const val MEDIA_MIDDLE = 0.496f
  }
}
