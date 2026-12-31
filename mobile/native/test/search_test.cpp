// The app's search in slices (cpp/search_slice.h) on the app's own emulator library: a full scrollback takes several
// slices, output may arrive between them, and it finds what one long search finds. mobile/tool/test-terminal-resize.sh
// builds and runs it.
#include <cstdio>
#include <string>

#include "search_slice.h"

namespace {

int failures = 0;

void Equal(size_t got, size_t want, const char* what) {
  if (got == want) return;
  failures++;
  std::printf("FAIL %s: got %zu, want %zu\n", what, got, want);
}

constexpr int kLines = 20'000;

void Write(GhosttyTerminal terminal, const std::string& data) {
  ghostty_terminal_vt_write(terminal, reinterpret_cast<const uint8_t*>(data.data()), data.size());
}

GhosttySearch Start(GhosttyTerminal terminal, const std::string& needle) {
  GhosttySearch search = nullptr;
  ghostty_search_new(nullptr, &search, terminal);
  GhosttyString text{};
  text.ptr = reinterpret_cast<const uint8_t*>(needle.data());
  text.len = needle.size();
  ghostty_search_set(search, GHOSTTY_SEARCH_OPT_NEEDLE, &text);
  return search;
}

size_t Total(GhosttySearch search) {
  size_t total = 0;
  ghostty_search_get(search, GHOSTTY_SEARCH_DATA_TOTAL_MATCHES, &total);
  return total;
}

}  // namespace

int main() {
  GhosttyTerminal terminal = nullptr;
  ghostty_terminal_new(nullptr, &terminal, 80, 24);
  const size_t bytes = 64 * 1024 * 1024, lines = kLines;
  ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_SCROLLBACK_MAX_BYTES, &bytes);
  ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_SCROLLBACK_MAX_LINES, &lines);
  for (int i = 0; i < kLines - 100; i++) Write(terminal, "line " + std::to_string(i) + (i % 100 ? "\r\n" : " needle\r\n"));

  GhosttySearch whole = Start(terminal, "needle");
  ghostty_search_run(whole);
  Equal(Total(whole), (kLines - 100) / 100, "one long search");
  ghostty_search_free(whole);

  GhosttySearch sliced = Start(terminal, "needle");
  ghostty_search_feed(sliced);
  int slices = 1;
  // No time at all: the smallest slices there are. Output goes on between them.
  while (!SearchSlice(sliced, std::chrono::microseconds(0)) && slices < 1'000'000) {
    if (slices++ == 3) Write(terminal, "one more needle\r\n");
  }
  ghostty_search_feed(sliced);
  while (!SearchSlice(sliced, std::chrono::milliseconds(4))) {
  }
  Equal(slices > 3, true, "a full scrollback takes several slices");
  Equal(Total(sliced), (kLines - 100) / 100 + 1, "the search in slices");
  ghostty_search_free(sliced);
  ghostty_terminal_free(terminal);
  if (failures == 0) std::printf("search: ok, %d slices\n", slices);
  return failures ? 1 : 0;
}
