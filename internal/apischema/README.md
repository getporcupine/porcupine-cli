# Management API snapshot

[ENGINE_COMMIT](ENGINE_COMMIT) identifies the source revision of the Porcupine release in [VERSION](../../VERSION). [SHA256SUMS](SHA256SUMS) pins the public OpenAPI snapshot, offline user guides and synthetic import vectors. From the repository root, run `shasum -a 256 -c internal/apischema/SHA256SUMS` to verify these files.

The generator uses the snapshot to build offline command help. The server decides which operations are available and what credentials can call them.

The release process refreshes these files together with the standalone client. Maintain the public module path and use `cmd/porcupine/testdata/import-protocol.json` for the shared vectors. Run `make generate` after changing the command generator, then run `make check`.
