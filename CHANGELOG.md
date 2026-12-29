# Changelog

Format: [Keep a Changelog](https://keepachangelog.com/). Versions follow `VERSION`. What the app shows as its own
"what is new" comes from `CHANGELOG.json`.

## [Unreleased]

### Fixed
- No more blank console or Windows Terminal windows. Every try to connect ran a check of your ssh config
  (`ssh -G`) without hiding it, so an unreachable server could leave hundreds of windows behind overnight. *Test
  connection* had the same fault. A test now fails if any console program is started without being hidden.
- A tunnel is shown and logged as up only once ssh has logged in and opened its forwards. Before, it was called up
  three seconds after ssh started, even when the server never answered. Its forwards are checked from then on, and shown as "Waiting for SSH" until then.

### Changed
- When a server cannot be reached, one tunnel at a time tries it on behalf of all the tunnels that use it, at most
  40 seconds apart. When it answers, the others connect at once.
- Your ssh config is read again only when it changes, or when you start or edit a tunnel, not on every try.
- ssh gives up on a server that accepts the connection but never answers after 30 seconds, unless your ssh config
  sets its own `ConnectTimeout`.

### Docs
- `docs/OVERLAY.md`: how to customise Tunnel Control with a private overlay on the core, and how to contribute to
  the core while keeping the overlay private. The README has a "Make it yours" section.
- The README is shorter and opens with a screenshot. Its detail moved to pages under `docs/`: `INSTALL.md`,
  `USAGE.md` (with screenshots), `HOW-IT-WORKS.md`, `LIMITS.md` and `BRANDING.md`.
- `docs/BRANDING.md` corrects the old README: a build with a changed update prefix or `VERSION` needs
  `releases/latest.json` removed or replaced first, or the test `TestCommittedManifest` stops it.
- `docs/OVERLAY.md`: the trial-pin example had comments on its `overlay/CORE` lines, which the guide's build script
  read as part of the values.
- The copyright line in `LICENSE` names One Development as well as the contributors.

## [0.1.0] - 2026-12-23

First public version. File formats, flags and `build/brand.json` fields may still change before 1.0.

### The app (Windows)
- Tunnels: one SSH connection (`ssh -N` to a host alias from your ssh config) carrying one or more local forwards,
  in groups, with start, stop, start when the app opens, and reconnect with back-off.
- The app owns each local port on 127.0.0.1 and relays the connections, so it counts traffic and connections per
  forward and draws its animations from them.
- Checks: an HTTP check for Rojo dev servers (including "wrong project"), a connection check for other forwards,
  and *Test connection*, which also times the SSH login.
- Refuses to start a tunnel whose port is already taken by a `LocalForward` in your ssh config, and names it.
- Tray icon with a status dot, close and minimise to the tray, Start with Windows, light and dark themes, a Logs
  page.
- Installs itself per user, with an Installed apps entry and `-uninstall`; `-portable` to run without installing.
  An older copy never replaces a newer installed one unless started with `-force`.
- Updates from this repository's releases when you click *Update*, checked by size and SHA-256, with automatic and
  manual roll back. Builds are unsigned. A build with no update source says "Updates are off in this build".
- Build-time settings in `build/brand.json` for people who ship their own build: identity, update source, an
  optional server update source over ssh, a default host, first-run tunnels and an optional installed report.

### The repository
- The gate `tools/check`, run by CI on pull requests and `main`; `tools/notices` for `THIRD_PARTY_NOTICES.md`;
  `tools/release` for the maintainer.
- README with artwork, community files, issue forms, a pull request template, CODEOWNERS, a Sponsor button and
  Dependabot for GitHub Actions and Go modules.
