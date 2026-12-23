# Checking a release

There are two separate questions to ask about a download: *did it come from
this source?* and *is that really what this source builds to?* The first has
a quick answer. For the second, build it yourself.

## Did it come from here?

GitHub Actions builds every release from its tag, in the open, and signs a
record of what it built: the file's hash, the commit, and the workflow run
(a [build attestation](https://docs.github.com/en/actions/concepts/security/artifact-attestations),
SLSA provenance signed through Sigstore). With the
[GitHub CLI](https://cli.github.com):

```sh
# the app you installed
gh attestation verify --repo parsadotsh/pintu /Applications/Pintu.app/Contents/MacOS/Pintu

# or the zip
gh attestation verify --repo parsadotsh/pintu Pintu.zip
```

Pintu makes the same check itself before it installs an update: the release
includes the record (`pintu.sigstore.json`), and only a file it covers, built
by this repository's release workflow from that version's tag, is installed.

The program's signature covers the rest of the app (icon, Info.plist,
licences), so `codesign --verify --strict /Applications/Pintu.app` ties those
to it.

## Is it what the source builds to?

The build is reproducible: the same tag gives the same `Pintu.zip`, byte for
byte. Every release is built twice, on an Apple silicon Mac and on an
Intel one, and is published only if both came out identical. To be the third:

```sh
git clone https://github.com/parsadotsh/pintu && cd pintu
./scripts/verify.sh v0.1.0
```

It downloads the release, checks its attestation, builds the tag in a fresh
checkout, and compares. You need a Mac, Go, the GitHub CLI, and the Xcode (or
Command Line Tools) version in the release's `buildinfo.txt`.

## What makes it the same every time

| input | how it is pinned |
|-------|------------------|
| Go | the exact version in `go.mod`; the script sets `GOTOOLCHAIN`, and Go downloads and checks that toolchain |
| Dependencies | `go.sum`, `-mod=readonly`, Go's checksum database |
| Paths, VCS data, build ID, symbols | `-trimpath`, `-buildvcs=false`, `-buildid=`, `-s -w` |
| Version | only from the tag, with `-X main.version` |
| macOS | deployment target 13.0; the SDK and clang come from Xcode 16.2 |
| Icon, licences, zip | made by `scripts/bundle`, in Go: sorted entries, one timestamp (the commit's) |
| Signature | ad hoc: it has no identity or date in it; fixed page size and space, with the unused end zeroed |

macOS builds need C (the menu bar and Touch ID), which is why the Xcode version
matters. It is written to `buildinfo.txt` with each release.

## Not notarized

Pintu isn't signed with an Apple Developer ID or notarized, so macOS asks you to
allow it by hand. The checks above don't depend on Apple.
