# reflbo-stats: design spec

- **Date:** 2026-10-19
- **Status:** As built (r3, after the branch's review); the owner's checks on the PC wait (§10). Home Assistant over MQTT (§6a), designed in r6 and approved by the owner on 2026-12-10, is as built in r7, and the owner reported its checks (§6a.7) passing on 2026-12-11. Corsair iCUE's sensors (§4a) are as built in r9, read live on the owner's PC on 2026-12-11
- **Covers:** the Windows tray app that serves a PC's HWiNFO sensors, and Corsair iCUE's, to [reflbo](https://github.com/Vybo/reflbo) boards on the LAN
- **Related:** reflbo's design spec, `docs/specs/2026-09-25-firmware-design.md` in the reflbo repository: §12a (the protocol and the board's side), decisions D44 and D52 (§1.2), milestone M7 (§18). Where the two disagree on the protocol, reflbo's §12a wins; fix this file.

## 1. Purpose

reflbo is a desk display. While the owner works at their Windows PC, it should show the PC's load and temperatures live, as numbers, charts, bars and gauges, and go back to its usual dashboards when the PC sleeps. This app is the PC's half: it reads the sensors HWiNFO measures and serves the ones the owner picks to reflbo boards on the home network.

Owner decisions (2026-10-19, reflbo D44):

- HWiNFO **Pro**, read through its **shared memory**. The free HWiNFO stops shared memory after 12 h, and its registry ("Gadget") interface isn't used.
- The sensors are picked in **this app**, on a page of its own.
- **Go**, one `.exe`, a tray icon and a local web page, built and tested from the owner's Mac.
- **WebSocket** to the board, with a token.
- The board sets the interval (250 ms–10 s, default 1 s).
- Units and scale are set **here** (MB → GB, for example).
- The tray's right-click menu has **Start with Windows** (auto-start after login, off by default) and **Quit**.

## 2. Scope

In: one PC, Windows 10 and 11 (x64), HWiNFO Pro 7.x and later; Corsair iCUE's sensors beside HWiNFO's, read from iCUE's automation pipe (r9, §4a); several boards at once; the picked readings published to the owner's Home Assistant over MQTT (r6, §6a); a demo source for tests.

Out: macOS or Linux as real sources (the demo source builds there, for tests only); HWiNFO's registry interface; other sources (LibreHardwareMonitor, AIDA64); signing the exe; an installer; TLS to the MQTT broker; anything but reading sensors and serving them to boards and Home Assistant.

## 3. Architecture

```
cmd/reflbo-stats/   main: flags, the tray, wiring
internal/hwinfo/    the shared-memory reader: header, sensors, readings, states   [tests on dumps]
internal/source/    the Source interface; HWiNFO (Windows), iCUE beside it, and Demo (all builds)
internal/icue/      iCUE's pipe: QtRO 2.0 in pure Go, the pipe on Windows (§4a)      [tests on a fake iCUE]
internal/config/    config.json: the picked readings, the token, the ports, auto-start
internal/server/    the LAN API (/v1/info, /v1/stream) and the settings page's API     [tests with httptest]
internal/mqtt/      an MQTT 3.1.1 client on the standard library; mqtttest, a fake broker [tests on it]
internal/ha/        Home Assistant: discovery, the session, the device id (§6a)       [tests on mqtttest]
internal/app/       start and stop: the config, the source, the hub, the listeners, HA
internal/autostart/ the per-user Run key (Windows; a no-op elsewhere)
web/                the settings page: plain HTML, CSS and JS, embedded               [tests in Node]
testdata/           HWiNFO dumps made with -dump on the owner's PC
```

- **One loop** reads the source at the fastest interval a connected board asks for, never faster than 250 ms, and with no board at 1 s for the settings page. Each board gets the newest values at its own interval.
- **Dependencies:** `fyne.io/systray` (Apache-2.0), `github.com/coder/websocket` (ISC), `golang.org/x/sys/windows` (BSD-3). Nothing else beyond the standard library: the MQTT client (§6a) adds none.
- **Builds:** `GOOS=windows GOARCH=amd64 go build -ldflags "-H windowsgui"` from the Mac. The demo source makes the same binary run on macOS for tests.

## 4. Reading HWiNFO

- **Where:** the file mapping `Global\HWiNFO_SENS_SM2`, opened read-only (`OpenFileMapping`, `MapViewOfFile`), as HWiNFO's published shared-memory header (`hwisenssm2.h`) describes it. The header is signature `HWiS`, version, revision, poll time, and the offsets, sizes and counts of the sensor and reading sections. Each reading has its type, sensor index, reading id, labels, unit, and value, minimum, maximum and average.
- **Element sizes:** the reader takes them from the header, so a newer HWiNFO with longer elements still reads. It refuses a version it doesn't know (as built it knows 1 and 2), or sizes smaller than the fields it reads, and says so on the page. The boards then see "not running" (the protocol's four states have no fifth), while the page shows the reason.
- **States:**
  - **not running:** no mapping.
  - **shm off:** HWiNFO runs, the mapping is missing: Shared Memory Support is off in HWiNFO's settings.
  - **stale:** the poll time hasn't moved for three of HWiNFO's polling periods (the header's, offset 44), and never under 5 s, as the poll time counts whole seconds.
  - **ok:** otherwise.
  - The board gets them in `/v1/info` and in `status` messages.
- **A reading's key:** sensor id, sensor instance and reading id, which stay the same across HWiNFO's restarts. The page shows HWiNFO's user labels where the owner renamed them in HWiNFO, else its original ones.
- **Text:** labels are read as UTF-8 where HWiNFO gives them (its `utf` fields), else from its ANSI ones in the system code page.
- **`-dump <file>`** writes the mapping as it is once, for tests. A dump holds sensor names and values only.
- **Reading it** (as built): under HWiNFO's mutex (`Global\HWiNFO_SM2_MUTEX`, 50 ms at most; an abandoned one counts as taken) when it has one, so a poll in progress isn't read half-written, with the goroutine locked to its OS thread meanwhile, as a Windows mutex belongs to its thread; "shm off" against "not running" by whether an `hwinfo*.exe` process runs.
- **Numbers:** a value, minimum or maximum that isn't finite (HWiNFO's NaN, an infinity) is no value (`null`), as JSON can't carry it; so is a value a scale overflows.

## 4a. Reading iCUE (r9)

The owner asked for iCUE's sensors on 2026-12-11: Corsair's iCUE LINK devices (an H150i's coolant temperature and pump, the QX fans' temperatures and speeds) aren't in HWiNFO's shared memory on the owner's PC, and iCUE reads them.

