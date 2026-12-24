// Adapted from T3 Code (MIT): apps/mobile/modules/t3-terminal/android/src/main/cpp/t3_terminal_jni.cpp
// Changes: JNI names follow cloud.paperboat.app.terminal, snapshot magic is "PBVT", and
// nativeModeEnabled / nativeScrollToBottom are new (bracketed paste, application cursor keys).
#include <jni.h>

#include <algorithm>
#include <cstdint>
#include <mutex>
#include <utility>
#include <vector>

#include <ghostty/vt.h>

#include "conpty_resize.h"

namespace {

constexpr uint32_t kSnapshotMagic = 0x54564250;  // "PBVT" in little endian.
constexpr uint16_t kSnapshotVersion = 1;
// Match Ghostty's default scrollback-limit.
constexpr size_t kMaxScrollbackBytes = 10'000'000;
// The most screen text one call hands to Kotlin (link scan).
constexpr size_t kMaxScreenTextBytes = 1'000'000;

enum CellFlag : uint16_t {
  kBold = 1 << 0,
  kItalic = 1 << 1,
  kFaint = 1 << 2,
  kInverse = 1 << 3,
  kInvisible = 1 << 4,
  kStrikethrough = 1 << 5,
  kOverline = 1 << 6,
  kUnderline = 1 << 7,
  kSelected = 1 << 8,
};

struct Session {
  GhosttyTerminal terminal = nullptr;
  GhosttyRenderState render_state = nullptr;
  GhosttyRenderStateRowIterator row_iterator = nullptr;
  GhosttyRenderStateRowCells row_cells = nullptr;
  std::vector<uint8_t> responses;
  GhosttySearch search = nullptr;
  ConptyView conpty;
  jint bells = 0;  // BEL characters the terminal saw since the last nativeTakeBells; guarded by mutex.
  std::mutex mutex;
};

class ByteWriter {
 public:
  explicit ByteWriter(size_t capacity) { bytes_.reserve(capacity); }

  void U8(uint8_t value) { bytes_.push_back(value); }

  void U16(uint16_t value) {
    U8(static_cast<uint8_t>(value));
    U8(static_cast<uint8_t>(value >> 8));
  }

  void U32(uint32_t value) {
    U16(static_cast<uint16_t>(value));
    U16(static_cast<uint16_t>(value >> 16));
  }

  void Bytes(const std::vector<uint8_t>& value) {
    bytes_.insert(bytes_.end(), value.begin(), value.end());
  }

  std::vector<uint8_t> Take() { return std::move(bytes_); }

