# Management API snapshot

`management.openapi.json` is the [published Porcupine v0.49.0 OpenAPI snapshot](https://github.com/olup/porcupine/blob/b5e7efdf2e41b6f961ad6ede045ae50c3c43534d/internal/apischema/management.openapi.json).
Its SHA-256 is `e082c18f3553ef75c30fa7b1a2f92d1c8a5bda7c6b53ea3c2a4a0aacb0f15a42`.
The generator uses the snapshot to build offline command help. The server
decides which operations are available and what credentials can call them.

To update the catalog, select a reviewed, public engine release and resolve
its tag to a full commit SHA. Download the snapshot at that commit from the
public repository and generate the catalog locally.

```sh
engine_commit=FULL_PUBLIC_ENGINE_COMMIT_SHA
snapshot=$(mktemp)
curl -fsSL "https://raw.githubusercontent.com/olup/porcupine/${engine_commit}/internal/apischema/management.openapi.json" -o "$snapshot" &&
  mv "$snapshot" internal/apischema/management.openapi.json &&
  make generate
```

Review the snapshot and catalog diff together, update the source link and
SHA-256 above, and run `make check`. If the import protocol or pinned codec
changed, bring over the corresponding upstream [synthetic test vectors](https://github.com/olup/porcupine/blob/b5e7efdf2e41b6f961ad6ede045ae50c3c43534d/testdata/import-protocol/vectors.json)
and update the import code and `cmd/porcupine/testdata/import-protocol.json`
in the same change.
