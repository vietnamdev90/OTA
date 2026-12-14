#ifndef OTA_SLOT_PUFF_CODEC_H
#define OTA_SLOT_PUFF_CODEC_H
#include <stddef.h>
#include <stdint.h>
#ifdef __cplusplus
extern "C" {
#endif
int ota_puff_convert(int puff, const uint8_t* input, size_t input_size,
                     uint8_t* output, size_t output_size, const uint64_t* spans,
                     size_t span_count);
#ifdef __cplusplus
}
#endif
#endif
