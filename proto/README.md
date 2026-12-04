# Portunus Protocol Buffers

This directory contains the shared Protocol Buffers contract for the current
Portunus system.

The `.proto` file is the single source of truth for the message schema used
between the **Go server** and the **ESP32 access module**. The server serves
the same messages two ways:

1. **gRPC over HTTP/2 + TLS** (what current firmware uses)
   - The `.proto` includes the canonical `PortunusService` RPC service.
   - The firmware's lightweight `grpc_client` service calls it; there is no
     firmware option for another transport.
   - Requests are signed over a canonical projection of their fields
     (`x-portunus-sig` metadata), and access decisions come back signed.

2. **HTTP/1.1 + TLS + protobuf** (kept for other clients and tools)
   - The server accepts `application/x-protobuf` (or JSON) on the device
     endpoints, signed with the `X-Portunus-Sig` header over the raw body.

Both paths use the same protobuf messages and the same server service layer.

## Directory layout

```text
proto/
├── nanopb/
│   └── portunus.options
├── portunus/
│   └── v1/
│       └── portunus.proto
├── testdata/
│   └── hmac_vectors.txt
└── README.md
```

### What each file does

- `portunus/v1/portunus.proto`
  - Defines the Portunus wire contract.
  - Contains both the message types and the `PortunusService` RPC definition.
- `nanopb/portunus.options`
  - Provides fixed-size string limits for Nanopb so the ESP32 firmware can use
    static buffers instead of dynamic allocation.
- `testdata/hmac_vectors.txt`
  - Golden HMAC vectors for every signed projection (requests and the access
    decision). The Go server and the firmware unit tests both check against
    it, so a format change must update the vectors and both sides together.

## Current contract

The current schema defines six messages, one enum, and one service:

### Messages

- `HeartbeatRequest`
- `HeartbeatResponse`
- `AccessRequest`
- `AccessResponse`
- `ProvisionCredentialRequest`
- `ProvisionCredentialResponse`

### Enums

- `ProvisionStatus`

### Service

- `PortunusService`
  - `SendHeartbeat`
  - `RequestAccess`
  - `ProvisionCredential`

These RPCs are the canonical service contract; the HTTP device endpoints carry
the same messages.

## How the current codebase uses this contract

### Server

The active Go package used by the server lives under:

```text
server/api/portunus/v1/
```

The server imports that package from code such as:

- `server/cmd/portunus-server/main.go`
- `server/internal/httpapi/convert.go`
- `server/internal/httpapi/server.go`
- `server/internal/grpcapi/server.go`

In the current implementation:

- the **HTTP API** accepts protobuf requests on:
  - `POST /v1/heartbeat`
  - `POST /v1/access_request`
  - `POST /v1/provision_credential` (PROVISIONING_CONSOLE firmware variant only)
- the **gRPC API** (enabled with `PORTUNUS_GRPC_ADDR`) exposes:
  - `/portunus.v1.PortunusService/SendHeartbeat`
  - `/portunus.v1.PortunusService/RequestAccess`
  - `/portunus.v1.PortunusService/ProvisionCredential`

### Access module

The firmware uses the Nanopb-generated C sources committed under:

```text
access_module/components/portunus_proto/portunus/v1/
```

That component is consumed by the access module services that serialize and
parse device traffic:

- `services/server_comm/` for encoding, signing and decoding
- `services/grpc_client/` for the gRPC transport (nghttp2 + esp-tls)

In the standard access module firmware:

- heartbeat events are encoded as `HeartbeatRequest`
- credential reads are encoded as `AccessRequest`
- server replies are decoded as `HeartbeatResponse` or `AccessResponse`

In the PROVISIONING_CONSOLE firmware variant:

- card captures are encoded as `ProvisionCredentialRequest` and replies decoded as `ProvisionCredentialResponse`

## Current transport behavior

The access module calls the RPC methods defined in `portunus.proto` with
`grpc_client`:

- transport: gRPC unary calls over HTTP/2 + TLS
- service: `portunus.v1.PortunusService`
- methods: `SendHeartbeat`, `RequestAccess`, `ProvisionCredential`
- authentication: `x-portunus-sig` metadata, HMAC-SHA256 over a canonical
  projection such as `access|{module_id}|{card_uid}|{nonce_hex}|{requested_at}|{door_closed}`
- `RequestAccess` replies carry the server's signed decision in the
  `x-portunus-sig` trailer

The server's gRPC implementation lives in `server/internal/grpcapi/`. Its HTTP
device endpoints accept the same messages as raw protobuf bodies
(`application/x-protobuf`) with an `X-Portunus-Sig` header over the body; they
are implemented in `server/internal/httpapi/`.

## Generated code locations in this repo

The current repo snapshot includes generated code in these locations:

### Go

```text
server/api/portunus/v1/portunus.pb.go
server/api/portunus/v1/portunus_grpc.pb.go
```

### Nanopb

```text
access_module/components/portunus_proto/portunus/v1/portunus.pb.c
access_module/components/portunus_proto/portunus/v1/portunus.pb.h
```

Those files are part of the active implementation and should be treated as
build artifacts derived from `proto/portunus/v1/portunus.proto`.

## Regenerating protobuf code

From the project root, the repo currently provides Taskfile commands for proto
regeneration:

```bash
task proto:gen
task proto:gen:go
task proto:gen:nanopb
task proto:check
```

The helper script used by those commands lives at:

```text
scripts/proto_gen.py
```

Before changing the schema, make sure your local environment has:

- `protoc` at the version recorded in the committed Go stubs (the script checks)
- Go (the plugins `protoc-gen-go` / `protoc-gen-go-grpc` are pinned as `tool`
  directives in `server/go.mod` and built automatically)
- `nanopb_generator` at the version pinned in `.github/workflows/ci.yml`

## Nanopb sizing rules

The ESP32 firmware relies on `proto/nanopb/portunus.options` to keep protobuf
string fields bounded and heap-friendly.

If you add a new string field to `portunus.proto`, also add a corresponding
`max_size` entry in `portunus.options`.

Without that, Nanopb may generate code that expects dynamic allocation, which
is not the intended model for the access module.

## Message-to-runtime mapping

### Heartbeat

`HeartbeatRequest` currently carries:

- `module_id`
- `firmware_version`
- `uptime_s`
- optional `door_closed`
- optional `rssi_dbm`
- `ip`
- `free_heap_bytes`
- `sequence`
- optional `reader_ok` and `strike_ok`
- `dropped_events`

The current Go server converts that protobuf message into
`server/internal/portunus/types.HeartbeatRequest` and persists the heartbeat
through the heartbeat service/store path.

### Access

`AccessRequest` currently carries:

- `module_id`
- `credential_id`
- optional `door_closed`
- `requested_at` (RFC 3339; required when HMAC is enabled)
- `nonce` (16 random bytes; required when HMAC is enabled)

The server rejects a reused nonce or a timestamp more than 60 seconds off, and
signs its decision over the nonce, so a captured grant cannot be replayed.

The current Go server converts that protobuf message into
`server/internal/portunus/types.AccessRequest` and evaluates it through the
access service.

### Provisioning

`ProvisionCredentialRequest` is sent by the PROVISIONING_CONSOLE firmware
variant after one card capture (single scan, armed with the arm button). It
carries:

- `module_id`: the provisioning console's module ID; it must be commissioned
  as a `provisioning_enrollment_unit`
- `credential_uid` (field 5): the raw RFID UID bytes of the new member's card.
  The server hashes them with `HashCredentialID` (keyed HMAC-SHA256), exactly
  as the door lookup does, and never stores the raw UID.

Fields 1, 3, 4, 6 and 7 (`operator_uuid`, `credential_hash`, `role_id`,
`operator_credential_uid`, `provision_mode`) are reserved: they belonged to
the retired two-scan flow.

The server responds with `ProvisionCredentialResponse`:

- `member_uuid`: UUID of the new pending member (set on `PENDING_CREATED`)
- `status`: `ProvisionStatus` value encoding the outcome
- `detail`: human-readable text for duplicate or error cases

`ProvisionStatus` values in use: `PROVISION_STATUS_PENDING_CREATED` (a
`pending_authorization` member was created for an admin to approve),
`DUPLICATE_ACTIVE`, `DUPLICATE_INACTIVE`, `DUPLICATE_PENDING` and
`UNAUTHORIZED`. `SUCCESS` (1) and `INVALID_ROLE` (6) are reserved.

## Compatibility rules

When updating the schema, follow these rules:

1. **Only append fields.** Never reorder or reuse an existing field number.
2. **Reserve removed fields.** If a field is retired, reserve its number.
3. **Keep Nanopb in mind.** New string fields need a `max_size` entry.
4. **Preserve optional semantics.** Some device-side values may be absent,
   such as reed-switch state or local timestamps.
5. **Regenerate both sides together.** The server and firmware must advance in
   lockstep whenever the contract changes.

## Practical guidance for contributors

If you are changing `portunus.proto`, think of it as changing the contract for
all of the following at once:

- the server gRPC API and HTTP protobuf endpoints
- the firmware gRPC client
- the signed projections and their golden vectors (`testdata/hmac_vectors.txt`)
- the Nanopb memory layout used on the ESP32

That makes this directory one of the most sensitive integration points in the
Portunus project. Change it deliberately, regenerate the bindings, and verify
both the server and access module still build and speak the same contract.