 private:
  std::vector<uint8_t> bytes_;
};

Session* FromHandle(jlong handle) {
  return reinterpret_cast<Session*>(static_cast<intptr_t>(handle));
}

jbyteArray ToJavaBytes(JNIEnv* env, const std::vector<uint8_t>& bytes) {
  auto result = env->NewByteArray(static_cast<jsize>(bytes.size()));
  if (result != nullptr && !bytes.empty()) {
    env->SetByteArrayRegion(result, 0, static_cast<jsize>(bytes.size()),
                            reinterpret_cast<const jbyte*>(bytes.data()));
  }
  return result;
}

GhosttyColorRgb RgbFromArgb(jint color) {
  const auto value = static_cast<uint32_t>(color);
  return {
      .r = static_cast<uint8_t>(value >> 16),
      .g = static_cast<uint8_t>(value >> 8),
      .b = static_cast<uint8_t>(value),
  };
}

uint32_t ArgbFromRgb(GhosttyColorRgb color) {
  return 0xFF000000U | (static_cast<uint32_t>(color.r) << 16U) |
         (static_cast<uint32_t>(color.g) << 8U) | color.b;
}

GhosttyColorRgb Blend(GhosttyColorRgb foreground, GhosttyColorRgb background,
                      uint8_t foreground_weight) {
  const auto blend = [foreground_weight](uint8_t front, uint8_t back) {
    const uint16_t back_weight = 255 - foreground_weight;
    return static_cast<uint8_t>((front * foreground_weight + back * back_weight) / 255);
  };
  return {
      .r = blend(foreground.r, background.r),
      .g = blend(foreground.g, background.g),
      .b = blend(foreground.b, background.b),
  };
}

void AppendUtf8(std::vector<uint8_t>* output, uint32_t codepoint) {
  if (codepoint <= 0x7F) {
    output->push_back(static_cast<uint8_t>(codepoint));
  } else if (codepoint <= 0x7FF) {
    output->push_back(static_cast<uint8_t>(0xC0 | (codepoint >> 6)));
    output->push_back(static_cast<uint8_t>(0x80 | (codepoint & 0x3F)));
  } else if (codepoint <= 0xFFFF && !(codepoint >= 0xD800 && codepoint <= 0xDFFF)) {
    output->push_back(static_cast<uint8_t>(0xE0 | (codepoint >> 12)));
    output->push_back(static_cast<uint8_t>(0x80 | ((codepoint >> 6) & 0x3F)));
    output->push_back(static_cast<uint8_t>(0x80 | (codepoint & 0x3F)));
  } else if (codepoint <= 0x10FFFF) {
    output->push_back(static_cast<uint8_t>(0xF0 | (codepoint >> 18)));
    output->push_back(static_cast<uint8_t>(0x80 | ((codepoint >> 12) & 0x3F)));
    output->push_back(static_cast<uint8_t>(0x80 | ((codepoint >> 6) & 0x3F)));
    output->push_back(static_cast<uint8_t>(0x80 | (codepoint & 0x3F)));
  }
}

void OnWritePty(GhosttyTerminal, void* userdata, const uint8_t* data, size_t len) {
  auto* session = static_cast<Session*>(userdata);
  if (session == nullptr || data == nullptr || len == 0) return;
  session->responses.insert(session->responses.end(), data, data + len);
}

void OnBell(GhosttyTerminal, void* userdata) {
  auto* session = static_cast<Session*>(userdata);
  if (session != nullptr) session->bells++;
}

void ApplyTheme(Session* session, jint foreground, jint background, jint cursor,
                JNIEnv* env, jintArray palette_array) {
  auto foreground_rgb = RgbFromArgb(foreground);
  auto background_rgb = RgbFromArgb(background);
  auto cursor_rgb = RgbFromArgb(cursor);
  ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_COLOR_FOREGROUND,
                       &foreground_rgb);
  ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_COLOR_BACKGROUND,
                       &background_rgb);
  ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_COLOR_CURSOR, &cursor_rgb);

  if (palette_array == nullptr) return;
  const auto palette_length = env->GetArrayLength(palette_array);
  if (palette_length <= 0) return;

  GhosttyColorRgb palette[256];
  if (ghostty_terminal_get(session->terminal,
                           GHOSTTY_TERMINAL_DATA_COLOR_PALETTE_DEFAULT,
                           palette) != GHOSTTY_SUCCESS) {
    return;
  }

  const auto copied_length = std::min<jsize>(palette_length, 256);
  std::vector<jint> colors(static_cast<size_t>(copied_length));
  env->GetIntArrayRegion(palette_array, 0, copied_length, colors.data());
  for (jsize index = 0; index < copied_length; ++index) {
    palette[index] = RgbFromArgb(colors[index]);
  }
  ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_COLOR_PALETTE, palette);
}

void FreeSession(Session* session) {
  if (session == nullptr) return;
  ghostty_search_free(session->search);
  ghostty_render_state_row_cells_free(session->row_cells);
  ghostty_render_state_row_iterator_free(session->row_iterator);
  ghostty_render_state_free(session->render_state);
  ghostty_terminal_free(session->terminal);
  delete session;
}

std::vector<uint8_t> DrainResponses(Session* session) {
  std::vector<uint8_t> responses;
  responses.swap(session->responses);
  return responses;
}

bool ViewportGridRef(Session* session, jint x, jint y, GhosttyGridRef* out) {
  *out = GhosttyGridRef{};
  GhosttyPoint point{};
  point.tag = GHOSTTY_POINT_TAG_VIEWPORT;
  point.value.coordinate.x = static_cast<uint16_t>(std::max<jint>(x, 0));
  point.value.coordinate.y = static_cast<uint32_t>(std::max<jint>(y, 0));
  return ghostty_terminal_grid_ref(session->terminal, point, out) == GHOSTTY_SUCCESS;
}

