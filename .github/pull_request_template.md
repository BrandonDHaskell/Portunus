## Summary

<!-- What changed and why. -->

## Testing

<!-- What you ran and what it showed. -->

## Docs

`task docs:check` (run by CI) catches drift in links, env vars, task names, API routes, the DB schema and decision reasons. It cannot check prose, so update the docs by hand when you change:

- [ ] `proto/portunus/v1/portunus.proto`: `docs/api.md`, `proto/README.md`, `docs/architecture.md` (message table)
- [ ] server config or profiles: `docs/setup_server.md`, `docs/api.md` (environment table)
- [ ] HTTP routes or request/response fields: `docs/api.md`
- [ ] migrations: `docs/database.md`
- [ ] firmware flow, Kconfig or NVS keys: `docs/setup_firmware.md`, `access_module/README.md`
- [ ] security behavior (signing, replay, hashing, TLS): `docs/security.md`
- [ ] nothing above applies
