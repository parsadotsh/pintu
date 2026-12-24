<div align="center">
<a href="https://pintu.computer"><img src="site/public/icon.png" width="128" height="128" alt=""></a>

# Pintu

Let Claude use your computer, locked until you let it in.

[pintu.computer](https://pintu.computer) · [Download](https://pintu.computer/download) · [How it works](docs/architecture.md)

<picture>
<source srcset="site/public/panel-dark.png" media="(prefers-color-scheme: dark)">
<img src="site/public/panel.png" width="360" alt="Pintu's menu bar panel: Claude asks to unlock, with a reason and a code, and buttons to deny or to unlock with Touch ID.">
</picture>
</div>

<br>

Pintu is an app for Mac and Linux that gives Claude a connector to your
computer: it can run commands, read and write files, take screenshots, and use the MCP servers you
already have there. It works from claude.ai, your phone, and by voice.

It stays locked. When Claude needs the computer it asks, with a short code, and
you unlock with Touch ID (your password on Linux), with a passkey on your phone, or by giving Claude a code
from your authenticator app. Pintu locks again after 5 minutes without use, 8
hours at most, or whenever you say.

There is no Pintu server. Claude connects straight to your computer through
[Tailscale Funnel](https://tailscale.com/kb/1223/funnel), which carries the
traffic without being able to read it. You can use a Cloudflare Tunnel or your
own URL instead.

**Before you use it:** while Pintu is unlocked, Claude can do anything you can
on that computer, from any chat on your account. Pintu is new, and nobody outside has
audited it. [The threat model](docs/architecture.md#10-threats-and-mitigations)
says what it protects against and what it doesn't.

## Install

You need a Claude account that can add custom connectors, and a Tailscale
account.

### Mac

macOS 13 or later.

1. [Download Pintu](https://pintu.computer/download) and move it to Applications.
2. Open it. It isn't notarized by Apple, so macOS refuses the first time: go to
   System Settings → Privacy & Security, scroll down, and click *Open Anyway*.
3. Pintu's window takes you through going online and connecting Claude.

### Linux

```sh
curl -fsSL https://pintu.computer/install.sh | sh
```

[The script](site/public/install.sh) installs Pintu in `~/.local`, for you only,
with an entry in your app menu. Its window needs GTK 4 and WebKitGTK 6.0; if they
aren't there, it offers to install them with your package manager.

It is tested on Fedora (KDE Plasma) and Ubuntu 24.04 (GNOME), both on Wayland, for
x86-64. There is a build for ARM too, which has only been run without its window.

- **Its keys** are in whatever your desktop keeps passwords in: KWallet, GNOME
  Keyring, or anything else that provides the Secret Service.
- **Unlocking at the computer** uses your login password, or your fingerprint if
  you set one up, asked for by the desktop itself (polkit). That takes one small
  file in a system folder, so setup asks for an administrator's password once.
- **Screenshots** show the whole screen. Your desktop asks you once to allow them.
- **The tray icon** needs an extension on GNOME, which Ubuntu has built in.
  Without it, open Pintu from your apps.

`pintu uninstall` removes it.

### Checking it

To see that a download came from this source, or to build the same bytes
yourself, read [Checking a release](docs/reproducible-builds.md).

## Updates

Pintu asks GitHub once a day whether there is a newer version, and tells you in
its window. Nothing is installed until you click *Update*; it then downloads the
new version, checks that it was released by this repository's workflow on GitHub and that
(on a Mac) it is signed with Pintu's certificate, and restarts. You can turn the daily check off in Settings.

macOS keeps the permissions you gave Pintu, such as Desktop and Screen
Recording, when it updates.

Pintu 0.1.0 can't update itself: download the new version once by hand. It was
signed differently, so macOS asks for the permissions again, that one time.

## Build

With the Go version in `go.mod` and Xcode's command line tools:

```sh
./scripts/build.sh            # dist/mac-<arch>/Pintu.app
./scripts/build.sh release    # dist/Pintu-unsigned.zip, the release before signing
go test ./...
cd test/e2e && npm ci && node run.mjs    # every page and state, in a real browser
node test/update/run.mjs                 # an app updating itself (macOS)
```

`./scripts/dev-signing.sh`, once per Mac, makes macOS keep Pintu's permissions
between your own builds. (Yours and the released Pintu are signed differently:
going from one to the other, macOS asks again.) To run a separate copy without Tailscale or the
keychain:

```sh
go run ./cmd/pintu --mode=local --headless --data-dir=/tmp/pintu-dev --secrets=file
```

On any machine with Go, `./scripts/build.sh release-linux` makes the Linux
programs. It also compiles for Windows, but nobody has used it there yet, and
there is no download.

## Command line

The program is at `Pintu.app/Contents/MacOS/Pintu`, or `~/.local/bin/pintu` on
Linux.

```
pintu doctor               check the setup; changes nothing
pintu reset                erase Pintu: Tailscale sign-in, data, keychain items
pintu reset-permissions    forget macOS's privacy permissions for Pintu
pintu --help               flags
```

Pintu's data is in `~/Library/Application Support/Pintu`, or `~/.config/Pintu` on
Linux.