uint16_t StyleFlags(const GhosttyStyle& style, bool selected) {
  uint16_t flags = 0;
  if (style.flags & GHOSTTY_STYLE_FLAG_BOLD) flags |= kBold;
  if (style.flags & GHOSTTY_STYLE_FLAG_ITALIC) flags |= kItalic;
  if (style.flags & GHOSTTY_STYLE_FLAG_FAINT) flags |= kFaint;
  if (style.flags & GHOSTTY_STYLE_FLAG_INVERSE) flags |= kInverse;
  if (style.flags & GHOSTTY_STYLE_FLAG_INVISIBLE) flags |= kInvisible;
  if (style.flags & GHOSTTY_STYLE_FLAG_STRIKETHROUGH) flags |= kStrikethrough;
  if (style.flags & GHOSTTY_STYLE_FLAG_OVERLINE) flags |= kOverline;
  if (style.flags & GHOSTTY_STYLE_UNDERLINE_MASK) flags |= kUnderline;
  if (selected) flags |= kSelected;
  return flags;
}

bool ScrolledUp(Session* session) {
  const auto bar =
      TerminalData<GhosttyTerminalScrollbar>(session->terminal, GHOSTTY_TERMINAL_DATA_SCROLLBAR);
  return bar.total - bar.len - bar.offset > static_cast<uint64_t>(session->conpty.shown);
}

// Which cells of the viewport hold a match, for marking them; empty without a search.
std::vector<bool> MatchedCells(Session* session, uint16_t cols, uint16_t rows) {
  std::vector<bool> marked;
  if (session->search == nullptr) return marked;
  ghostty_search_feed(session->search);
  GhosttySelectionBuffer found{};
  if (ghostty_search_get(session->search, GHOSTTY_SEARCH_DATA_VIEWPORT_MATCHES, &found) !=
          GHOSTTY_OUT_OF_SPACE ||
      found.len == 0) {
    return marked;
  }
  std::vector<GhosttySelection> matches(found.len);
  found.ptr = matches.data();
  found.cap = matches.size();
  if (ghostty_search_get(session->search, GHOSTTY_SEARCH_DATA_VIEWPORT_MATCHES, &found) !=
      GHOSTTY_SUCCESS) {
    return marked;
  }
  marked.resize(static_cast<size_t>(cols) * rows);
  for (size_t i = 0; i < found.len; ++i) {
    GhosttyPointCoordinate start{}, end{};
    if (ghostty_terminal_point_from_grid_ref(session->terminal, &matches[i].start,
                                             GHOSTTY_POINT_TAG_VIEWPORT, &start) != GHOSTTY_SUCCESS ||
        ghostty_terminal_point_from_grid_ref(session->terminal, &matches[i].end,
                                             GHOSTTY_POINT_TAG_VIEWPORT, &end) != GHOSTTY_SUCCESS) {
      continue;
    }
    const size_t last = static_cast<size_t>(end.y) * cols + end.x;
    for (size_t cell = static_cast<size_t>(start.y) * cols + start.x; cell <= last && cell < marked.size(); ++cell) {
      marked[cell] = true;
    }
  }
  return marked;
}

}  // namespace

extern "C" JNIEXPORT jlong JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeCreate(
    JNIEnv* env, jclass, jint cols, jint rows, jint cell_width, jint cell_height,
    jint foreground, jint background, jint cursor, jintArray palette) {
  auto* session = new Session();
  const auto terminal_cols = static_cast<uint16_t>(std::clamp(cols, 1, 65535));
  const auto terminal_rows = static_cast<uint16_t>(std::clamp(rows, 1, 65535));
  const size_t max_scrollback = kMaxScrollbackBytes;
  if (ghostty_terminal_new(nullptr, &session->terminal, terminal_cols, terminal_rows) !=
          GHOSTTY_SUCCESS ||
      ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_SCROLLBACK_MAX_BYTES,
                           &max_scrollback) != GHOSTTY_SUCCESS ||
      ghostty_render_state_new(nullptr, &session->render_state) != GHOSTTY_SUCCESS ||
      ghostty_render_state_row_iterator_new(nullptr, &session->row_iterator) != GHOSTTY_SUCCESS ||
      ghostty_render_state_row_cells_new(nullptr, &session->row_cells) != GHOSTTY_SUCCESS) {
    FreeSession(session);
    return 0;
  }

  ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_USERDATA, session);
  ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_WRITE_PTY,
                       reinterpret_cast<const void*>(OnWritePty));
  ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_BELL,
                       reinterpret_cast<const void*>(OnBell));
  ApplyTheme(session, foreground, background, cursor, env, palette);
  ghostty_terminal_resize(session->terminal, terminal_cols, terminal_rows,
                          static_cast<uint32_t>(std::max(cell_width, 1)),
                          static_cast<uint32_t>(std::max(cell_height, 1)));
  return static_cast<jlong>(reinterpret_cast<intptr_t>(session));
}

