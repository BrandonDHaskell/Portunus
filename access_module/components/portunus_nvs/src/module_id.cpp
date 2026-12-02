#include "module_id.hpp"

#include <string.h>

namespace {

const char HEX[] = "0123456789abcdef";

bool valid_prefix(const char *prefix)
{
    return prefix != nullptr && (strcmp(prefix, PORTUNUS_MODULE_ID_PREFIX_ACCESS) == 0 ||
                                 strcmp(prefix, PORTUNUS_MODULE_ID_PREFIX_PEU) == 0);
}

/* Writes prefix, separator, then the hex of the first n_bytes of bytes, and a
 * NUL. Both IDs and hash inputs are this shape; only the separator and the
 * source bytes differ. The caller has checked every argument. */
void write_prefixed_hex(const char *prefix, char sep, const uint8_t *bytes,
                        size_t n_bytes, char *out)
{
    size_t n = 0;
    for (const char *p = prefix; *p != '\0'; ++p) {
        out[n++] = *p;
    }
    out[n++] = sep;
    for (size_t i = 0; i < n_bytes; ++i) {
        out[n++] = HEX[bytes[i] >> 4];
        out[n++] = HEX[bytes[i] & 0x0F];
    }
    out[n] = '\0';
}

bool check_args(const char *prefix, const uint8_t *bytes, char *out, size_t out_cap,
                size_t need)
{
    if (out == nullptr || out_cap == 0) {
        return false;
    }
    out[0] = '\0';
    return valid_prefix(prefix) && bytes != nullptr && out_cap >= need;
}

}  // namespace

bool portunus_module_id_hash_input(const char *prefix, const uint8_t mac[6],
                                   char *out, size_t out_cap)
{
    if (!check_args(prefix, mac, out, out_cap, PORTUNUS_MODULE_ID_INPUT_LEN)) {
        return false;
    }
    write_prefixed_hex(prefix, '|', mac, 6, out);
    return true;
}

bool portunus_format_module_id(const char *prefix, const uint8_t *digest,
                               char *out, size_t out_cap)
{
    if (!check_args(prefix, digest, out, out_cap, PORTUNUS_MODULE_ID_LEN)) {
        return false;
    }
    /* 12 hex digits: the first 6 bytes of the digest. */
    write_prefixed_hex(prefix, '-', digest, 6, out);
    return true;
}
