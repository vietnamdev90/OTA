// Copyright 2017 The ChromiumOS Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

#ifndef SRC_LOGGING_H_
#define SRC_LOGGING_H_

// OTA Slot builds the codec without libchrome or glog.
#include <cerrno>
#include <iostream>
class OtaPuffLogLine {
 public:
  ~OtaPuffLogLine() { std::cerr << '\n'; }
  template <class T>
  std::ostream& operator<<(const T& value) { return std::cerr << value; }
};
#define LOG(level) OtaPuffLogLine()
#define PLOG(level) OtaPuffLogLine()
#define DVLOG(level) if constexpr (false) std::cerr
#ifndef TEMP_FAILURE_RETRY
#define TEMP_FAILURE_RETRY(expression) __extension__ ({ \
    decltype(expression) result; \
    do { result = (expression); } while (result == -1 && errno == EINTR); \
    result; \
  })
#endif

#define TEST_AND_RETURN_FALSE(_x)   \
  do {                              \
    if (!(_x)) {                    \
      LOG(ERROR) << #_x " failed."; \
      return false;                 \
    }                               \
  } while (0)

#define TEST_AND_RETURN_VALUE(_x, _v) \
  do {                                \
    if (!(_x)) {                      \
      LOG(ERROR) << #_x " failed.";   \
      return (_v);                    \
    }                                 \
  } while (0)

#endif  // SRC_LOGGING_H_