extern "C" JNIEXPORT void JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeDestroy(JNIEnv*, jclass, jlong handle) {
  FreeSession(FromHandle(handle));
}

extern "C" JNIEXPORT jbyteArray JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeFeed(JNIEnv* env, jclass, jlong handle,
                                                       jbyteArray data) {
  auto* session = FromHandle(handle);
  if (session == nullptr || data == nullptr) return env->NewByteArray(0);
  std::lock_guard<std::mutex> lock(session->mutex);
  const auto length = env->GetArrayLength(data);
  std::vector<uint8_t> bytes(static_cast<size_t>(length));
  if (length > 0) {
    env->GetByteArrayRegion(data, 0, length, reinterpret_cast<jbyte*>(bytes.data()));
    ghostty_terminal_vt_write(session->terminal, bytes.data(), bytes.size());
    ShowLifted(session->terminal, &session->conpty);
  }
  return ToJavaBytes(env, DrainResponses(session));
}

// How many BELs the terminal saw since the last call.
extern "C" JNIEXPORT jint JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeTakeBells(JNIEnv*, jclass, jlong handle) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return 0;
  std::lock_guard<std::mutex> lock(session->mutex);
  const jint bells = session->bells;
  session->bells = 0;
  return bells;
}

extern "C" JNIEXPORT jbyteArray JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeResize(
    JNIEnv* env, jclass, jlong handle, jint cols, jint rows, jint cell_width, jint cell_height) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return env->NewByteArray(0);
  std::lock_guard<std::mutex> lock(session->mutex);
  ResizeTerminal(session->terminal, &session->conpty,
                 static_cast<uint16_t>(std::clamp(cols, 1, 65535)),
                 static_cast<uint16_t>(std::clamp(rows, 1, 65535)),
                 static_cast<uint32_t>(std::max(cell_width, 1)),
                 static_cast<uint32_t>(std::max(cell_height, 1)));
  return ToJavaBytes(env, DrainResponses(session));
}

extern "C" JNIEXPORT void JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeScroll(JNIEnv*, jclass, jlong handle,
                                                         jint rows) {
  auto* session = FromHandle(handle);
  if (session == nullptr || rows == 0) return;
  std::lock_guard<std::mutex> lock(session->mutex);
  GhosttyTerminalScrollViewport scroll = {
      .tag = GHOSTTY_TERMINAL_SCROLL_VIEWPORT_DELTA,
      .value = {.delta = rows},
  };
  ghostty_terminal_scroll_viewport(session->terminal, scroll);
  NoteScroll(session->terminal, &session->conpty);
}

extern "C" JNIEXPORT jboolean JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeScrolledUp(JNIEnv*, jclass, jlong handle) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return JNI_FALSE;
  std::lock_guard<std::mutex> lock(session->mutex);
  return ScrolledUp(session) ? JNI_TRUE : JNI_FALSE;
}

extern "C" JNIEXPORT void JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeKeepScrollback(JNIEnv*, jclass, jlong handle,
                                                                   jint lines, jint bytes) {
  auto* session = FromHandle(handle);
  if (session == nullptr || lines < 0 || bytes < 0) return;
  std::lock_guard<std::mutex> lock(session->mutex);
  const size_t max_lines = static_cast<size_t>(lines);
  const size_t max_bytes = static_cast<size_t>(bytes);
  ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_SCROLLBACK_MAX_BYTES, &max_bytes);
  ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_SCROLLBACK_MAX_LINES, &max_lines);
}

