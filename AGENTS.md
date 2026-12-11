# AGENTS.md — reflbo-stats

Guide for agents (and humans) working in this repository. Keep it current in the same commit as any new command, package or rule.

> **Scope.** A standalone Go app for Windows, the PC half of reflbo's M7 (reflbo D44). Instructions inherited from parent directories about iOS, WeConnect-iOS, Jira or PR templates do not apply here.

## What it is

A tray app that reads HWiNFO Pro's shared memory, and Corsair iCUE's sensors from its automation pipe (spec §4a), and serves the readings the owner picks to reflbo boards on the LAN, over WebSocket with a token, and publishes them to the owner's Home Assistant over MQTT (spec §6a). The design is [docs/spec.md](docs/spec.md). The protocol is reflbo's, its design spec §12a (`~/reflbo/docs/specs/2026-09-25-firmware-design.md`); if the two disagree on the protocol, reflbo's wins.

## Layout

```
cmd/reflbo-stats/      main: flags (-demo, -dump, -no-tray, -config, -version), the tray, the browser
internal/app/          start and stop: the config, the source, the hub, both listeners, HA's publisher; one instance
internal/autostart/    Start with Windows: the per-user Run key (none elsewhere)
internal/config/       config.json: picked readings, token, ports, HA's section; ids from labels; atomic save with .bak;
                       the MQTT password sealed with DPAPI (plain elsewhere)
internal/ha/           Home Assistant: discovery, the unit table, the device id, the publisher's session
internal/hwinfo/       HWiNFO's shared memory: Parse (pure Go) and ReadMapping (Windows)
internal/hwinfo/hwinfotest/  builds mappings for tests
internal/icon/         the tray's icons, drawn by code (PNG; ICO for Windows)
internal/icue/         iCUE's sensors: QtRO 2.0 in pure Go, the reader's session, the pipe (Windows); a fake iCUE in tests
internal/mqtt/         an MQTT 3.1.1 client on the standard library
internal/mqtt/mqtttest/  a fake broker for tests, written from the standard, not from the client
internal/server/       the hub, the LAN API (/v1/info, /v1/stream) and the settings page's API
internal/source/       HWiNFO's source, iCUE's beside it, and the demo's; the catalogue and the values boards get
web/                   the settings page: plain HTML, CSS and JS, embedded
test/web/              the page's tests (Node, no packages)
scripts/build.sh       dist/reflbo-stats.exe, cross-compiled
```

## Commands

```sh
go vet ./... && GOOS=windows go vet ./...       # both systems: Windows-only files are compiled only there
go test -race ./...                             # everything but the page, on any system
node --test test/web/app.test.mjs               # the page against a fake app
ICUE_LIVE=1 go test ./internal/icue -run Live -v   # on a PC with iCUE: reads it for a few seconds, read-only
go run ./cmd/reflbo-stats -demo -no-tray -config /tmp/rs/config.json   # serves a demo PC here: page on :47124
scripts/build.sh [version]                      # the Windows exe
gofmt -l .                                      # must print nothing
```

Go 1.26 or later, as `golang.org/x/sys` v0.49 needs it (`brew install go` on the owner's Mac). Dependencies: `fyne.io/systray`, `github.com/coder/websocket`, `golang.org/x/sys`; add no others without the owner.

## Rules

- **Verify at the right level.** Logic in Go tests on the Mac; the page in Node; the exe cross-compiled; a board end to end against `-demo` on the Mac; only HWiNFO itself, the tray and the firewall need the owner's PC (give an exact checklist).
- **Windows-only code stays thin** and behind build tags (`_windows.go` / `_other.go`), and `GOOS=windows go vet ./...` passes.
- **The token is a secret.** Never log it, never commit a config.json. Dumps (`-dump`) hold sensor names and values only; keep personal ones out of git (`testdata/*.local.bin` is ignored).
- **The MQTT password is a secret like the token:** write-only (no API returns it, sealed or plain), never logged, and a config.json with one never goes into git. Never ask the owner for it in a conversation; they type it into the page.
- **The settings page answers on 127.0.0.1 only**, checks Host and Origin and takes changes as JSON only. Keep it so.
- **No AI or assistant attribution anywhere:** commits, code comments, docs.
- Conventional Commits, imperative mood. The owner allows pushing to `origin`; never force-push `main`.
- Code from hwinfo-streamdeck (GPL-3.0) is never copied; it is a reference for what HWiNFO offers.
- **iCUE is read, never driven.** `GetSensors()` is the only method the client invokes; its object's other methods switch profiles, lighting and cooling. Find every index by signature in iCUE's definition, never by position, and refuse what doesn't match. Never fuzz or probe a real iCUE: tests use the fake in `internal/icue`.
- **iCUE's ids hold device serials.** Keys are hashed (`source.ICUEKey`); never log, commit or put an id in a fixture unpseudonymised. Captures of iCUE's pipe stay out of git like dumps.

## Gotchas

1. **HWiNFO's layout comes from its published header**, read by the sizes in the mapping's own header; an unknown version is refused, not guessed. The owner's dump confirms it on the PC.
2. **`go vet` flags a uintptr turned into a pointer.** The mapped view becomes a slice through a slice header (`mapping_windows.go`).
3. **Windows' "address in use" is WSAEADDRINUSE**, not syscall.EADDRINUSE; `internal/app` checks both for its one-instance rule.
4. **`node --test test/web/`** treats the directory as one file in Node 22: name the file.
5. **A Windows mutex belongs to the thread that takes it.** `ReadMapping` locks its goroutine to one OS thread until it lets HWiNFO's mutex go; otherwise the release fails on another thread and the mutex stays taken.
6. **JSON has no NaN or infinity.** A non-finite double makes `json.Marshal` fail, which would close every board; `source.finite` turns them into `null` before anything leaves, including a value a scale overflows.
7. **MQTT 3.1.1 has no "no local":** the app gets its own publishes back. Only an empty config on its own discovery topic means HA deleted the device; a non-empty one is its own echo.
8. **`UI.cfgMu` is held by every read-modify-write of config.json, never while calling `HA.Remove`:** the publisher's `SwitchOff` takes it, so holding it there deadlocks.
9. **iCUE's pipe is opened overlapped** (`FILE_FLAG_OVERLAPPED`), so `os.NewFile` puts it on the runtime poller: a read and a write can be in flight at once, and `Close` ends a pending read. A synchronous handle serialises them, so the session's write would wait for iCUE's next push.
10. **QtRO's packets are little-endian; GetSensors' list inside its QSQ_ container is big-endian.** A QVariant of a user type carries its type name as a `const char*`, its NUL counted.
11. **`source.Sample.Status` is HWiNFO's alone**, which the boards and HA's HWiNFO sensor get; iCUE's is `Sample.ICUE`. Each reading's value follows its own source (`Sample.Delivers`).
