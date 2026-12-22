// Replays what ConPTY printed on Windows Server 2025 while its size changed as a phone's keyboard changes it, through
// the app's own emulator library and resize code. mobile/tool/test-terminal-resize.sh builds and runs it.
#include <cstdio>
#include <fstream>
#include <functional>
#include <map>
#include <sstream>
#include <string>

#include "conpty_resize.h"

namespace {

int failures = 0;

void Check(bool ok, const std::string& what) {
  if (ok) return;
  failures++;
  std::printf("FAIL %s\n", what.c_str());
}

struct Term {
  GhosttyTerminal terminal = nullptr;
  ConptyView view;

  explicit Term(bool conpty) {
    ghostty_terminal_new(nullptr, &terminal, 47, 30);
    const size_t scrollback = 10'000'000;
    ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_SCROLLBACK_MAX_BYTES, &scrollback);
    if (conpty) UseConpty(terminal, &view);
  }
  ~Term() { ghostty_terminal_free(terminal); }

  void Write(const std::string& data) {
    ghostty_terminal_vt_write(terminal, reinterpret_cast<const uint8_t*>(data.data()), data.size());
    ShowLifted(terminal, &view);
  }
  void Resize(int cols, int rows) { ResizeTerminal(terminal, &view, cols, rows, 10, 20); }
  void Scroll(int rows) {
    GhosttyTerminalScrollViewport scroll = {.tag = GHOSTTY_TERMINAL_SCROLL_VIEWPORT_DELTA, .value = {.delta = rows}};
    ghostty_terminal_scroll_viewport(terminal, scroll);
    NoteScroll(terminal, &view);
  }

  std::string Text(GhosttyPointTag tag, uint32_t from, uint32_t count) {
    std::string out;
    const auto cols = TerminalData<uint16_t>(terminal, GHOSTTY_TERMINAL_DATA_COLS);
    for (uint32_t y = from; y < from + count; y++) {
      std::string line;
      for (uint16_t x = 0; x < cols; x++) {
        GhosttyPoint point{};
        point.tag = tag;
        point.value.coordinate.x = x;
        point.value.coordinate.y = y;
        GhosttyGridRef ref{};
        GhosttyCell cell{};
        uint32_t code = 0;
        if (ghostty_terminal_grid_ref(terminal, point, &ref) == GHOSTTY_SUCCESS &&
            ghostty_grid_ref_cell(&ref, &cell) == GHOSTTY_SUCCESS) {
          ghostty_cell_get(cell, GHOSTTY_CELL_DATA_CODEPOINT, &code);
        }
        line += code >= 32 && code < 127 ? static_cast<char>(code) : ' ';
      }
      line.erase(line.find_last_not_of(' ') + 1);
      out += line + "\n";
    }
    return out;
  }
  // What the phone shows.
  std::string Shown() { return Text(GHOSTTY_POINT_TAG_VIEWPORT, 0, TerminalData<uint16_t>(terminal, GHOSTTY_TERMINAL_DATA_ROWS)); }
  // Everything that can be scrolled to: how often each "line N" is there.
  std::map<std::string, int> Lines() {
    std::map<std::string, int> found;
    std::istringstream all(Text(GHOSTTY_POINT_TAG_SCREEN, 0, TerminalData<size_t>(terminal, GHOSTTY_TERMINAL_DATA_TOTAL_ROWS)));
    for (std::string line; std::getline(all, line);) {
      if (line.rfind("line ", 0) == 0) found[line]++;
    }
    return found;
  }
};

// Runs a recording; `at` sees the terminal before each step, with the step's name.
void Replay(Term& term, const std::string& path, const std::function<void(const std::string&)>& at) {
  std::ifstream file(path);
  Check(file.good(), "open " + path);
  bool first = true;
  for (std::string line; std::getline(file, line);) {
    std::istringstream words(line);
    std::string kind, value;
    words >> kind;
    if (kind == "note") {
      words >> value;
      at(value);
    } else if (kind == "size") {
      int cols = 0, rows = 0;
      words >> cols >> rows;
      if (!first) term.Resize(cols, rows);
      first = false;
    } else {
      words >> value;
      std::string data;
      for (size_t i = 0; i + 1 < value.size(); i += 2) data += static_cast<char>(std::stoi(value.substr(i, 2), nullptr, 16));
      term.Write(data);
    }
  }
  at("end");
}

void CheckAllLines(Term& term, size_t count, const std::string& where) {
  const auto lines = term.Lines();
  Check(lines.size() == count, where + ": " + std::to_string(lines.size()) + " of " + std::to_string(count) + " lines left");
  for (const auto& [line, times] : lines) Check(times == 1, where + ": \"" + line + "\" is there " + std::to_string(times) + " times");
}

// Closing the keyboard (or turning the phone back) shows the screen from before, with every line once.
void Closing(const std::string& dir, const std::string& name, size_t lines, const std::string& open, const std::string& after) {
  Term term(true);
  std::string before;
  bool closed = false;
  Replay(term, dir + "/" + name + ".txt", [&](const std::string& step) {
    if (step == open && before.empty()) before = term.Shown();
    if (step == after && !closed) {
      closed = true;
      Check(term.Shown() == before, name + ": the screen after closing differs\n--- before\n" + before + "--- after\n" + term.Shown());
      const std::string top = term.Shown();
      term.Scroll(-5);
      Check(term.Shown() != top || lines < 30, name + ": cannot scroll up");
      term.Scroll(5);
      Check(term.Shown() == top, name + ": scrolling back does not return to the prompt");
    }
    if (step != "many" && step != "slide") CheckAllLines(term, lines, name + " before " + step);
  });
}

}  // namespace

int main(int argc, char** argv) {
  const std::string dir = argc > 1 ? argv[1] : ".";
  Closing(dir, "powershell-many", 60, "shrink", "echo");
  Closing(dir, "powershell-mid", 18, "shrink", "echo");
  Closing(dir, "powershell-slide", 60, "slide", "echo");
  Closing(dir, "cmd-rotate", 60, "rotate", "echo");
  {
    // Ctrl+L after closing: a clean screen, not the old lines above the prompt.
    Term term(true);
    Replay(term, dir + "/powershell-ctrlL.txt", [&](const std::string& step) {
      if (step == "echo3") Check(term.Shown().rfind("PS C:", 0) == 0, "ctrl+l: the prompt is not at the top\n" + term.Shown());
    });
  }
  {
    // A full-screen program is redrawn at each size and the shell's screen is not touched by it.
    Term term(true);
    std::string before;
    Replay(term, dir + "/vim.txt", [&](const std::string& step) {
      if (step == "shrink") before = term.Shown();
      if (step == "quit") Check(term.Shown() == before, "vim: the screen after closing differs\n--- before\n" + before + "--- after\n" + term.Shown());
    });
  }
  {
    // Another machine's screen pulls its rows back, as before.
    Term term(false);
    std::string text;
    for (int i = 1; i <= 60; i++) text += "line " + std::to_string(i) + "\r\n";
    term.Write(text + "$ ");
    const std::string before = term.Shown();
    for (int rows = 28; rows >= 13; rows -= 3) term.Resize(47, rows);
    for (int rows = 13; rows <= 30; rows++) term.Resize(47, rows);
    Check(term.Shown() == before, "unix: the screen after closing differs");
    CheckAllLines(term, 60, "unix");
  }
  std::printf(failures == 0 ? "ok\n" : "%d failures\n", failures);
  return failures == 0 ? 0 : 1;
}