extern "C" JNIEXPORT jintArray JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeSearch(JNIEnv* env, jclass, jlong handle,
                                                           jbyteArray needle, jint step) {
  jint found[2] = {0, -1};
  auto* session = FromHandle(handle);
  if (session != nullptr && needle != nullptr) {
    std::lock_guard<std::mutex> lock(session->mutex);
    std::vector<uint8_t> bytes(static_cast<size_t>(env->GetArrayLength(needle)));
    env->GetByteArrayRegion(needle, 0, static_cast<jsize>(bytes.size()),
                            reinterpret_cast<jbyte*>(bytes.data()));
    ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_SELECTION, nullptr);
    if (bytes.empty()) {
      ghostty_search_free(session->search);
      session->search = nullptr;
    } else if (session->search != nullptr ||
               ghostty_search_new(nullptr, &session->search, session->terminal) == GHOSTTY_SUCCESS) {
      GhosttyString text{};
      text.ptr = bytes.data();
      text.len = bytes.size();
      ghostty_search_set(session->search, GHOSTTY_SEARCH_OPT_NEEDLE, &text);
      // shortcut: the whole scrollback (20,000 lines) is searched in one go on the calling thread; upgrade to
      // ticking it in slices off the main thread if typing in the field stutters.
      ghostty_search_run(session->search);
      if (step < 0) {
        ghostty_search_select_prev(session->search);
      } else {
        // A needle that did not change keeps its marked match, so step 0 marks the newest only the first time.
        size_t index = 0;
        if (step > 0 || ghostty_search_get(session->search, GHOSTTY_SEARCH_DATA_SELECTED_INDEX, &index) !=
                            GHOSTTY_SUCCESS) {
          ghostty_search_select_next(session->search);
        }
      }
      size_t total = 0, index = 0;
      ghostty_search_get(session->search, GHOSTTY_SEARCH_DATA_TOTAL_MATCHES, &total);
      found[0] = static_cast<jint>(total);
      GhosttySelection match{};
      if (ghostty_search_get(session->search, GHOSTTY_SEARCH_DATA_SELECTED_INDEX, &index) == GHOSTTY_SUCCESS &&
          ghostty_search_get(session->search, GHOSTTY_SEARCH_DATA_SELECTED_MATCH, &match) == GHOSTTY_SUCCESS) {
        found[1] = static_cast<jint>(index);
        ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_SELECTION, &match);
      }
      NoteScroll(session->terminal, &session->conpty);
    }
  }
  auto result = env->NewIntArray(2);
  if (result != nullptr) env->SetIntArrayRegion(result, 0, 2, found);
  return result;
}

// The machine runs Windows: its ConPTY cannot take rows back out of scrollback (conpty_resize.h).
extern "C" JNIEXPORT void JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeSetConpty(JNIEnv*, jclass, jlong handle) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return;
  std::lock_guard<std::mutex> lock(session->mutex);
  UseConpty(session->terminal, &session->conpty);
}

extern "C" JNIEXPORT void JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeSetTheme(
    JNIEnv* env, jclass, jlong handle, jint foreground, jint background, jint cursor,
    jintArray palette) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return;
  std::lock_guard<std::mutex> lock(session->mutex);
  ApplyTheme(session, foreground, background, cursor, env, palette);
}

extern "C" JNIEXPORT jboolean JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeSelectWordAt(JNIEnv*, jclass,
                                                               jlong handle, jint x,
                                                               jint y) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return JNI_FALSE;
  std::lock_guard<std::mutex> lock(session->mutex);
  GhosttyTerminalSelectWordOptions options{};
  options.size = sizeof(options);
  if (!ViewportGridRef(session, x, y, &options.ref)) return JNI_FALSE;
  GhosttySelection selection{};
  if (ghostty_terminal_select_word(session->terminal, &options, &selection) !=
      GHOSTTY_SUCCESS) {
    return JNI_FALSE;
  }
  return ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_SELECTION,
                              &selection) == GHOSTTY_SUCCESS
             ? JNI_TRUE
             : JNI_FALSE;
}

extern "C" JNIEXPORT void JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeExtendSelection(
    JNIEnv*, jclass, jlong handle, jint anchor_x, jint anchor_y, jint x, jint y) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return;
  std::lock_guard<std::mutex> lock(session->mutex);
  GhosttySelection selection{};
  if (!ViewportGridRef(session, anchor_x, anchor_y, &selection.start)) return;
  if (!ViewportGridRef(session, x, y, &selection.end)) return;
  ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_SELECTION, &selection);
}

extern "C" JNIEXPORT jboolean JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeSelectAll(JNIEnv*, jclass,
                                                            jlong handle) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return JNI_FALSE;
  std::lock_guard<std::mutex> lock(session->mutex);
  GhosttySelection selection{};
  if (ghostty_terminal_select_all(session->terminal, &selection) != GHOSTTY_SUCCESS) {
    return JNI_FALSE;
  }
  return ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_SELECTION,
                              &selection) == GHOSTTY_SUCCESS
             ? JNI_TRUE
             : JNI_FALSE;
}

