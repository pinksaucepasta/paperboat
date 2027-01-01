// Searching the scrollback in slices (tested by mobile/native/test/search_test.cpp), so that nobody waits for the terminal
// longer than one of them.
#pragma once

#include <chrono>

#include <ghostty/vt.h>

/** Goes on with a search that was fed once, for about `budget`. Returns true when it has seen the whole terminal. */
inline bool SearchSlice(GhosttySearch search, std::chrono::microseconds budget) {
  const auto until = std::chrono::steady_clock::now() + budget;
  do {
    GhosttySearchStatus status = GHOSTTY_SEARCH_STATUS_COMPLETE;
    if (ghostty_search_tick(search, &status) != GHOSTTY_SUCCESS || status == GHOSTTY_SEARCH_STATUS_COMPLETE) return true;
    if (status == GHOSTTY_SEARCH_STATUS_FEED_REQUIRED && ghostty_search_feed(search) != GHOSTTY_SUCCESS) return true;
  } while (std::chrono::steady_clock::now() < until);
  return false;
}
