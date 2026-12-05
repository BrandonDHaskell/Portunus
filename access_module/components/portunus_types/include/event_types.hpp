/**
 * @file event_types.h
 * @brief Typed event IDs and payload structures for the Portunus event bus.
 *
 * Every event that flows through the event bus has a typed ID and an
 * associated payload struct. Events are fixed-size so they can be copied
 * into FreeRTOS queues by value without heap allocation.
 */

#pragma once

#include <stdint.h>
#include <stdbool.h>
#include "credential_types.h"

#ifdef __cplusplus
extern "C" {
#endif

/* ── Event IDs ─────────────────────────────────────────────────────────────── */

/**
 * @brief Event type identifiers.
 *
 * Grouped by subsystem. New IDs should be appended within their group
 * to preserve backwards compatibility with any logged event traces.
 */
typedef enum {
    /* System events: 0x00xx */
    EVENT_NONE = 0x0000,               /**< Sentinel / invalid event */
    EVENT_SYSTEM_BOOT_COMPLETE,        /**< Startup sequence finished */

    /* Credential events: 0x01xx */
    EVENT_CREDENTIAL_READ = 0x0100,    /**< Card UID successfully read */
    EVENT_CREDENTIAL_READ_ERROR,       /**< Reader hardware fault — entering degraded mode */
    EVENT_CREDENTIAL_READER_RECOVERED, /**< Reader hardware recovered after fault */

    /* Heartbeat events: 0x02xx */
    EVENT_HEARTBEAT = 0x0200,          /**< Periodic health tick */

    /* Access events: 0x03xx  (Phase 2+) */
    EVENT_ACCESS_GRANTED = 0x0300,     /**< Server granted access */
    EVENT_ACCESS_DENIED,               /**< Server denied access */

    /* Door state events: 0x04xx */
    EVENT_DOOR_OPENED   = 0x0400,     /**< Reed switch: door transitioned to open */
    EVENT_DOOR_CLOSED,                /**< Reed switch: door transitioned to closed (or the
                                           initial state, published once by the FSM's start()) */
    EVENT_STRIKE_FAULT,               /**< Strike failed to lock: door may be unlocked */
    EVENT_STRIKE_RECOVERED,           /**< Strike locked again after a fault */

    /* FSM command events: 0x05xx */
    EVENT_FSM_UNLOCK_TIMEOUT = 0x0500,/**< FSM unlock hold timer expired */

    /* Provisioning events: 0x06xx (PROVISIONING_CONSOLE firmware only) */
    EVENT_PROVISION_REQUEST = 0x0600, /**< FSM requests a provisioning call */
    EVENT_PROVISION_SUCCESS,           /**< Server confirmed provisioning */
    EVENT_PROVISION_FAILED,            /**< Server rejected provisioning */
    EVENT_SPONSOR_DOORS_REQUEST,       /**< FSM asks for the sponsor's doors (door picker) */
    EVENT_SPONSOR_DOORS_RESULT,        /**< server_comm answers it; the list is in door_list */

    /* PEU arm events: 0x07xx (PROVISIONING_CONSOLE firmware only) */
    EVENT_ARM_REQUESTED = 0x0700,     /**< Arm button pressed; PEU FSM transitions state */
    EVENT_TOUCH_TAP,                  /**< The PEU screen was tapped (door picker) */
} portunus_event_id_t;

/* ── Event payloads ────────────────────────────────────────────────────────── */

/**
 * @brief Payload for EVENT_CREDENTIAL_READ.
 */
typedef struct {
    credential_t credential;           /**< The credential that was read */
    int64_t      timestamp_ms;         /**< Reading timestamp (esp_timer) */
    uint32_t     read_seq;             /**< Numbers this read; its decision carries it back */
} event_credential_read_t;

/**
 * @brief Payload for EVENT_HEARTBEAT.
 */
typedef struct {
    uint32_t sequence;                 /**< Monotonic heartbeat counter */
    uint32_t uptime_sec;               /**< Seconds since boot */
    uint32_t free_heap_bytes;          /**< Free heap at time of heartbeat */
} event_heartbeat_t;

/**
 * @brief Payload for EVENT_ACCESS_GRANTED / EVENT_ACCESS_DENIED.
 *
 * Populated by server_comm after decoding the server's AccessResponse.
 * Downstream subscribers (door strike, LED, buzzer) use this to act on
 * the decision without needing to know about protobuf or HTTP.
 */
typedef struct {
    char     card_fingerprint[30]; /**< FNV-1a log fingerprint of the credential (never raw UID) */
    char     reason[33];               /**< Server reason code, e.g. "allow_all" */
    bool     granted;                  /**< true = access granted */
    bool     known;                    /**< true = module is registered on server */
    uint32_t read_seq;                 /**< read_seq of the card read this answers */
} event_access_decision_t;

/**
 * @brief Payload for EVENT_DOOR_OPENED / EVENT_DOOR_CLOSED.
 */
typedef struct {
    int64_t timestamp_ms;         /**< When the transition occurred */
} event_door_state_t;

/**
 * @brief Result reason codes for EVENT_PROVISION_SUCCESS / EVENT_PROVISION_FAILED.
 *
 * Mirrors portunus_v1_ProvisionStatus without pulling in the nanopb header.
 * Values 0 (SUCCESS) and 5 (INVALID_ROLE) are reserved on the server side
 * (Path 2 was removed); the firmware no longer produces or handles them.
 */
typedef enum {
    PROVISION_RESULT_DUPLICATE_ACTIVE   = 1,
    PROVISION_RESULT_DUPLICATE_INACTIVE = 2,
    PROVISION_RESULT_DUPLICATE_PENDING  = 3,
    PROVISION_RESULT_UNAUTHORIZED       = 4,
    PROVISION_RESULT_COMM_ERROR         = 6,  /**< Transport / encode / decode failure */
    PROVISION_RESULT_PENDING_CREATED    = 7,  /**< Retired unsponsored capture; old servers only */
    PROVISION_RESULT_ENROLLED           = 8,  /**< Sponsored: new credential created with the sponsor's doors */
    PROVISION_RESULT_REACTIVATED        = 9,  /**< Sponsored: a lapsed credential is back with its doors */
    PROVISION_RESULT_SPONSOR_NOT_ACTIVE = 10, /**< The sponsor card is not an active credential */
    PROVISION_RESULT_NOT_REACTIVATABLE  = 11, /**< Only an account can bring this credential back */
    PROVISION_RESULT_DOORS_CHANGED      = 12, /**< The sponsor's doors changed after the picker showed them */
    /* Firmware only, not a ProvisionStatus: the server answered gRPC
     * NOT_FOUND, which it does only for a module it does not know (audit
     * GRPC-OPS-01). Numbered apart so a future proto status cannot collide. */
    PROVISION_RESULT_NOT_COMMISSIONED   = 100,
} provision_result_reason_t;

/**
 * @brief Payload for EVENT_PROVISION_REQUEST.
 *
 * Published by ProvisioningFSM once the sponsor has confirmed: the sponsor's
 * card, then the new card's. server_comm encodes this into a
 * ProvisionCredentialRequest (adding the nonce and timestamp) and sends it.
 */
typedef struct {
    uint8_t credential_uid[10];     /**< Raw RFID UID bytes from the new card (1–10 bytes) */
    uint8_t credential_uid_len;     /**< Number of valid bytes in credential_uid */
    uint8_t sponsor_uid[10];        /**< Raw RFID UID bytes from the sponsor card (1–10 bytes) */
    uint8_t sponsor_uid_len;        /**< Number of valid bytes in sponsor_uid */
    bool     has_pick;              /**< The sponsor chose doors on the picker */
    uint32_t door_mask;             /**< Bit i: row i of the list the picker showed */
    uint8_t  doors_digest[16];      /**< That list's digest, as the server sent it */
} event_provision_request_t;

/**
 * @brief Payload for EVENT_SPONSOR_DOORS_REQUEST.
 *
 * Published by ProvisioningFSM after the sponsor's first scan when a door
 * picker is wired. seq numbers the request; the result carries it back so a
 * late answer to an abandoned request is ignored.
 */
typedef struct {
    uint8_t  sponsor_uid[10];       /**< Raw RFID UID bytes from the sponsor card */
    uint8_t  sponsor_uid_len;
    uint32_t seq;
} event_sponsor_doors_request_t;

/** Outcome of a sponsor door list request. */
typedef enum {
    SPONSOR_DOORS_RESULT_OK                 = 0, /**< The list is in door_list under seq */
    SPONSOR_DOORS_RESULT_UNAUTHORIZED       = 1, /**< This PEU is not commissioned */
    SPONSOR_DOORS_RESULT_SPONSOR_NOT_ACTIVE = 2, /**< The sponsor card cannot sponsor */
    SPONSOR_DOORS_RESULT_COMM_ERROR         = 3, /**< Transport, decode or signature failure */
} sponsor_doors_result_reason_t;

/**
 * @brief Payload for EVENT_SPONSOR_DOORS_RESULT.
 *
 * The door names (about 1 KB) do not ride in the event, which every queue
 * copies by value: server_comm stores them in door_list and this event
 * says they are there.
 */
typedef struct {
    uint32_t                      seq;    /**< The request this answers */
    sponsor_doors_result_reason_t reason;
    uint8_t                       count;  /**< Doors listed (OK only) */
} event_sponsor_doors_result_t;

/**
 * @brief Payload for EVENT_TOUCH_TAP: one tap, in display coordinates.
 */
typedef struct {
    uint16_t x;
    uint16_t y;
} event_touch_tap_t;

/**
 * @brief Payload for EVENT_PROVISION_SUCCESS and EVENT_PROVISION_FAILED.
 *
 * Published by server_comm after the server responds to ProvisionCredentialRequest.
 */
typedef struct {
    char                      credential_id[37]; /**< Assigned UUID — non-empty on SUCCESS */
    provision_result_reason_t reason;
    char                      detail[64];      /**< Human-readable detail from server */
} event_provision_result_t;

/* ── Generic event envelope ────────────────────────────────────────────────── */

/**
 * @brief Fixed-size event envelope passed through the event bus queue.
 *
 * The union keeps all payloads in a single flat structure so that events
 * can be copied into a FreeRTOS queue by value (xQueueSend) with no
 * dynamic allocation.
 */
typedef struct {
    portunus_event_id_t id;            /**< Which event this is */
    union {
        event_credential_read_t   credential_read;
        event_heartbeat_t         heartbeat;
        event_access_decision_t   access_decision;
        event_door_state_t        door_opened;
        event_door_state_t        door_closed;
        event_provision_request_t provision_request;
        event_provision_result_t  provision_result;
        event_sponsor_doors_request_t sponsor_doors_request;
        event_sponsor_doors_result_t  sponsor_doors_result;
        event_touch_tap_t             touch_tap;
    } payload;
} portunus_event_t;

#ifdef __cplusplus
}
#endif