extern "C" JNIEXPORT void JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeClearSelection(JNIEnv*, jclass,
                                                                 jlong handle) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return;
  std::lock_guard<std::mutex> lock(session->mutex);
  ghostty_terminal_set(session->terminal, GHOSTTY_TERMINAL_OPT_SELECTION, nullptr);
}

// Returns the active selection as UTF-8 bytes (soft-wrapped lines unwrapped,
// trailing whitespace trimmed), or null when there is no selection.
extern "C" JNIEXPORT jbyteArray JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeGetSelectionText(JNIEnv* env, jclass,
                                                                   jlong handle) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return nullptr;
  std::lock_guard<std::mutex> lock(session->mutex);
  GhosttySelection selection{};
  if (ghostty_terminal_get(session->terminal, GHOSTTY_TERMINAL_DATA_SELECTION, &selection) !=
      GHOSTTY_SUCCESS) {
    return nullptr;
  }
  GhosttyFormatter formatter = nullptr;
  if (ghostty_formatter_terminal_new(nullptr, &formatter, session->terminal) !=
      GHOSTTY_SUCCESS) {
    return nullptr;
  }
  const bool unwrap = true;
  uint8_t* bytes = nullptr;
  size_t len = 0;
  const auto result_code =
      ghostty_formatter_set(formatter, GHOSTTY_FORMATTER_OPT_SELECTION, &selection) ==
                  GHOSTTY_SUCCESS &&
              ghostty_formatter_set(formatter, GHOSTTY_FORMATTER_OPT_UNWRAP, &unwrap) ==
                  GHOSTTY_SUCCESS
          ? ghostty_formatter_format_alloc(formatter, nullptr, &bytes, &len)
          : GHOSTTY_INVALID_VALUE;
  ghostty_formatter_free(formatter);
  if (result_code != GHOSTTY_SUCCESS || bytes == nullptr) return nullptr;
  auto result = env->NewByteArray(static_cast<jsize>(len));
  if (result != nullptr && len > 0) {
    env->SetByteArrayRegion(result, 0, static_cast<jsize>(len),
                            reinterpret_cast<const jbyte*>(bytes));
  }
  ghostty_free(nullptr, bytes, len);
  return result;
}

// The whole screen, scrollback included, as UTF-8 (soft-wrapped lines unwrapped, trailing whitespace
// trimmed). Only the last kMaxScreenTextBytes are returned, cut on a character boundary.
extern "C" JNIEXPORT jbyteArray JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeScreenText(JNIEnv* env, jclass,
                                                             jlong handle) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return nullptr;
  std::lock_guard<std::mutex> lock(session->mutex);
  GhosttyFormatter formatter = nullptr;
  if (ghostty_formatter_terminal_new(nullptr, &formatter, session->terminal) !=
      GHOSTTY_SUCCESS) {
    return nullptr;
  }
  const bool unwrap = true;
  uint8_t* bytes = nullptr;
  size_t len = 0;
  const auto result_code =
      ghostty_formatter_set(formatter, GHOSTTY_FORMATTER_OPT_UNWRAP, &unwrap) == GHOSTTY_SUCCESS
          ? ghostty_formatter_format_alloc(formatter, nullptr, &bytes, &len)
          : GHOSTTY_INVALID_VALUE;
  ghostty_formatter_free(formatter);
  if (result_code != GHOSTTY_SUCCESS || bytes == nullptr) return nullptr;
  size_t start = len > kMaxScreenTextBytes ? len - kMaxScreenTextBytes : 0;
  while (start < len && (bytes[start] & 0xC0) == 0x80) start++;
  const size_t kept = len - start;
  auto result = env->NewByteArray(static_cast<jsize>(kept));
  if (result != nullptr && kept > 0) {
    env->SetByteArrayRegion(result, 0, static_cast<jsize>(kept),
                            reinterpret_cast<const jbyte*>(bytes + start));
  }
  ghostty_free(nullptr, bytes, len);
  return result;
}

