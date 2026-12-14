#include "codec.h"
#include <cstring>
#include <memory>
#include <vector>
#include "puffin/src/puffin_stream.h"

namespace {
class BufferStream final : public puffin::StreamInterface {
public:
  BufferStream(const uint8_t* data, uint8_t* output, size_t size,
               size_t* written)
      : data_(data), output_(output), size_(size), written_(written) {}

  bool GetSize(uint64_t* size) const override {
    *size = size_;
    return true;
  }

  bool GetOffset(uint64_t* offset) const override {
    *offset = position_;
    return true;
  }

  bool Seek(uint64_t offset) override {
    if (offset > size_) return false;
    position_ = offset;
    return true;
  }

  bool Read(void* data, size_t len) override {
    if (data_ == nullptr || len > size_ - position_) return false;
    if (len) std::memcpy(data, data_ + position_, len);
    position_ += len;
    return true;
  }

  bool Write(const void* data, size_t len) override {
    if (output_ == nullptr || len > size_ - position_) return false;
    if (len) std::memcpy(output_ + position_, data, len);
    position_ += len;
    *written_ = position_;
    return true;
  }

  bool Close() override { return true; }

private:
  const uint8_t* data_;
  uint8_t* output_;
  const size_t size_;
  size_t* written_;
  size_t position_ = 0;
};
}  // namespace

int ota_puff_convert(int puff, const uint8_t* input, size_t input_size,
                     uint8_t* output, size_t output_size, const uint64_t* spans,
                     size_t span_count) {
  try {
    std::vector<puffin::BitExtent> deflates;
    std::vector<puffin::ByteExtent> puffs;
    for (size_t i = 0; i < span_count; ++i) {
      deflates.emplace_back(spans[i * 4], spans[i * 4 + 1]);
      puffs.emplace_back(spans[i * 4 + 2], spans[i * 4 + 3]);
    }
    if (puff) {
      auto source = std::make_unique<BufferStream>(input, nullptr, input_size, nullptr);
      auto stream = puffin::PuffinStream::CreateForPuff(
          std::move(source), std::make_shared<puffin::Puffer>(), output_size,
          deflates, puffs, 0);
      return stream && stream->Read(output, output_size) && stream->Close();
    }
    size_t written = 0;
    auto dest = std::make_unique<BufferStream>(nullptr, output, output_size, &written);
    auto stream = puffin::PuffinStream::CreateForHuff(
        std::move(dest), std::make_shared<puffin::Huffer>(), input_size,
        deflates, puffs);
    return stream && stream->Write(input, input_size) && stream->Close() &&
           written == output_size;
  } catch (const std::exception&) {
    return 0;
  }
}
