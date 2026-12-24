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

# on Linux
gh attestation verify --repo parsadotsh/pintu ~/.local/bin/pintu

# or the zip
gh attestation verify --repo parsadotsh/pintu Pintu.zip
```

Pintu makes the same check itself before it installs an update: the release
includes the record (`pintu.sigstore.json`), and only a file it covers, built
by this repository's release workflow from that version's tag, is installed. On a
Mac it must also be signed with Pintu's certificate (below).

The program's signature covers the rest of the app (icon, Info.plist,
licences), so `codesign --verify --strict /Applications/Pintu.app` ties those
to it.

## Is it what the source builds to?

The build is reproducible: the same tag gives the same app, byte for byte.
Every release is built twice by GitHub, on two separate Intel Macs, and goes on
only if both came out identical. (Either kind of Mac builds the whole app, for
both. GitHub's Apple silicon ones are too often out of capacity to depend on;
once a release is out, one of them [builds it again](../.github/workflows/after-release.yml)
and compares.) Then it is signed with Pintu's
certificate. Nobody else can make that signature, but it can be taken off
again, which leaves the bytes anyone can build. To be the third:

```sh
git clone https://github.com/parsadotsh/pintu && cd pintu
./scripts/verify.sh v0.1.0
```

It downloads the release, checks its attestation and signature, builds the tag
in a fresh checkout, takes the signature off the release, and compares. For the Mac
app you need a Mac, Go, the GitHub CLI, and the Xcode (or Command Line Tools)
version in the release's `buildinfo.txt`.

The Linux programs are plain Go, so any machine builds them, and the script checks
them on Linux as well as on a Mac. GitHub builds both on an x86-64 machine and on
an ARM one, and goes on only if they came out identical. They have no signature
besides the attestation.

## What makes it the same every time

| input | how it is pinned |
|-------|------------------|
| Go | the exact version in `go.mod`; the script sets `GOTOOLCHAIN`, and Go downloads and checks that toolchain |
| Dependencies | `go.sum`, `-mod=readonly`, Go's checksum database |
| Paths, VCS data, build ID, symbols | `-trimpath`, `-buildvcs=false`, `-buildid=`, `-s -w` |
| Version | only from the tag, with `-X main.version` |
| macOS | deployment target 13.0; the SDK and clang come from Xcode 16.2 |
| Icon, licences, zip | made by `scripts/bundle`, in Go: sorted entries, one timestamp (the commit's) |
| Signature | the build itself is signed ad hoc, with no identity or date; fixed page size and space, with the unused end zeroed. Signing with the certificate after that changes only the signature (`scripts/signing/sign.sh` checks) |

macOS builds need C (the menu bar and Touch ID), which is why the Xcode version
matters. It is written to `buildinfo.txt` with each release.

## The certificate, and not notarized

Pintu isn't signed with an Apple Developer ID or notarized, so macOS asks you to
allow it by hand. The checks above don't depend on Apple.

It is signed with a certificate of its own, [signing.pem](../internal/update/signing.pem),
for one reason: macOS then sees every version as the same app, and keeps the
permissions you gave it. A self-signed certificate says nothing about who made
the app; that is what the attestation is for. 0.1.0 was signed ad hoc.

The key is made by `scripts/signing/new-key.sh`. On GitHub it is a secret of the
protected `release` environment, which only the `sign` job of `release.yml` uses, and
each run waits there until the owner approves it.