extern "C" JNIEXPORT jbyteArray JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeSnapshot(JNIEnv* env, jclass,
                                                           jlong handle) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return env->NewByteArray(0);
  std::lock_guard<std::mutex> lock(session->mutex);

  if (ghostty_render_state_update(session->render_state, session->terminal) != GHOSTTY_SUCCESS) {
    return env->NewByteArray(0);
  }

  uint16_t cols = 0;
  uint16_t rows = 0;
  bool cursor_visible = false;
  bool cursor_in_viewport = false;
  bool cursor_blinking = false;
  uint16_t cursor_x = 0xFFFF;
  uint16_t cursor_y = 0xFFFF;
  GhosttyCursorStyle cursor_style = GHOSTTY_CURSOR_STYLE_BLOCK;
  ghostty_render_state_get(session->render_state, GHOSTTY_RENDER_STATE_DATA_COLS, &cols);
  ghostty_render_state_get(session->render_state, GHOSTTY_RENDER_STATE_DATA_ROWS, &rows);
  ghostty_render_state_get(session->render_state, GHOSTTY_RENDER_STATE_DATA_CURSOR_VISIBLE,
                           &cursor_visible);
  ghostty_render_state_get(session->render_state,
                           GHOSTTY_RENDER_STATE_DATA_CURSOR_VIEWPORT_HAS_VALUE,
                           &cursor_in_viewport);
  ghostty_render_state_get(session->render_state, GHOSTTY_RENDER_STATE_DATA_CURSOR_BLINKING,
                           &cursor_blinking);
  ghostty_render_state_get(session->render_state,
                           GHOSTTY_RENDER_STATE_DATA_CURSOR_VISUAL_STYLE, &cursor_style);
  if (cursor_in_viewport) {
    ghostty_render_state_get(session->render_state,
                             GHOSTTY_RENDER_STATE_DATA_CURSOR_VIEWPORT_X, &cursor_x);
    ghostty_render_state_get(session->render_state,
                             GHOSTTY_RENDER_STATE_DATA_CURSOR_VIEWPORT_Y, &cursor_y);
  }

  auto colors = GHOSTTY_INIT_SIZED(GhosttyRenderStateColors);
  if (ghostty_render_state_get(session->render_state, GHOSTTY_RENDER_STATE_DATA_COLORS,
                               &colors) != GHOSTTY_SUCCESS) {
    return env->NewByteArray(0);
  }
  const auto cursor_color = colors.cursor_has_value ? colors.cursor : colors.foreground;

  ByteWriter writer(32 + static_cast<size_t>(cols) * rows * 14);
  writer.U32(kSnapshotMagic);
  writer.U16(kSnapshotVersion);
  writer.U16(cols);
  writer.U16(rows);
  writer.U16(cursor_x);
  writer.U16(cursor_y);
  writer.U8(cursor_visible && cursor_in_viewport ? 1 : 0);
  writer.U8(static_cast<uint8_t>(cursor_style));
  writer.U8(cursor_blinking ? 1 : 0);
  writer.U8(ScrolledUp(session) ? 1 : 0);
  writer.U32(ArgbFromRgb(colors.foreground));
  writer.U32(ArgbFromRgb(colors.background));
  writer.U32(ArgbFromRgb(cursor_color));

  if (ghostty_render_state_get(session->render_state,
                               GHOSTTY_RENDER_STATE_DATA_ROW_ITERATOR,
                               &session->row_iterator) != GHOSTTY_SUCCESS) {
    return env->NewByteArray(0);
  }

  const std::vector<bool> matched = MatchedCells(session, cols, rows);
  uint16_t written_rows = 0;
  while (written_rows < rows &&
         ghostty_render_state_row_iterator_next(session->row_iterator)) {
    if (ghostty_render_state_row_get(session->row_iterator,
                                     GHOSTTY_RENDER_STATE_ROW_DATA_CELLS,
                                     &session->row_cells) != GHOSTTY_SUCCESS) {
      break;
    }

    uint16_t written_cols = 0;
    while (written_cols < cols && ghostty_render_state_row_cells_next(session->row_cells)) {
      GhosttyStyle style{};
      bool selected = false;
      GhosttyColorRgb foreground = colors.foreground;
      GhosttyColorRgb background = colors.background;
      ghostty_render_state_row_cells_get(session->row_cells,
                                         GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_STYLE,
                                         &style);
      ghostty_render_state_row_cells_get(session->row_cells,
                                         GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_SELECTED,
                                         &selected);
      ghostty_render_state_row_cells_get(session->row_cells,
                                         GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_FG_COLOR,
                                         &foreground);
      ghostty_render_state_row_cells_get(session->row_cells,
                                         GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_BG_COLOR,
                                         &background);
      if (style.flags & GHOSTTY_STYLE_FLAG_INVERSE) std::swap(foreground, background);
      if (style.flags & GHOSTTY_STYLE_FLAG_FAINT) foreground = Blend(foreground, background, 128);

      uint32_t grapheme_count = 0;
      ghostty_render_state_row_cells_get(
          session->row_cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_GRAPHEMES_LEN,
          &grapheme_count);
      std::vector<uint8_t> utf8;
      if (grapheme_count > 0) {
        std::vector<uint32_t> codepoints(grapheme_count);
        GhosttyCodepointBuffer buffer{};
        buffer.ptr = codepoints.data();
        buffer.cap = codepoints.size();
        if (ghostty_render_state_row_cells_get(
                session->row_cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_GRAPHEMES_BUF,
                &buffer) == GHOSTTY_SUCCESS) {
          utf8.reserve(grapheme_count * 4);
          for (const auto codepoint : codepoints) AppendUtf8(&utf8, codepoint);
        }
      }

      const auto text_length = static_cast<uint16_t>(std::min<size_t>(utf8.size(), 65535));
      writer.U32(ArgbFromRgb(foreground));
      writer.U32(ArgbFromRgb(background));
      // The marked match is the selection; the other matches are underlined.
      const size_t cell = static_cast<size_t>(written_rows) * cols + written_cols;
      const bool match = cell < matched.size() && matched[cell];
      writer.U16(StyleFlags(style, selected) | (match ? kUnderline : 0));
      writer.U16(text_length);
      if (text_length != utf8.size()) utf8.resize(text_length);
      writer.Bytes(utf8);
      ++written_cols;
    }

    while (written_cols++ < cols) {
      writer.U32(ArgbFromRgb(colors.foreground));
      writer.U32(ArgbFromRgb(colors.background));
      writer.U16(0);
      writer.U16(0);
    }
    ++written_rows;
  }

  while (written_rows++ < rows) {
    for (uint16_t column = 0; column < cols; ++column) {
      writer.U32(ArgbFromRgb(colors.foreground));
      writer.U32(ArgbFromRgb(colors.background));
      writer.U16(0);
      writer.U16(0);
    }
  }

  return ToJavaBytes(env, writer.Take());
}

