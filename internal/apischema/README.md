# Management API snapshot

`management.openapi.json` is the [published Porcupine v0.49.0 OpenAPI snapshot](https://github.com/olup/porcupine/blob/b5e7efdf2e41b6f961ad6ede045ae50c3c43534d/internal/apischema/management.openapi.json).
Its SHA-256 is `e082c18f3553ef75c30fa7b1a2f92d1c8a5bda7c6b53ea3c2a4a0aacb0f15a42`.
The generator uses the snapshot to build offline command help. The server
decides which operations are available and what credentials can call them.

To update the catalog, select a release in `getporcupine/engine` and resolve
its tag to a full commit SHA. A maintainer with engine access downloads the
snapshot at that commit. Review the API contract for public distribution
before replacing the pinned snapshot.

```sh
engine_commit=FULL_ENGINE_COMMIT_SHA
snapshot=$(mktemp)
gh api --header 'Accept: application/vnd.github.raw+json' \
  "repos/getporcupine/engine/contents/internal/apischema/management.openapi.json?ref=$engine_commit" > "$snapshot"
```

After review, copy the file to `internal/apischema/management.openapi.json`
and run `make generate`. Review the snapshot and catalog diff together,
record the source commit and SHA-256 above, and run `make check`. If the
import protocol or pinned codec changed, bring over the corresponding
synthetic test vectors from `testdata/import-protocol/vectors.json` in the
engine repository. Update the import code and
`cmd/porcupine/testdata/import-protocol.json` in the same change.
