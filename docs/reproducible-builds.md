# Reproducible builds

Release binaries are built by `scripts/build.sh`, locally and in GitHub
Actions alike. Anyone can rebuild a release from its tag and check that the
SHA-256 matches.

## What makes the build deterministic

| input | how it is pinned |
|-------|------------------|
| Go toolchain | `go 1.27.4` in `go.mod`; the script sets `GOTOOLCHAIN=go1.27.4` (Go downloads and checksum-verifies that exact toolchain) |
| Dependencies | `go.sum`, `-mod=readonly`, checksum database `sum.golang.org` |
| Paths | `-trimpath` (also passed to cgo) |
| VCS metadata | `-buildvcs=false`; the version comes only from `-X main.version=<tag>` |
| Build ID | `-ldflags=-buildid=` |
| Debug info | `-s -w` |
| macOS deployment target | `MACOSX_DEPLOYMENT_TARGET=13.0` |
| Linux / Windows | `CGO_ENABLED=0`: pure Go, no C toolchain involved |

macOS builds need cgo (menu bar, Touch ID). The output therefore also depends
on the **Xcode / clang and SDK version**. The script writes both next to the
binary (`dist/*.buildinfo.txt`). To reproduce a macOS release, use the same
Xcode version as the release's buildinfo shows. For CI builds the runner image is
recorded there too.

Checked locally (2026-11-29, Apple clang 16.0.0, SDK 15.2): building
darwin/arm64 twice gave the same SHA-256. One build was from a copy of the
repository at a different path, with an empty `GOCACHE`.

## Rebuild a release and compare

```sh
git clone https://github.com/parsadotsh/session-gate && cd session-gate
git checkout v0.1.0
VERSION=v0.1.0 GOOS=linux GOARCH=amd64 ./scripts/build.sh
# compare with the release's SHA256SUMS / *.buildinfo.txt
```

## Verify a downloaded binary's provenance

Each release binary has a GitHub artifact attestation: SLSA build provenance,
signed with Sigstore. It ties the file's digest to the workflow run, commit
and repository that built it.

```sh
gh attestation verify session-gate-darwin-arm64 --repo parsadotsh/session-gate
```

## Not done yet

* Code signing and notarisation (macOS) and Authenticode (Windows). Signing
  changes the bytes. Reproducibility will then be checked on the unsigned
  binary, with the signature stripped or kept separately.
* The release workflow has not been run yet (no tag pushed). The action
  versions are pinned by commit SHA and were chosen to be at least two weeks old.
