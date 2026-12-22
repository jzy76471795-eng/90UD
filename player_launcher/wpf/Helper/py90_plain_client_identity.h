#pragma once

#include <windows.h>
#include <bcrypt.h>
#include <array>
#include <cstring>
#include <string>
#include <vector>
#pragma comment(lib, "bcrypt.lib")

namespace py90_protection {

class ApprovedPlainClient {
public:
    ApprovedPlainClient() = default;
    ApprovedPlainClient(const ApprovedPlainClient&) = delete;
    ApprovedPlainClient& operator=(const ApprovedPlainClient&) = delete;

    ~ApprovedPlainClient() {
        if (file_ != INVALID_HANDLE_VALUE) CloseHandle(file_);
    }

    bool load(const std::wstring& path) {
        const unsigned char approved[32] = {0xb5, 0x5a, 0xd6, 0xf3, 0xd0, 0x04, 0xda, 0x67, 0x32, 0x43, 0x1f, 0xa4, 0xaf, 0xc4, 0x95, 0xce, 0x8a, 0xad, 0x48, 0x28, 0xfb, 0x51, 0xf1, 0x93, 0xbc, 0x98, 0x50, 0x4f, 0xa7, 0x02, 0x46, 0x2c};
        file_ = CreateFileW(path.c_str(), GENERIC_READ, FILE_SHARE_READ, nullptr,
                            OPEN_EXISTING, FILE_ATTRIBUTE_NORMAL, nullptr);
        if (file_ == INVALID_HANDLE_VALUE) return false;
        LARGE_INTEGER size = {};
        if (!GetFileSizeEx(file_, &size) || size.QuadPart != 87183360) return false;

        BCRYPT_ALG_HANDLE algorithm = nullptr;
        BCRYPT_HASH_HANDLE hash = nullptr;
        std::vector<unsigned char> object;
        ULONG object_size = 0;
        ULONG property_size = 0;
        bool ok = BCryptOpenAlgorithmProvider(&algorithm, BCRYPT_SHA256_ALGORITHM, nullptr, 0) >= 0;
        if (ok) {
            ok = BCryptGetProperty(algorithm, BCRYPT_OBJECT_LENGTH,
                                  reinterpret_cast<PUCHAR>(&object_size), sizeof(object_size),
                                  &property_size, 0) >= 0 && object_size != 0;
        }
        if (ok) {
            object.resize(object_size);
            ok = BCryptCreateHash(algorithm, &hash, object.data(), object_size,
                                  nullptr, 0, 0) >= 0;
        }
        std::array<unsigned char, 64 * 1024> buffer = {};
        while (ok) {
            DWORD length = 0;
            ok = ReadFile(file_, buffer.data(), static_cast<DWORD>(buffer.size()), &length, nullptr) != FALSE;
            if (!ok || length == 0) break;
            ok = BCryptHashData(hash, buffer.data(), length, 0) >= 0;
        }
        unsigned char identity[32] = {};
        if (ok) ok = BCryptFinishHash(hash, identity, sizeof(identity), 0) >= 0;
        if (hash) BCryptDestroyHash(hash);
        if (algorithm) BCryptCloseAlgorithmProvider(algorithm, 0);
        return ok && std::memcmp(identity, approved, sizeof(approved)) == 0;
    }

private:
    HANDLE file_ = INVALID_HANDLE_VALUE;
};

}  // namespace py90_protection
