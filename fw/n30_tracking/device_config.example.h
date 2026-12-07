#pragma once

#include <stdint.h>

constexpr uint32_t kAccount = 0;   // User account ID assigned to the resource.
constexpr uint32_t kWorkspace = 0; // Workspace ID assigned to the resource.

// Match the receiving Node's low-speed radio settings.
constexpr float kFrequencyMHz = 925.750;
constexpr float kBandwidthKHz = 250.0;
constexpr uint8_t kSpreadingFactor = 8;
constexpr bool kLowDataRateOptimize = false;
