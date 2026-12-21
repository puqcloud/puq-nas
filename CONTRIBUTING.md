# Contributing to PUQ-NAS

Thank you for contributing to **PUQ-NAS**! Please follow these guidelines so pull requests can be reviewed and merged smoothly.

## Rules & Standards

1. **License (`GPL-3.0-or-later`):** All contributions must be compatible with the GNU General Public License v3.0 or later. Every Go source file must begin with:
   ```go
   // SPDX-License-Identifier: GPL-3.0-or-later
   ```
2. **English-Only:** All source code, comments, UI text, commit messages, scripts, and documentation in this repository must be written in English.
3. **Go Standard Library Only:** The Go backend uses **zero third-party Go modules** (`go.mod` has no external `require` block). Do not introduce external Go dependencies.
4. **Clean-Room Policy:** Keep all code, identifiers, and documentation strictly clean-room without referencing proprietary third-party NAS brands or trademarks.

## Development Workflow

```bash
# 1. Verify compliance (English-only, Clean-Room, GPLv3, SPDX)
make check

# 2. Run Go vet and unit tests with race detector
make test-go

# 3. Typecheck and build the Vue 3 Web Desktop
make build-web

# 4. Build Go binaries
make build-go
```

## Pull Request Checklist

- [ ] `make check` passes without errors.
- [ ] `go vet ./...` and `go test -race ./...` pass.
- [ ] `cd web && npm run typecheck && npm run build` passes.
- [ ] `CHANGELOG.md` is updated for user-facing changes.