// Mode ids shared with GhosttyBridge.kt: 1 = application cursor keys, 2 = bracketed paste, 3 = synchronized output.
extern "C" JNIEXPORT jboolean JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeModeEnabled(JNIEnv*, jclass, jlong handle,
                                                                   jint mode) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return JNI_FALSE;
  GhosttyTerminalModeConfig config{};
  switch (mode) {
    case 1:
      config.mode = GHOSTTY_MODE_CURSOR_KEYS;
      break;
    case 2:
      config.mode = GHOSTTY_MODE_BRACKETED_PASTE;
      break;
    case 3:
      config.mode = GHOSTTY_MODE_SYNCHRONIZED_OUTPUT;
      break;
    default:
      return JNI_FALSE;
  }
  std::lock_guard<std::mutex> lock(session->mutex);
  if (ghostty_terminal_get(session->terminal, GHOSTTY_TERMINAL_DATA_MODE, &config) !=
      GHOSTTY_SUCCESS) {
    return JNI_FALSE;
  }
  return config.value ? JNI_TRUE : JNI_FALSE;
}

extern "C" JNIEXPORT void JNICALL
Java_cloud_paperboat_app_terminal_GhosttyBridge_nativeScrollToBottom(JNIEnv*, jclass,
                                                                      jlong handle) {
  auto* session = FromHandle(handle);
  if (session == nullptr) return;
  std::lock_guard<std::mutex> lock(session->mutex);
  GhosttyTerminalScrollViewport scroll = {
      .tag = GHOSTTY_TERMINAL_SCROLL_VIEWPORT_BOTTOM,
      .value = {.delta = 0},
  };
  ghostty_terminal_scroll_viewport(session->terminal, scroll);
  NoteScroll(session->terminal, &session->conpty);
}
