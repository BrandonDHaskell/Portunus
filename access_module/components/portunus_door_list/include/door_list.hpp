/**
 * @file door_list.hpp
 * @brief Hand-over slot for the sponsor's door list (PEU door picker).
 *
 * server_comm decodes a ListSponsorDoors reply on its task; the FSM shows it
 * on its own. About 1 KB of names is too big for an event (every queue copies
 * events by value), so server_comm puts the list here under the request's
 * seq and publishes a small EVENT_SPONSOR_DOORS_RESULT; the FSM then copies
 * the list out by that seq. One slot: a newer list replaces an older one.
 *
 * Thread-safe. No ESP-IDF dependency, so the host unit tier can use it.
 */

#pragma once

#include <stddef.h>
#include <stdint.h>

/** Most doors a picker can list: SponsorDoorsResponse.doors max_count, and
 *  the 32 bits of ProvisionCredentialRequest.door_mask. */
static constexpr size_t DOOR_LIST_MAX = 32;

/** One name with its NUL: SponsorDoor.name max_size (32 bytes + NUL). */
static constexpr size_t DOOR_LIST_NAME_LEN = 33;

/** Bytes of SponsorDoorsResponse.doors_digest. */
static constexpr size_t DOOR_LIST_DIGEST_LEN = 16;

struct door_list_t {
    uint32_t seq;                                  /**< The request it answers */
    uint8_t  count;                                /**< Names in use, <= DOOR_LIST_MAX */
    bool     truncated;                            /**< The sponsor holds more than listed */
    uint8_t  digest[DOOR_LIST_DIGEST_LEN];         /**< Echoed in the provision request */
    char     names[DOOR_LIST_MAX][DOOR_LIST_NAME_LEN];
};

/** Store a copy of list, replacing whatever was there. */
void door_list_put(const door_list_t &list);

/** Copy the stored list into out if it answers seq.
 *  @return false (out untouched) if the slot holds another request's list. */
bool door_list_get(uint32_t seq, door_list_t *out);

/** Forget the stored list. */
void door_list_clear();