- **Where:** the named pipe `\\.\pipe\corsair_automation_sdk`, iCUE's Qt Remote Objects endpoint, which Corsair's own Stream Deck plugin uses. It is undocumented; this section is what iCUE 5.51.42 (Qt 6.9) does. It needs no approval in iCUE and no administrator rights, and other clients stay connected beside the app's. Nothing else gives these readings: iCUE's SDK v4 has no sensor properties, its JSON automation pipe (`…_v2`) no sensor methods, and its widgets' Sensors Data Provider runs only on Corsair's LCD devices, from iCUE 5.54.
- **The protocol:** QtRO 2.0, worked out from captures of Qt's own replica (PySide6 6.9) talking to iCUE on the owner's PC; no Qt in the app.
  - A packet is a little-endian `u32` length, a `u16` type and a little-endian QDataStream; GetSensors' list inside it is a big-endian stream of its own.
  - iCUE sends its handshake (`QtRO 2.0`) and the objects it offers; the client asks for `AutomationSdkIpc` as a dynamic replica (AddObject) and gets its definition: its enums, the Qt namespace's enums it uses (only named; iCUE 5.51 uses none), its gadgets (iCUE's enums among them, as gadgets without properties), signals and methods, in the order Qt 6's `serializeDefinition` writes them.
  - The client calls `GetSensors()` at once, every 5 s, and whenever iCUE sends a notification (its sensors changed). Each sensor is `{id, name, value}`. In between, iCUE pushes `sensorUpdated(AuSdkSensor)` for each value that changes, a few times a second; a steady value isn't sent again.
  - The client's two packets are byte for byte what Qt's own replica sends (a test holds them).
- **Read-only:** `GetSensors()` is the only call. Its index and the signals' come from iCUE's definition, by signature and return type, never by position: the object's other methods switch profiles, lighting, cooling presets and audio devices. Another protocol version, a definition without them, a sensor with other properties, or a packet the client can't read is refused ("unsupported", the reason on the page), and tried again after a minute.
- **States:**
  - **ok:** the latest list came in;
  - **not running:** no pipe, the pipe closed, or iCUE doesn't offer the object (the page says so);
  - **stale:** the pipe is open, but iCUE hasn't answered for 10 s, or hasn't taken the client's request in that time. Its readings stay listed, without values (on the page too), while the client connects again;
  - **unsupported:** as above.
- **A reading:**
  - its label is iCUE's name for the sensor, which is the owner's where they renamed the device in iCUE;
  - its group is `iCUE: <device>`, from the vendor and product ids in iCUE's id: a Corsair device by its USB product id (`LINK System Hub` for 0x0C3F, else `Corsair device <the id in hex>`), and the parts iCUE reads through CPUID by numbers of iCUE's own (`Motherboard`, `CPU`, `Memory`, `Memory timings`, `GPU`, `Games`; read from their sensors, not from Corsair). The names alone are ambiguous: a CPU's and a GPU's are both "Load";
  - its value and unit come from iCUE's text, `<number> <unit>`, with a point for the decimals whatever Windows' locale (`36 °C`, `1800.1 MHz`). `-1` is iCUE's "no value" (`-1 ` for a game's FPS while none runs), and anything that isn't a finite number is none too;
  - its type comes from its unit (°C a temperature, RPM a fan, …); iCUE has no minimum or maximum.
- **A reading's key:** `icue:` and 16 hex digits of SHA-256 over iCUE's id for the sensor. iCUE's ids hold the hub's and each device's serial numbers, which so stay out of config.json, Home Assistant's `unique_id` and the page. A key stays the same across iCUE's restarts as long as iCUE's id does.
- **Beside HWiNFO:** iCUE's readings come after HWiNFO's in the list, and each reading follows its own source: its value is `null` while that source isn't ok, whatever the other's state.
  - The boards' `status` and `/v1/info` stay HWiNFO's alone: reflbo's protocol (§12a) has one source's state. A board reads an iCUE reading's `null` as it reads HWiNFO's.
  - Home Assistant: an iCUE reading's availability is the app's alone (§6a.2).
  - The page shows iCUE's state under HWiNFO's (§7). The tray mentions iCUE only while a picked reading comes from it (§8), so a PC without iCUE never shows it.
  - The demo reads no iCUE: its state is empty, and the page doesn't mention iCUE.
- **The pipe** (as built): opened overlapped, so Go's runtime poller reads it while the session writes, and closing it ends a read in progress; with `SECURITY_IDENTIFICATION`, so iCUE's end may learn who the client is but can't act as the user. What arrives on it is untrusted: a packet is at most 4 MiB, every count is checked against the bytes left, a sensor's id, name and value are at most 512, 256 and 64 bytes, control characters are dropped from names and values, text of iCUE's in a reason for "unsupported" is cut to 64 bytes and quoted (a reason is one line of at most 512 bytes, in the log and on the page), and the parsers are fuzzed. Which process serves the pipe isn't checked (§11, §12).
- **iCUE's licence:** its EULA forbids reverse engineering except to the extent applicable law allows it, naming the EU's directive on the interoperability of software. Whether that covers reading this interface is the owner's question to settle (§11), not this spec's.

## 5. The picked readings

Each reading the owner ticks gets:

- **id:** 1–15 characters of a-z, 0-9 and _, made from its label (`cpu_package_temp` cut to `cpu_package_tem`, then made unique) and editable. The board's presets name it as `pc.<id>`, so renaming it breaks those.
- **label:** at most 23 bytes, HWiNFO's by default.
- **unit:** at most 7 bytes, HWiNFO's by default (`°C`, `%`, `MB`, `MHz`, `W`).
- **scale:** a factor applied before sending (1 by default; ÷1024 turns MB into GB), with the unit changed alongside.
- **decimals:** 0–3, by unit by default (0 for %, MHz and MB, 1 for °C, W and GB).
- **min and max:** the usual range the board's visuals start from. 0–100 for %; otherwise empty, and the board's charts go automatic.

At most 32 readings. Their order on the page is the catalogue's order, and the board's PC preset fills its slots from the first ones.

As built: a newly ticked reading goes to the app with its key alone, and the app fills in the rest on Save, so its rules live in one place: the label and unit from HWiNFO (cut at a character), the id from the label, the scale 1, decimals 0 for %, MHz, MB, RPM, KB/s and MB/s, 3 for V and 1 for the rest, and 0–100 for a %. The scale is typed as a number or a fraction (`1/1024`) and shown back as one.

## 6. The LAN API (reflbo §12a)

