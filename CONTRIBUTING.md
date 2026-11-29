# Contributing to snowlink

Thank you for your interest in contributing to **snowlink**!

## Development Setup

- **Go 1.26+** (matching `go.mod`)
- `git` and `bash` (for building fork patches under `forks/`)

Run the test suite before submitting changes:

```sh
go vet ./...
go test ./...
```

If you modify code under `client/`, also run:

```sh
cd client
go vet ./...
go test ./...
```

## Pull Request Guidelines

1. **Keep changes focused**: One bug fix or feature per PR.
2. **Protocol & API stability**: `api/` follows the v1 backward-compatibility contract documented in [`API.md`](API.md) and [`docs/SPEC.md`](docs/SPEC.md). Breaking wire or API changes must be discussed in an issue first.
3. **Fork patches (`forks/`)**:
   - Do not commit upstream source trees (`forks/*/src/`) or compiled binaries (`dist/`).
   - Maintain changes as clean `git format-patch` patches under `forks/<name>/patches/` against the pinned commits in `forks/PINS.txt`.
   - Respect upstream licenses (see [`THIRD_PARTY.md`](THIRD_PARTY.md)).
4. **No secrets or real test infrastructure**: Never commit real IPs, personal domains, `snowlink://` keys, tokens, or certificates. Use RFC 5737 documentation IPs (`203.0.113.x`, `198.51.100.x`, `2001:db8::/32`) and `example.com`. CI runs `gitleaks` on every PR.
5. **License**: Contributions to the snowlink core are accepted under the Apache License 2.0 ([`LICENSE`](LICENSE)). Contributions to `forks/<name>/` are accepted under that fork's upstream license ([`THIRD_PARTY.md`](THIRD_PARTY.md)).