- **Port** 47123 by default, on all interfaces, for `/v1/*` only. Every request needs `Authorization: Bearer <token>`, otherwise 401.
- `GET /v1/info` → `{"app":"reflbo-stats","protocol":1,"version":"<app version>","name":"<computer name>","hwinfo":"ok|not running|shm off|stale"}`.
- `GET /v1/stream` → WebSocket:
  - The board sends `hello` with its interval.
  - The app sends the `catalog`, then `readings` at that interval (clamped to 250 ms–10 s).
  - It sends the `catalog` again after any change on the page, and a `status` when HWiNFO's state changes.
  - It pings every 5 s.
  - `null` stands for a reading its source doesn't deliver now (stale, gone, or HWiNFO, or iCUE for its readings, not running; §4a).
- **Limits:** frames of at most 8 KB each way; a board that sends more, or JSON deeper than 4 levels, is closed. At most 8 boards at once; a ninth gets 503.
- **Closing** (as built), with the reason a board sees: "no hello" after 5 s without one, "protocol N", "too deep" and "new token" (policy violation, 1008), a frame over 8 KB (1009), and Quit (going away, 1001).
- **The source** is read at the fastest interval a connected board asked for, never below 250 ms, and once a second with no board.
- **A LAN port the app can't open** (another program holds it) doesn't stop it: the settings page and the tray run, the page says why under Connection (and opens by itself at a start), and Apply on a new port opens it at once.
- **Token:** 128 random bits, shown as 26 base32 characters in groups. "New token" on the page closes every board's connection.

## 6a. Home Assistant over MQTT (r6 designed, r7 as built)

The owner's Home Assistant should have the picked readings as sensors of their own, so HA's dashboards, its automations and screens that show HA's entities, such as Tessera ([homeassistant_espscreen](https://github.com/MaxGramser/homeassistant_espscreen)), can use them. The boards' side doesn't change.

Owner decisions (2026-12-10, reflbo D52):

- **MQTT discovery**, to the owner's broker: the one reflbo's board uses since its M8.
- An **in-house MQTT client** on the standard library, so no new dependency (§3).
- The readings go out **every 5 s** by default, and the interval can be set.

### 6a.1 Why MQTT, and what HA needs

- **Tessera** follows every entity in HA through its own add-on (HA's WebSocket API) and doesn't care how a value got there.
  - It needs a `sensor` whose state is a number, with a unit.
  - `state_class: measurement` gives its graphs statistics: 5-minute ones for 1 h and 6 h, hourly ones for 24 h. Without it, it falls back to raw history.
  - A `unique_id` puts the entity in HA's registry, so Tessera can set its decimals.
  - It sends a sensor tile to its screen at most once every 5 s (its `value_pace.py`), so faster updates only grow HA's database.
- **Approaches weighed** (research, 2026-12-10):
  - **MQTT discovery** (chosen): one device per PC and real entities, with units, classes, availability and a will. The broker already runs. Cost: an MQTT client, and a broker login stored on the PC.
  - **HA polls a new `GET /v1/values`** with its `rest:` integration: a small change here, but YAML in HA for every reading, no device, a change to reflbo's §12a, and HA would share the boards' token.
  - **A custom HA integration** (Python) on `/v1/stream`: the nicest setup in HA, but a second codebase, and it takes one of the 8 board slots.
  - **Ruled out:**
    - HA's `POST /api/states`: it needs an admin's token, and its states have no registry entry and are lost when HA restarts.
    - A webhook feeding template sensors: YAML only, and no answer when it is set up wrong.
    - Posing as HA's mobile app: it also adds a device tracker, and its webhook can call services.
    - Posing as LibreHardwareMonitor's JSON: an undocumented format.
    - Relaying through the board: its firmware would change, and it only works during a PC session.

### 6a.2 What HA gets

- **One device per PC.**
  - **Identifier:** `reflbo-stats-<device id>`.
  - **The device id** is 8 lowercase hex digits, derived and never stored: the first 4 bytes of SHA-256 over `reflbo-stats`, Windows' `MachineGuid` (`HKLM\SOFTWARE\Microsoft\Cryptography`) and the user's SID. So it:
    - stays the same when the PC is renamed, or config.json is lost, reset or written by an older exe;
    - differs on every PC and for every Windows user;
    - can't be copied to a second PC with config.json (two PCs with one client id would knock each other off the broker).
    - Elsewhere (the demo on the Mac), it is derived the same way from the host name and the user name.
  - **Name:** the computer name, Windows' DNS host name (`os.Hostname`), or "PC" when it can't be read. "The computer name as an id" below is that name under `config.MakeID`'s rules, not cut to 15 characters; a name with no letter or digit gives `pc` (as built).
  - Manufacturer "reflbo", model "reflbo-stats", `sw_version` the app's version. Origin (`o`): reflbo-stats, its version, and the repository's URL.
  - `qos: 1` for the whole device, so HA subscribes to its availability at QoS 1.
- **One sensor per picked reading**, from the boards' list (§5), all of it and in its order.
  - `name`: the reading's label.
  - `unique_id`: `reflbo-stats-<device id>-<key>`. It is built from HWiNFO's key, never from the editable id, so renaming a reading keeps its entity, its area and its history. A second reading with a key already used is skipped (§6a.6).
  - The component's id in `cmps`: the key with every character outside `[A-Za-z0-9_-]` as `_`.
  - `default_entity_id`: `sensor.<the computer name as an id>_<id>`, for example `sensor.desk_pc_cpu_load`. HA uses it only when it first adds the entity, and again if the entity is ever deleted and added back, which overrides a rename made in HA.
  - `state_topic`: the state topic (§6a.3).
  - `value_template`: `{{ value_json['<id>'] }}`. The bracket form matters: an id may start with a digit (`+12V` gives `12v`), which the dotted form can't parse. A `null` renders as `None`, which HA reads as unknown.
  - `unit_of_measurement` and `device_class`: from the table below. `state_class: measurement`. `suggested_display_precision`: the reading's decimals.
  - `availability`: two entries, with `availability_mode: all`. Both topics are retained, because HA counts a topic it hasn't heard from as unavailable.
    - the app's availability topic;
    - HWiNFO's topic, with `value_template: {{ 'online' if value == 'ok' else 'offline' }}`. HA ignores a payload that matches neither `online` nor `offline`, so without the template `stale` would leave the readings available.

    So a reading is unavailable while the app is off or HWiNFO doesn't deliver. It is unknown while HWiNFO runs but no longer has that reading.

    An iCUE reading (§4a, as built in r9) has the app's availability topic alone, so HWiNFO's state doesn't touch it; it is unknown while iCUE doesn't deliver.
  - `expire_after`: 3 × the interval, and at least 30 s.
  - None of these:
    - `json_attributes_topic`: on the shared state topic, attributes would change whenever any reading changed, which means a write for every sensor at almost every interval;
    - `force_update`;
    - `entity_category`: Tessera files diagnostic entities among its extras.
- **One HWiNFO sensor**, a diagnostic.
  - Component id `hwinfo`, `unique_id` `reflbo-stats-<device id>-hwinfo`, `default_entity_id` `sensor.<the computer name as an id>_hwinfo`.
  - An `enum` with HWiNFO's four states as options, read from HWiNFO's topic.
  - Its availability is the app's alone, so it says why the readings are unavailable.
- **Units and classes.** HA's discovery refuses a sensor whose unit doesn't belong to its class, and the match is exact. So a class comes only from this table; any other unit goes to HA as it is, without a class:

| The reading's unit | HA's unit | `device_class` |
|---|---|---|
| °C, °F | as is | temperature |
| mW, W, kW | as is | power |
| mV, V | as is | voltage |
| mA, A | as is | current |
| Hz, kHz, MHz, GHz | as is | frequency |
| KB, MB, GB, TB | kB, MB, GB, TB | data_size |
| KB/s, MB/s, GB/s | kB/s, MB/s, GB/s | data_rate |
| anything else (%, RPM, x, FPS, Yes/No, …) | as is | none |

- **The table is checked against HA's `DEVICE_CLASS_UNITS`** when it is built.
- **Units go to HA as the boards show them**, so a Tessera tile reads as the board does. HA treats MB and GB as decimal, while HWiNFO's memory sizes are binary. That only matters when HA converts a value, as below: the converted statistics are about 2.4 % off.
- **A unit that changes with its scale** (MB → GB, W → kW) keeps its long-term statistics when its class is in the table: HA converts within each of them. A unit without a class has its long-term statistics stopped until the unit changes back, or the owner settles it under Developer tools ▸ Statistics (Repairs lists it). The README says so.

### 6a.3 Topics

| Topic | QoS, retain | Payload |
|---|---|---|
| `<prefix>/device/reflbo-stats-<device id>/config` | 1, retained | The device's discovery config (HA 2024.11 and later), with every sensor in `cmps`: about 20–30 KB for 33 components |
| `reflbo-stats/<device id>/availability` | 1, retained | `online` or `offline`; the will is `offline` |
| `reflbo-stats/<device id>/hwinfo` | 1, retained | `ok`, `not running`, `shm off` or `stale` |
| `reflbo-stats/<device id>/state` | 0, not retained | The boards' values (`source.Values`), id → number or `null`: `{"cpu_load":23,"gpu_temp":61.5,"vram":null}` |
| `homeassistant/status` | subscribed | HA's birth message (`online`, not retained). It is HA's default birth topic, which doesn't follow the discovery prefix |
| `<prefix>/device/reflbo-stats-<device id>/config` | subscribed | The app's own config: what is retained there at a connect, and an empty one when HA deletes the device |

The prefix is `homeassistant` by default.

### 6a.4 The session

- **Connect:**
  - MQTT 3.1.1 over plain TCP, with a keep-alive of 30 s and a clean session.
  - Client id: `reflbostats<device id>`, 19 characters of a-z and 0-9, which any broker must accept.
  - The owner's login, and the will: `offline` on the availability topic, retained, at QoS 1.
- **Connected:**
  1. Subscribe to `homeassistant/status` and to the app's own discovery topic, for the whole session. A config retained there arrives first; wait at most 2 s for it.
  2. Publish the discovery config. It carries the components picked now, plus a stub (`"p": "sensor"` alone) for each component in the retained config that isn't picked any more; that removes it from HA. A component that was already a stub there is left out, as HA has seen it. Then publish `online`, HWiNFO's state, and the state.
  3. From then on:
     - the state every interval;
     - HWiNFO's state within a second of a change;
     - the discovery config again when the readings or the interval change (`expire_after` follows the interval), and on HA's `online` after a random wait of 1–5 s;
     - the state again 1.5 s after every discovery config (as built): HA applies a changed config in a task of its own, and a sensor with `expire_after` stays unavailable until a state arrives after that. On an interval change, the interval's ticker restarts from that state.
  - Nothing goes out before the hub's first sample, whose HWiNFO state would be empty, and an empty retained payload deletes a topic.
  - The app's own discovery configs come back on its subscription, because MQTT 3.1.1 has no "no local". Non-empty ones are ignored.
- **The device deleted in HA:** HA then publishes an empty retained config on the app's topic. The app switches HA off and the page says "Deleted in Home Assistant: switch it on to add it again". If the device is deleted while the app isn't connected, the next connect finds no config and adds it back. The README says to switch HA off on the page, or use Remove, instead.
- **A stub HA misses** (HA was down when it went out) leaves an orphaned entity, which the owner deletes in HA.
- **Switching HA off** on the page publishes `offline` and disconnects. The entities stay in HA, unavailable.
- **Remove from Home Assistant** (on the page, a second click confirms it):
  - It publishes an empty retained discovery config, which deletes the device and its entities in HA. This needs HA running, with the device discovered; otherwise the entities stay behind for the owner to delete.
  - Their state history goes at HA's purge (10 days by default). Their long-term statistics stay until the owner deletes them under Developer tools ▸ Statistics.
  - It empties the retained availability and HWiNFO topics, disconnects, and switches HA off.
- **A new discovery prefix** empties the config under the old one first, if the session is connected at that moment (as built); HA watches one prefix, so a config left under the other is never seen. If HA still watches the old prefix, that deletes the device there, and HA finds it under the new prefix only once HA's own prefix is changed too. The page says so beside the field.
- **Quit** publishes `offline` and disconnects, within 1 s, while the boards close.
- **A lost connection** (the PC sleeps, the broker restarts):
  - The broker publishes the will 1.5 × the keep-alive after the last packet it got from the app: about 45 s.
  - The client reconnects after 1 s, doubling the wait each time up to 60 s.
  - A refused login (CONNACK 4 or 5) waits 5 min, or until the settings change. The Mosquitto broker app caches logins and ACLs for 5 min anyway.
  - A refused subscription (SUBACK 0x80: an ACL without read on `homeassistant/status` or the app's config topic) ends the session and waits as a refused login does (as built).
  - The wait starts again at 1 s once a connection has stayed up for 60 s (as built).
  - A retry with the settings that just failed keeps saying why (for example "can't reach `host:port`") while it dials, rather than "connecting" for up to 10 s against a port that never answers. New settings, or switching HA off, cut a dial short; a change that keeps the session (the interval) is applied once it connects (as built, from the final review).
- **Not in it:** QoS 2, MQTT 5, WebSocket transport, TLS (§6a.8), and commands from HA.

### 6a.5 Pace

- **Reading the values.** The publisher reads the hub's settings and latest sample, and turns them into values with `source.Values`, as each board's write loop does.
  - It never reads the source itself: HWiNFO's reader isn't safe for two callers.
  - The source's loop never waits on it, so a slow broker can't hold up the boards.
  - It checks HWiNFO's state every second and sends the values every interval.
  - The hub exports its computer name, its version, and a readings version, so the publisher sees a changed selection.
- **The hub learns HA's interval** (`SetHAInterval`, which wakes its loop). The loop reads the source at the fastest of the boards' intervals (1 s with no board) and HA's.
  - With HA at 1 s or more and no board, HWiNFO isn't read more often than now.
  - With a board at 10 s, HA's values are still at most one interval old. The tickers aren't in step (§12).
  - The last board leaving wakes the loop too, which it doesn't today.
- **HA's recorder** writes a row only when a value changes: up to 17 280 a day for a reading that changes at every 5 s.
  - HA shows the cost under Settings ▸ System ▸ Storage, with Calculate (HA 2026.12).
  - The lever is a longer interval. A recorder exclude would also drop the statistics Tessera's graphs need.

### 6a.6 Settings and the page

config.json gains an optional section; the schema stays 1:

```json
"home_assistant": { "enabled": true, "host": "192.168.1.10", "port": 1883, "username": "reflbo-stats",
  "password": "<sealed>", "prefix": "homeassistant", "interval_s": 5 }
```

- **Loading.** The section is kept raw while the file loads, then decoded on its own, field by field. It never fails `config.Load`, which would bring the defaults and a new token. A section that can't be used (a hand edit) switches HA off, with a reason the page shows; the reason isn't saved. HA's checks stay out of `config.Validate`: the page's API runs them, and only while HA is on.
- **An older exe** ignores the section, and drops it at its next save. The settings and the password are then lost, but the device id stays the same.
- **Limits:**
  - the host: needed while HA is on; a host name or an address without a port (no whitespace or `/`, at most 253 bytes, nothing `net.SplitHostPort` can split);
  - the port: 1–65535, default 1883;
  - the interval: 1–300 s, default 5;
  - the prefix: `[A-Za-z0-9_-]+`, default `homeassistant`;
  - the username and password: at most 127 bytes each, as the board's.
- **Two picked readings with one key** are refused by `PUT /api/readings` ("`<id>`: picked twice"), since the key makes the `unique_id`; the page can't send them anyway. The check stays out of `config.Validate`, so an existing file can't fail to load over it. The publisher skips the second of a pair a hand edit made.
- **The password:**
  - It is write-only: no API returns it, and nothing logs it.
  - On Windows it is sealed with DPAPI, as base64: `CryptProtectData` for the current user with `CRYPTPROTECT_UI_FORBIDDEN`, through `golang.org/x/sys/windows`, the output freed with `LocalFree`. Elsewhere (the demo, the tests) it is plain.
  - A sealed password that can't be opened (another user, another PC) counts as none, and the page asks for it.
  - A change of host, port or username drops the stored password unless the same request brings one. Otherwise anything that reaches the loopback page could send the saved password to a broker of its own (§12, other Windows sessions).
- **The page:** a section of its own between Connection and App.
  - It keeps its own copy of the fields being edited, as the readings' editor does. Neither the 1 s refresh nor another section's redraw replaces them; only its status line refreshes.
  - One exception (as built): with no edit in progress, a refresh that finds the saved settings changed redraws the section, so the box unticks when a device deleted in HA switches publishing off.
  - The checkbox applies at once, sending the whole section; the other fields wait for Apply (as built).
  - It shows the device id, "In Home Assistant: device reflbo-stats-`<id>`.", which the README's ACL names (as built).
  - Its port field is labelled "broker port", apart from the App section's port.

```
Home Assistant
[x] Publish the readings to Home Assistant over MQTT
    Broker [192.168.1.10    ]  Port [1883]
    Login  [reflbo-stats    ]  Password [        ] saved
    Every  [5  ] s             Discovery prefix [homeassistant]  (HA's own must match)
    [Apply]   Connected · sent 14:02:11
    Remove from Home Assistant
```

- **Its status, in the page's words:**
  - off;
  - connecting;
  - connected;
  - can't reach `host:port`;
  - the broker refused the login;
  - the broker refused (code N);
  - the connection was lost, trying again in N s;
  - the broker refused the subscriptions (check its ACL) (as built);
  - deleted in Home Assistant.
- **API:**
  - `PUT /api/home-assistant` takes the settings, with a password only when one is typed.
  - `POST /api/home-assistant/remove` is the button; its body is `{}`.
  - Both pass the page's guard and answer with the snapshot.
  - The snapshot gains `home_assistant`: the settings without the password, `password_set`, `state` (`off`, `connecting`, `connected` or `error`), `error`, `last_sent` and `device_id`. While HA is off, `error` carries the reason a hand-edited section can't be used.
- **The tray's tooltip** gains `· HA` and the state word as it is: `connected`, `connecting`, `off` or `error`. There is no new icon. Windows keeps 127 UTF-16 units: systray copies the tooltip into a 128-unit buffer with its terminator and cuts the rest silently.

### 6a.7 Code, tests and checks

- **Packages:**
  - `internal/mqtt`: the client. About 450 lines; a throwaway prototype had 417. As built: 540, and the fake broker in `mqtttest` 468.
    - CONNECT with a will and a login; CONNACK;
    - PUBLISH at QoS 0 and 1, with PUBACK; incoming PUBLISH;
    - SUBSCRIBE and SUBACK;
    - PINGREQ and PINGRESP; DISCONNECT;
    - reconnecting;
    - remaining lengths up to 4 bytes, since the config needs 3.
  - `internal/ha`: the publisher (discovery, the unit table, the session above), and its state for the page and the tray.
  - **Behind build tags** (`_windows.go`, `_other.go`): the password's sealing, and the device id's sources.
- **Changes elsewhere:**
  - `internal/config`: the section and its loading.
  - `internal/server`:
    - the hub's getters and `SetHAInterval`;
    - the two endpoints and the snapshot;
    - the key check in `PUT /api/readings`.
  - `internal/app`: start, apply and stop, the way the LAN listener is handled.
  - The tray's tooltip, `web/`, and `test/web/`.
- **Open items fixed alongside** (§12), as this touches them:
  - **The catalogue version** moves only when the boards' catalogue changes, so a save of HA's settings doesn't resend it. `source.Catalog` old and new are compared by value, as `Min` and `Max` are pointers.
  - **The page's read-modify-write of config.json is serialised**: `putReadings`, `newToken`, `putApp` and the two HA handlers. The lock is released before boards are closed, so a New token with boards that don't answer can't hold it for seconds.
  - **Quit and New token close the boards at once**, not one after another, and Quit stops the LAN listener first.
- **Go tests:**
  - The packets: MQTT 3.1.1's encodings, and a remaining length of 1–4 bytes.
  - The client against a fake broker written in the test (no dependency): the login and its refusals, the will, publish, subscribe, the echo of its own messages, the keep-alive, reconnecting.
  - The discovery config for the demo's readings, as a golden file.
  - The unit table, in a test of its own that covers every row (V, mV, A, mA, °F, kW, GB, TB, MB/s …), since the demo has only °C, W, MHz, MB, KB/s, % and RPM.
  - The removal stubs, a device deleted in HA, availability, `null`, and an id that starts with a digit.
  - The device id: stable, and different per machine and per user.
  - The config section: a bad one switches HA off, and the token stays.
  - The hub's pace with HA's interval.
  - The page's API: the password never comes back, and a new host drops it.
- **Node:**
  - The section, its status line, and the write-only password.
  - `baseState` gains `home_assistant`, and the existing test of Apply on the port still finds the App section's controls.
- **End to end on the Mac:** `-demo`, with a `-config` outside the repository (its password is plain there), against the owner's broker and HA.
  - The device and its entities appear.
  - A Tessera tile shows a reading's value and graph.
  - Quit makes them unavailable.
  - Remove from Home Assistant clears them.
- **On the owner's PC:**
  1. HWiNFO's readings show in HA.
  2. Sleep makes them unavailable within about 45 s, and waking brings them back.
  3. The sealed password survives a restart.
  4. HWiNFO quitting makes the readings unavailable while the HWiNFO sensor says why.
- **Built (r7):** §3, §7, §8, §9, §10 and §12 have their lines. AGENTS.md has the new packages, and a rule: the MQTT password is a secret like the token, and a config with one never goes into git.

### 6a.8 Limits and risks

- **The connection isn't encrypted.** The login and the readings travel as plain TCP on the LAN, as the board's do. The README advises a login for this app alone, in the Mosquitto broker app's Logins, limited by an ACL where the broker has one:
  - write on `<prefix>/device/reflbo-stats-<id>/config` and `reflbo-stats/<id>/#`;
  - read on its own config topic and on `homeassistant/status`.

  TLS waits.
- **Nobody logged in means unavailable.** The app starts per user after login, so HA sees the PC as unavailable while nobody is logged in.
- **Ranges and meters.** The readings' min and max don't reach HA, as sensors carry no range. In Tessera, the owner sets a meter's range on its tile. A temperature's meter starts at 10–30 °C there, widened in steps of 5 to hold the value.
- **Not in it:**
  - TLS and MQTT 5;
  - HA controlling the app;
  - a separate list of readings for HA;
  - HWiNFO's minimum, maximum and average as attributes;
  - mDNS;
  - a child device per HWiNFO sensor.
- **Never:**
  - HA's work slowing or disturbing the boards;
  - an HA admin's credential stored on the PC;
  - a duplicate entity after a rename, a lost config file, or a config copied to another PC;
  - an interval by default that floods HA's recorder.
- **Left to the builder:** names inside the packages, the fake broker's shape, the payload's abbreviations, and the backoff's details within the bounds above.

## 7. The settings page

- **Where:** `http://127.0.0.1:47124/`, on the loopback interface only, so no one on the LAN can change it. The tray opens it in the default browser.
- **Sections:**
  - **HWiNFO:** its state with what to do: start HWiNFO, turn on Shared Memory Support, or see the header's version.
  - **iCUE** (§4a, r9): its state, or why it can't be read; the section is there only when the app reads iCUE (not in the demo).
  - **Readings:** a search box and HWiNFO's sensors, then iCUE's, as groups, each reading with its live value and a tick. A ticked reading shows its id, label, unit, scale, decimals, min and max, and can move up or down. A save applies at once and sends the boards the new catalogue.
  - **Boards:** each connected board's address, interval and connection time.
  - **Connection:**
    - the PC's address(es) and port, to enter on reflbo's PC page;
    - the token, with Copy and New token;
    - the LAN port (Apply opens it at once).
  - **Home Assistant** (§6a.6): Publish, the broker and its port, the login and a write-only password, the interval, the discovery prefix, Apply, the status line, Remove from Home Assistant, and the device id.
  - **App:** Start with Windows, the LAN port (Apply opens it at once), the version, and the config file's path.
- **As built:**
  - the live values refresh every second without redrawing the fields being edited; an edit updates Save and Undo in place, so the focus stays and the first click saves; the search redraws the list under its box, and a group the owner collapsed stays collapsed;
  - New token takes a second click to confirm (no `confirm()`, so a driven browser doesn't block);
  - Save and Undo changes work on the whole list;
  - a refusal shows the app's reason and keeps the edits.
- **Windows firewall:** the first start asks to allow the app; private networks are enough. The page says so if no board has connected.

## 8. The tray

- **Left-click:** opens the settings page.
- **Right-click menu:**
  - **Open settings**;
  - **Start with Windows**, ticked when on;
  - **Quit**, which closes the boards' connections cleanly, so they end their sessions at once rather than after 15 s. As built, it shuts the LAN port first, so no board comes in while the others leave; then it closes the boards and tells Home Assistant `offline` at the same time; then it closes the settings page.
- **Icon:** shows the state: normal, a warning mark while HWiNFO isn't "ok" (or iCUE, while a picked reading comes from it; r9), and a dot while a board is connected.
- **Auto-start:** off by default. When on, it is the per-user Run key (`HKCU\Software\Microsoft\Windows\CurrentVersion\Run`) with the exe's path, so no administrator rights are needed. Turning it off removes the key.
- **One instance:** a second start opens the first one's page and exits. As built, the settings page's port tells: a second app can't listen on it.
- **The first start**, with no reading picked, opens the settings page.
- **The tooltip** reads HWiNFO's state, the number of boards and Home Assistant's state word, `reflbo-stats · HWiNFO ok · 2 board(s) · HA connected`, cut at a character to 127 UTF-16 units; the menu's Start with Windows follows the page's checkbox within 2 s. While a picked reading comes from iCUE, iCUE's state follows HWiNFO's: `reflbo-stats · HWiNFO ok · iCUE ok · 2 board(s) · HA connected` (r9).

## 9. Configuration

`%APPDATA%\reflbo-stats\config.json`, written atomically (a temporary file, then a rename), with a `.bak` of the previous version:

```json
{
  "schema": 1,
  "port": 47123,
  "ui_port": 47124,
  "token": "…",
  "readings": [
    { "key": "0xf0000400:0:0x1000000", "id": "cpu_load", "label": "CPU load", "unit": "%", "scale": 1, "decimals": 0, "min": 0, "max": 100 }
  ],
  "home_assistant": { "enabled": true, "host": "192.168.1.10", "port": 1883, "username": "reflbo-stats",
    "password": "<sealed>", "prefix": "homeassistant", "interval_s": 5 }
}
```

The `home_assistant` section is optional (§6a.6): an older file without it gets HA off with its defaults, and a section that can't be used switches HA off without failing the load. Its password is sealed with DPAPI for the Windows user; a config.json with one never goes into git.

A reading whose key HWiNFO no longer has (another CPU, a removed drive) stays in the list, marked missing, and is sent as `null`; so does an iCUE reading (`"key": "icue:…"`, §4a) while iCUE doesn't list it. Auto-start lives in the Run key, not in the file. A missing or broken file and `.bak` give the defaults, written at once. The log is `log.txt` beside it, started afresh past 1 MB; the exe has no console.

## 10. Tests and checks

- **Go tests on the Mac:**
  - the reader on the owner's dumps (sizes, states, labels, a newer element size, a truncated mapping);
  - the server (401, `/v1/info`, the stream's catalogue, readings, intervals, `null`s, limits, 8 boards, Quit's close);
  - the config file (atomic write, `.bak`, ids);
  - the demo source;
  - iCUE (§4a): the client's packets against Qt's own, a session against a fake iCUE (the list, pushes, a notification, only GetSensors ever invoked), the indices found by name in a reordered definition (each moved to a number the others don't have), a definition naming Qt's enums, each refused interface, a reason kept to one short line whatever iCUE sends, stale (no answer, or a pipe iCUE stops reading), a closed pipe and a reconnect, every cut of a reply refused, the parsers fuzzed, values and groups; the source's keys, a stale iCUE's readings without values, and each reading following its own source; HA's availability for an iCUE reading; the page API's iCUE state, and its defaults for a picked iCUE reading; the tray's tooltip;
  - Home Assistant (§6a.7): MQTT 3.1.1's packets, the client against the fake broker in `internal/mqtt/mqtttest`, the discovery config as a golden file and every row of the unit table, the publisher's session (availability, HWiNFO's state, stubs, a device deleted in HA, Remove, a new prefix, refused logins and subscriptions, reconnects, Quit within 1 s), the page's HA API (the password never comes back, a new broker drops it, two writers at once), and the app end to end against the fake broker.
- **The page:** Node's test runner against a fake API, as reflbo's page tests run, and screenshots in headless Chrome. iCUE (r9): its section in each state, its readings' values following iCUE, a picked reading without a value, and a picked reading whose sensor goes while the editor has changes or while Home Assistant's Apply is answered.
- **The exe:** cross-compiled, and its size checked: 8 284 160 bytes at r7, 107 520 more than before Home Assistant. iCUE (r9) adds 61 440 (8 302 592 → 8 364 032 bytes with Go 1.27.5, `-trimpath -ldflags "-H windowsgui -s -w"`).
- **iCUE on the owner's PC** (r9, 2026-12-11, iCUE 5.51.42): `ICUE_LIVE=1 go test ./internal/icue -run Live -v` read its 45 sensors, with pushed values changing; the app's sources, hub and page API, wired as the app wires them, served them beside HWiNFO's, and a picked coolant temperature and pump speed reached the boards' values. iCUE kept running throughout. Still to check there: the tray's tooltip and icon with an iCUE reading picked, and iCUE quitting and starting again while the app runs.
- **With a board:** the demo source on the Mac serves a real reflbo board, which finds it at a sync and draws it, as reflbo's M7 plan checks.
- **With a broker:** the demo on the Mac against a local Mosquitto, then the owner's broker and HA (§6a.7).
- **On the owner's PC:**
  1. it starts, and the firewall prompt appears;
  2. HWiNFO Pro is found;
  3. the picker lists the sensors;
  4. auto-start survives a reboot;
  5. Quit ends a board's session at once;
  6. a `-dump` for the tests.

## 11. Risks

| Risk | Mitigation |
|---|---|
| HWiNFO changes its shared memory | The header's sizes are honoured; an unknown version is refused and named on the page |
| The unsigned exe trips SmartScreen; an antivirus may flag an exe that reads another process's shared memory | Warn in the README; build reproducibly from the source |
| The token travels in plain HTTP on the LAN | LAN only; New token on the page |
| A port is taken | The LAN port: the page and the log say which, and another opens at once; the settings page's: a second copy takes it for the first one running, and it is set in config.json |
| iCUE changes its undocumented interface in an update (§4a) | The definition is read by name and checked; anything else is refused, named on the page and in the log, and HWiNFO's readings go on. A new iCUE's interface then needs this app's update |
| Another local program creates iCUE's pipe first and feeds the app (pipe squatting) | It can make up iCUE's readings and their names, which reach the page, the boards and Home Assistant, and a reason for "unsupported", cut and quoted; it learns which user the app runs as (identification level), but can't act as them. The client calls nothing else and parses with bounds. The pipe's server process isn't checked (§12) |
| iCUE's EULA (reverse engineering) | Its exception defers to applicable law, naming the EU's directive on the interoperability of software, whose exceptions have conditions. Whether they cover this is the owner's to settle, with legal advice if needed. No code or binary of iCUE's is copied or shipped; the tests hold its interface's method signatures, as a client must know them |

## 12. Open items

Minors from the branch's review (2026-10-19), to fix where later work touches the code:
- Nothing keeps the app's own frames under 8 KB: labels full of `<`, `>` or `&` are escaped to 6 bytes each (`SetEscapeHTML(false)` and a size check on Save).
- The ping waits in the write loop, delaying the readings by a round trip every 5 s.
- A hello without `interval_ms` gets 250 ms, not 1 s; `1000.0` doesn't parse.
- The source's loop and each board's ticker aren't in step, so a value can be an interval old or repeat; a board before its hello slows the loop to 10 s.
- A fifth interval change in a row is dropped (a queue of four).
- The config file is two renames, not one replace (`ReplaceFileW`), and Defender's sharing violations aren't retried.
- ANSI text reads as Latin-1, not the system code page (cp1250 letters); a UTF-8 field cut mid-character falls back whole.
- The scale field shows a bad input back as NaN (Save is blocked with a message, and a decimal comma works); `maxlength` counts characters where the app counts bytes.
- The Origin check takes any loopback port; an oversized body gets "send a list of readings", not 413.
- Every Windows session shares loopback: another logged-in user's browser reaches this user's page.
- Start with Windows stays ticked when Task Manager has disabled the entry (`StartupApproved\Run`).
- The addresses include virtual adapters (WSL, Hyper-V, VPN); a board before its hello lists "0 ms".
- No test covers a half-open or slow board, or the page's focus (the fake DOM has none).
- A stale refresh that arrives after a Save can put the pre-save list back for about a second, and an edit made in that second saves over the Save (needs a request generation counter).
- Every hello makes the app read HWiNFO again, so a token holder that loops hellos makes it contend for HWiNFO's mutex.
- A board closed by New token while its upgrade is in flight gets 1001 with no reason (the board shows "the PC app quit"; the session ends either way).
- A port-open failure other than "address in use" (WSAEACCES from Hyper-V's or WSL's reserved ranges) ends the windowed app through `logger.Fatal` with nothing on screen; it is in `log.txt` now.
- A failed port change shows the port as "—" and "boards can't reach this PC" while the old listener still serves the boards.

Fixed with Home Assistant (r7, §6a.7): the catalogue resent on any settings change; the page's unserialised read-modify-write of config.json; the boards closed one after another, with the LAN listener last.

Minors from the Home Assistant work (2026-12-10):
- An edit in progress in the HA section keeps the box ticked when a device deleted in HA switches publishing off (the status line says so); Apply then switches it on again and adds the device back.
- A QoS 1 publish or subscribe in a session has no deadline: a broker that answers pings but never acknowledges wedges the session (status "connected", nothing sent) until Quit. Mosquitto always acknowledges.
- `Conn.write` takes its mutex before honouring its ctx, so goodbye's 1 s can wait behind a write stuck on a full send buffer.
- The stale-refresh race above can untick the HA box for about a second after it was ticked; an edit in that second then saves HA off.
- The checkbox sends unapplied field edits with it (plan ruling 4): unticking while the host or login is half-typed saves it and drops the password.
- The page can't clear a saved password, and a password without a login is saved but never sent (MQTT's rule), without a word.
- Remove while HA is off doesn't check the saved prefix: an empty one reports success while the device stays in HA.
- The publisher logs nothing about its sessions (connects, refusals, losses).
- The README and §6a.2 say the sensors come in the list's order; the config's `cmps` is sorted by component id, and HA orders entities itself. The password files cite §6a.4 for rules that are in §6a.6.

Open with iCUE (r9, 2026-12-11):
- Whether iCUE's pipe needs iCUE's SDK setting on is untested; it was never switched for the checks. The page's "not running" and the README say it may need to be on, from the Stream Deck plugin's own error text.
- The pipe's server process isn't checked. Comparing its user with the app's (`GetNamedPipeServerProcessId`, its token) would keep out another user's squat, but which process serves iCUE's pipe, and as whom, hasn't been looked at: iCUE itself as the owner, or a service of Corsair's.
- The CPUID groups' names (`Motherboard`, `CPU`, …) are read from their sensors on one PC; another PC's parts may get numbers the table doesn't know (`iCUE: other`).
- `-1` is "no value" whatever the unit; no sensor iCUE has reads -1 otherwise, but nothing in iCUE says so.
- A label's default is iCUE's name cut to 23 bytes: `iCUE LINK H150i RGB: Coolant Temp` becomes `iCUE LINK H150i RGB: Co` until the owner edits it.
- iCUE's temperatures come in whole degrees, but a °C reading gets 1 decimal by default, as HWiNFO's do.
- The page's refresh doesn't redraw the sensors' heading, so it changes only at a full redraw; iCUE's state is either always empty (the demo) or never, so this can't show.

## 13. Licence

GPL-3.0-only, as reflbo (its D46, 2026-10-21); versions up to `fef9fa7` stay Apache-2.0. The dependencies keep their own licences (§3, `NOTICE`). hwinfo-streamdeck (GPL-3.0) is a reference for what HWiNFO offers, never a source of code.

## 14. Revision history

| Rev | Date | Change |
|---|---|---|
| r1 | 2026-10-19 | First draft from the owner's brainstorming answers (reflbo D44) |
| r2 | 2026-10-19 | As built on `plan/m7`: the known layouts and their refusals (§4), defaults filled by the app (§5), closing reasons and the source's pace (§6), the page and the tray as built (§7, §8), the log (§9) |
| r3 | 2026-10-19 | The branch's review: stale by HWiNFO's polling period, non-finite numbers as none, the mutex's thread (§4); a taken LAN port (§6, §11); the page's edits in place (§7); the open items (§12) |
| r4 | 2026-10-20 | The final review's fixes: the log file first, the polling period only from a header that has it, a null scale refused, the scale's comma and its message, sensors appearing after the page opened, the decimals a new reading shows; the Connection wording (§7) and the new open items (§12) |
| r5 | 2026-10-21 | The licence: GPL-3.0-only, as reflbo (its D46) (§13) |
| r6 | 2026-12-10 | Home Assistant over MQTT designed (§6a), from the owner's decisions: discovery to the owner's broker, an in-house client, every 5 s by default; the scope (§2) |
| r7 | 2026-12-10 | Home Assistant as built on `feat/ha-mqtt` (§6a): the state again after each discovery, a new prefix cleared only while connected, a refused subscription's status and wait, the host check, the page's device id, its checkbox applying at once and the refresh that follows a deleted device; the packages (§3), the page (§7), the tooltip and Quit's order (§8), the config (§9), the tests and the exe's size (§10); three open items fixed and one new (§12) |
| r8 | 2026-12-11 | Home Assistant: the owner reported its checks passing (§6a.7), and it went to `main` |
| r9 | 2026-12-11 | Corsair iCUE's sensors, as built (§4a): its automation pipe read-only, its readings beside HWiNFO's with keys and a state of their own; the scope (§2), the packages (§3), `null`s (§6), HA's availability (§6a.2), the page (§7), the tray (§8), the config (§9), the tests and the live read (§10), the risks (§11) and the open items (§12) |
